package strategy

import (
	"apex/eventbus"
	"apex/strategy/clients"
	"apex/strategy/domain"
	"apex/strategy/process"
	"apex/strategy/pywrapper"
	"apex/strategy/storage"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/google/uuid"
)

var (
	ErrCantRollbackVersion error = errors.New("cannot rollback version")
	ErrStrategyIsntActive  error = errors.New("strategy is active")
	ErrUnsupportedProfile  error = errors.New("unsupported dependency profile")
)

type deployer interface {
	Deploy(ctx context.Context, strategy *domain.Strategy, onExit func(err error, output string)) (string, error)
	Teardown(context.Context, string) error
}

type store interface {
	Save(context.Context, *domain.Strategy) error
	Delete(context.Context, uuid.UUID) error
	Get(context.Context, uuid.UUID) (*domain.Strategy, error)
	List(context.Context) ([]*domain.Strategy, error)
	ListAllActiveSubscriptions(context.Context) ([]domain.ActiveSubscription, error)
}

type codeStore interface {
	Upload(context.Context, *domain.Strategy, []byte) (string, error)
	Download(context.Context, string) ([]byte, error)
	DownloadToDisk(context.Context, *domain.Strategy) (string, error)
}

type Service struct {
	deployer  deployer
	store     store
	fileStore codeStore
	log       *slog.Logger
	bus       *eventbus.Bus
	triggers  *triggerTracker
}

// New builds the strategy Service. apiBase is Go's own internal API base
// URL (e.g. "http://127.0.0.1:8080/internal") handed down to every deployed
// process as APEX_API_BASE.
func New(db *sql.DB, log *slog.Logger, bus *eventbus.Bus, apiBase string) (*Service, error) {
	repo := storage.NewStore(db)
	client, err := clients.New(
		"localhost:9000",
		clients.WithCredentials(
			os.Getenv("MINIO_ROOT_USER"),
			os.Getenv("MINIO_ROOT_PASSWORD"),
		),
	)
	if err != nil {
		log.Error("failed to create minio client", "error", err)
		return nil, err
	}

	return &Service{
		store:     repo,
		fileStore: client,
		deployer:  process.New(apiBase),
		log:       log,
		bus:       bus,
		triggers:  newTriggerTracker(),
	}, nil
}

func (s *Service) List(ctx context.Context) ([]*domain.Strategy, error) {
	return s.store.List(ctx)
}

// Get returns a single strategy by id. It's the pull side of the
// eventbus-published lifecycle events below: a subscriber only gets an ID
// and re-fetches current state through this method rather than trusting a
// payload that could already be stale by the time it runs.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (*domain.Strategy, error) {
	return s.store.Get(ctx, id)
}

// writeLocal writes code to strategy.UserCodePath() and (re)materializes
// the static wrapper.py next to it (see strategy/pywrapper), returning
// strategy.WrapperPath() - what the deployer actually execs. Used instead
// of round-tripping the bytes through MinIO's Upload+DownloadToDisk, since
// Create/Upgrade already have code in memory and deploy() now also does a
// synchronous startup-grace wait - no need to add a second network round
// trip on top of that for data already on hand.
func writeLocal(strategy *domain.Strategy, code []byte) (string, error) {
	userPath := strategy.UserCodePath()
	if err := os.MkdirAll(strategy.LocalDir(), 0o755); err != nil {
		return "", fmt.Errorf("create strategy dir: %w", err)
	}
	if err := os.WriteFile(userPath, code, 0o644); err != nil {
		return "", fmt.Errorf("write strategy file: %w", err)
	}
	if _, err := pywrapper.WriteTo(strategy.LocalDir()); err != nil {
		return "", fmt.Errorf("write strategy wrapper: %w", err)
	}
	return strategy.WrapperPath(), nil
}

func (s *Service) Create(ctx context.Context, name string, code []byte, subscriptions []domain.Subscription, profile string) (*domain.Strategy, error) {
	if !process.IsKnownProfile(profile) {
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedProfile, profile)
	}

	strategy := domain.NewStrategy(name)
	strategy.Subscriptions = subscriptions
	strategy.Profile = profile

	if _, err := s.fileStore.Upload(ctx, strategy, code); err != nil {
		return nil, err
	}

	path, err := writeLocal(strategy, code)
	if err != nil {
		return nil, err
	}
	strategy.Path = path

	if err := s.deploy(ctx, strategy); err != nil {
		return nil, err
	}

	return strategy, nil
}

func (s *Service) Upgrade(ctx context.Context, strategyId uuid.UUID, code []byte) error {
	strategy, err := s.store.Get(ctx, strategyId)
	if err != nil {
		return err
	}

	strategy.Version++

	if _, err := s.fileStore.Upload(ctx, strategy, code); err != nil {
		return err
	}

	path, err := writeLocal(strategy, code)
	if err != nil {
		return err
	}
	strategy.Path = path

	if strategy.Status == domain.StatusActive {
		if err := s.deployer.Teardown(ctx, strategy.Identifier); err != nil {
			return err
		}
	}

	if err := s.deploy(ctx, strategy); err != nil {
		return err
	}

	return nil
}

func (s *Service) Start(ctx context.Context, strategyId uuid.UUID) error {
	strategy, err := s.store.Get(ctx, strategyId)
	if err != nil {
		return err
	}

	path, err := s.fileStore.DownloadToDisk(ctx, strategy)
	if err != nil {
		return err
	}
	strategy.Path = path

	if err := s.deploy(ctx, strategy); err != nil {
		return err
	}

	return nil
}

// deploy starts strategy's process and, on success, persists it as active
// and notifies any listener (e.g. the web layer's SSE hub). The onExit
// callback passed to the deployer fires later, from a background goroutine,
// if and only if the process dies on its own rather than via a deliberate
// Stop/Delete/Upgrade teardown.
//
// A fresh random token is generated on every deploy - it's what the
// wrapper process authenticates its callbacks to Go with (see
// process.Deploy's env wiring and Service.Authenticate) - so a torn-down
// process's old token stops being valid the moment a new one is issued.
func (s *Service) deploy(ctx context.Context, strategy *domain.Strategy) error {
	id := strategy.ID

	token, err := generateToken()
	if err != nil {
		return fmt.Errorf("generate strategy token: %w", err)
	}
	strategy.Token = token

	ide, err := s.deployer.Deploy(ctx, strategy, func(exitErr error, output string) {
		s.handleUnexpectedExit(id, exitErr, output)
	})
	if err != nil {
		return err
	}

	event := strategy.Deployed(ide)
	if err := s.store.Save(ctx, strategy); err != nil {
		return err
	}

	eventbus.Publish(s.bus, event)

	return nil
}

// handleUnexpectedExit marks strategy id as crashed and persists the
// captured output/exit reason. It runs from the deployer's own background
// goroutine (not a request), so it re-fetches the strategy by ID rather than
// closing over a possibly-stale *domain.Strategy.
func (s *Service) handleUnexpectedExit(id uuid.UUID, exitErr error, output string) {
	ctx := context.Background()

	strategy, err := s.store.Get(ctx, id)
	if err != nil {
		s.log.Error("load strategy after process exit", slog.String("strategy_id", id.String()), slog.Any("error", err))
		return
	}

	event := strategy.Crashed(summarizeExit(exitErr, output))

	if err := s.store.Save(ctx, strategy); err != nil {
		s.log.Error("persist strategy crash state", slog.String("strategy_id", id.String()), slog.Any("error", err))
		return
	}

	s.log.Warn("strategy process exited unexpectedly",
		slog.String("strategy_id", id.String()), slog.String("name", strategy.Name), slog.Any("error", exitErr))

	eventbus.Publish(s.bus, event)
}

// summarizeExit builds the text stored in Strategy.LastError: the captured
// stdout/stderr tail if there was any (usually the actual Python traceback),
// falling back to the bare exit error otherwise, capped to a size sane to
// persist and show in a tooltip.
func summarizeExit(err error, output string) string {
	const maxLen = 4000

	msg := strings.TrimSpace(output)
	if msg == "" {
		msg = err.Error()
	} else {
		msg += "\n\n(" + err.Error() + ")"
	}
	if len(msg) > maxLen {
		msg = msg[len(msg)-maxLen:]
	}
	return msg
}

func (s *Service) Stop(ctx context.Context, strategyId uuid.UUID) error {
	strategy, err := s.store.Get(ctx, strategyId)
	if err != nil {
		return err
	}
	if strategy.Status != domain.StatusActive || strategy.Version <= 0 {
		return ErrStrategyIsntActive
	}

	if err := s.deployer.Teardown(ctx, strategy.Identifier); err != nil {
		return err
	}

	event := strategy.Stopped()
	if err := s.store.Save(ctx, strategy); err != nil {
		return err
	}

	eventbus.Publish(s.bus, event)

	return nil
}

func (s *Service) Rollback(ctx context.Context, strategyId uuid.UUID) error {
	strategy, err := s.store.Get(ctx, strategyId)
	if err != nil {
		return err
	}

	if strategy.Version <= 1 {
		return ErrCantRollbackVersion
	}

	if err := s.deployer.Teardown(ctx, strategy.Identifier); err != nil {
		return err
	}
	strategy.Version--
	if err := s.deploy(ctx, strategy); err != nil {
		return err
	}

	return nil
}

func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	strategy, err := s.store.Get(ctx, id)
	if err != nil {
		return err
	}

	if strategy.Status == domain.StatusActive {
		if err := s.deployer.Teardown(ctx, strategy.Identifier); err != nil {
			s.log.Warn("teardown failed while deleting strategy, deleting record anyway",
				slog.String("strategy_id", id.String()), slog.Any("error", err))
		}
	}

	if err := s.store.Delete(ctx, id); err != nil {
		return err
	}

	return nil
}

// generateToken returns a random 32-byte, hex-encoded bearer token - see
// deploy().
func generateToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
