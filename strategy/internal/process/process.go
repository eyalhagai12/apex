package process

import (
	"apex/internal/domain"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// startupGracePeriod is how long run() waits after a successful Start()
// before reporting the deploy itself as successful. A script that's broken
// in a way that kills it almost immediately (bad interpreter invocation,
// import/syntax error, missing file) reliably exits within a few hundred ms
// even accounting for a cold interpreter start - this gives comfortable
// margin without meaningfully slowing down a healthy deploy.
const startupGracePeriod = 1 * time.Second

// maxCapturedOutput bounds how much of a process's stdout/stderr is kept in
// memory for diagnostics - enough for a Python traceback, small enough to
// comfortably log or persist to the strategies.last_error column.
const maxCapturedOutput = 8 << 10 // 8KB

// outputBuffer is an io.Writer that keeps only the most recent
// maxCapturedOutput bytes written to it (the tail, since a traceback/error
// is usually the last thing a crashing process prints), safe for concurrent
// use since it's written to by the child process's own goroutines and read
// by whichever goroutine reports the exit.
type outputBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *outputBuffer) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.buf.Write(p)
	if o.buf.Len() > maxCapturedOutput {
		tail := append([]byte(nil), o.buf.Bytes()[o.buf.Len()-maxCapturedOutput:]...)
		o.buf.Reset()
		o.buf.Write(tail)
	}
	return len(p), nil
}

func (o *outputBuffer) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

// managedProcess tracks one running strategy process. mp.done is written to
// exactly once, by the goroutine that calls cmd.Wait(); it has exactly two
// possible readers, never both for the same process:
//   - run()'s own startup-grace select, if the process dies within
//     startupGracePeriod (supervise is never started in that case), or
//   - supervise(), for every process that survives the grace period.
//
// stop()/forceStop() never read mp.done directly - they wait on exitReady
// (closed by supervise once it has recorded exitErr) so there's no race
// between a deliberate Teardown and the crash-detection path over the same
// channel value.
type managedProcess struct {
	cmd    *exec.Cmd
	done   chan error
	output *outputBuffer

	stopMu    sync.Mutex
	stopping  bool
	exitErr   error
	exitReady chan struct{}
}

// run starts scriptPath as a managed child process. If it survives
// startupGracePeriod, run returns success and a goroutine (supervise)
// continues watching it: onExit is invoked exactly once, with the process's
// exit error and captured output, if and only if the process later exits
// without a preceding stop() call (i.e. it crashed on its own rather than
// being deliberately torn down).
//
// If the process instead dies within the grace period, run itself returns
// that as an error (with captured output included) - this is what surfaces
// an immediately-broken deploy synchronously to the caller instead of
// silently marking it active.
func run(scriptPath string, onExit func(err error, output string)) (*managedProcess, error) {
	out := &outputBuffer{}

	cmd := exec.Command("python", scriptPath)
	cmd.Stdout = io.MultiWriter(os.Stdout, out)
	cmd.Stderr = io.MultiWriter(os.Stderr, out)

	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
	}

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	p := &managedProcess{
		cmd:       cmd,
		done:      make(chan error, 1),
		output:    out,
		exitReady: make(chan struct{}),
	}

	go func() {
		p.done <- cmd.Wait()
	}()

	select {
	case err := <-p.done:
		return nil, fmt.Errorf("process exited during startup: %w (output: %s)", err, p.output.String())
	case <-time.After(startupGracePeriod):
	}

	go p.supervise(onExit)

	return p, nil
}

// supervise is the sole reader of mp.done for any process that survived the
// startup grace period. It records the eventual exit result for stop() to
// pick up via exitReady, and - only if the exit wasn't caused by a
// deliberate stop() - reports it upward via onExit.
func (mp *managedProcess) supervise(onExit func(err error, output string)) {
	err := <-mp.done

	mp.stopMu.Lock()
	mp.exitErr = err
	stopping := mp.stopping
	close(mp.exitReady)
	mp.stopMu.Unlock()

	if stopping {
		return
	}
	onExit(err, mp.output.String())
}

func (mp *managedProcess) stop(timeout time.Duration) error {
	mp.stopMu.Lock()
	mp.stopping = true
	mp.stopMu.Unlock()

	pid := uint32(mp.cmd.Process.Pid)

	if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, pid); err != nil {
		return mp.forceStop()
	}

	select {
	case <-mp.exitReady:
		return mp.exitErr
	case <-time.After(timeout):
		return mp.forceStop()
	}
}

func (mp *managedProcess) forceStop() error {
	kill := exec.Command("taskkill", "/T", "/F", "/PID",
		strconv.Itoa(mp.cmd.Process.Pid))
	kill.Run()
	<-mp.exitReady
	return mp.exitErr
}

type ProcessDeployer struct {
	activeProcesses map[string]*managedProcess
	rw              sync.RWMutex
}

func New() *ProcessDeployer {
	return &ProcessDeployer{
		activeProcesses: make(map[string]*managedProcess, 10),
		rw:              sync.RWMutex{},
	}
}

// Deploy starts strategy.Path as a managed process. onExit is invoked
// exactly once if the process later exits on its own (crashes) rather than
// via a deliberate Teardown - Deploy wraps it to also remove the dead entry
// from activeProcesses first, so a subsequent Teardown for the same key
// correctly reports "no such process" instead of operating on stale state.
func (pd *ProcessDeployer) Deploy(ctx context.Context, strategy *domain.Strategy, onExit func(err error, output string)) (string, error) {
	key := strategy.ID.String()

	mp, err := run(strategy.Path, func(exitErr error, output string) {
		pd.rw.Lock()
		delete(pd.activeProcesses, key)
		pd.rw.Unlock()
		onExit(exitErr, output)
	})
	if err != nil {
		return "", err
	}

	pd.rw.Lock()
	pd.activeProcesses[key] = mp
	pd.rw.Unlock()

	return key, nil
}

func (pd *ProcessDeployer) Teardown(ctx context.Context, key string) error {
	pd.rw.RLock()
	process, ok := pd.activeProcesses[key]
	pd.rw.RUnlock()
	if !ok {
		return errors.New("no such process")
	}

	if err := process.stop(30 * time.Second); err != nil {
		return err
	}

	pd.rw.Lock()
	delete(pd.activeProcesses, key)
	pd.rw.Unlock()

	return nil
}
