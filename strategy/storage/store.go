package storage

import (
	"apex/strategy/domain"
	"apex/strategy/storage/sqlcgen"
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"
)

type Store struct {
	db      *sql.DB
	queries *sqlcgen.Queries
}

func NewStore(db *sql.DB) *Store {
	return &Store{db: db, queries: sqlcgen.New(db)}
}

// Save upserts strategy and replaces its subscription rows to match
// strategy.Subscriptions, in one transaction - a strategy's subscriptions
// have no independent identity of their own, so "save" always means "make
// the stored set exactly this set" rather than a incremental add/remove.
func (s *Store) Save(ctx context.Context, strategy *domain.Strategy) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	q := s.queries.WithTx(tx)

	if err := q.UpsertStrategy(ctx, sqlcgen.UpsertStrategyParams{
		ID:           strategy.ID,
		Name:         strategy.Name,
		Status:       string(strategy.Status),
		Version:      int64(strategy.Version),
		Identifier:   strategy.Identifier,
		LastError:    strategy.LastError,
		Profile:      strategy.Profile,
		Token:        strategy.Token,
		LastSignal:   strategy.LastSignal,
		LastSignalAt: toNullTime(strategy.LastSignalAt),
	}); err != nil {
		return err
	}

	if err := q.DeleteStrategySubscriptions(ctx, strategy.ID); err != nil {
		return err
	}
	for _, sub := range strategy.Subscriptions {
		if err := q.InsertStrategySubscription(ctx, sqlcgen.InsertStrategySubscriptionParams{
			StrategyID: strategy.ID,
			Symbol:     sub.Symbol,
			Timeframe:  sub.Timeframe,
		}); err != nil {
			return err
		}
	}

	return tx.Commit()
}

func (s *Store) Get(ctx context.Context, id uuid.UUID) (*domain.Strategy, error) {
	row, err := s.queries.GetStrategy(ctx, id)
	if err != nil {
		return nil, err
	}

	subRows, err := s.queries.ListStrategySubscriptions(ctx, id)
	if err != nil {
		return nil, err
	}

	return &domain.Strategy{
		ID:            row.ID,
		Name:          row.Name,
		Status:        domain.Status(row.Status),
		Version:       uint64(row.Version),
		Identifier:    row.Identifier,
		LastError:     row.LastError,
		Profile:       row.Profile,
		Token:         row.Token,
		LastSignal:    row.LastSignal,
		LastSignalAt:  fromNullTime(row.LastSignalAt),
		Subscriptions: toSubscriptions(subRows),
	}, nil
}

func (s *Store) Delete(ctx context.Context, id uuid.UUID) error {
	return s.queries.DeleteStrategy(ctx, id)
}

func (s *Store) List(ctx context.Context) ([]*domain.Strategy, error) {
	rows, err := s.queries.ListStrategies(ctx)
	if err != nil {
		return nil, err
	}

	strategies := make([]*domain.Strategy, len(rows))
	for i, row := range rows {
		subRows, err := s.queries.ListStrategySubscriptions(ctx, row.ID)
		if err != nil {
			return nil, err
		}
		strategies[i] = &domain.Strategy{
			ID:            row.ID,
			Name:          row.Name,
			Status:        domain.Status(row.Status),
			Version:       uint64(row.Version),
			Identifier:    row.Identifier,
			LastError:     row.LastError,
			Profile:       row.Profile,
			Token:         row.Token,
			LastSignal:    row.LastSignal,
			LastSignalAt:  fromNullTime(row.LastSignalAt),
			Subscriptions: toSubscriptions(subRows),
		}
	}
	return strategies, nil
}

// ListAllActiveSubscriptions returns every (strategy, symbol, timeframe)
// triple currently eligible to be triggered - used by the dispatcher on
// every incoming live bar.
func (s *Store) ListAllActiveSubscriptions(ctx context.Context) ([]domain.ActiveSubscription, error) {
	rows, err := s.queries.ListAllActiveSubscriptions(ctx)
	if err != nil {
		return nil, err
	}

	subs := make([]domain.ActiveSubscription, len(rows))
	for i, row := range rows {
		subs[i] = domain.ActiveSubscription{
			StrategyID: row.StrategyID,
			Symbol:     row.Symbol,
			Timeframe:  row.Timeframe,
		}
	}
	return subs, nil
}

func toSubscriptions(rows []sqlcgen.ListStrategySubscriptionsRow) []domain.Subscription {
	subs := make([]domain.Subscription, len(rows))
	for i, row := range rows {
		subs[i] = domain.Subscription{Symbol: row.Symbol, Timeframe: row.Timeframe}
	}
	return subs
}

func toNullTime(t *time.Time) sql.NullTime {
	if t == nil {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: *t, Valid: true}
}

func fromNullTime(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	return &t.Time
}
