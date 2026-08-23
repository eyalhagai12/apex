package process

import (
	"apex/strategy/domain"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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
//
// pythonExe is the profile venv's interpreter (see PythonExeForProfile),
// env is the full environment to run it under (including the
// APEX_STRATEGY_ID/APEX_STRATEGY_TOKEN/APEX_API_BASE vars the wrapper reads
// to talk back to Go). cmd.Dir is set to scriptPath's directory so Python's
// own script-directory sys.path[0] behavior resolves wrapper.py's
// `import user_strategy` against the file written next to it.
func run(scriptPath, pythonExe string, env []string, onExit func(err error, output string)) (*managedProcess, error) {
	out := &outputBuffer{}

	cmd := exec.Command(pythonExe, scriptPath)
	cmd.Dir = filepath.Dir(scriptPath)
	cmd.Env = env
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
	// apiBase is Go's own internal API base URL (e.g.
	// "http://127.0.0.1:8080/internal"), handed to every deployed process
	// as APEX_API_BASE so its wrapper knows where to call back.
	apiBase string
}

func New(apiBase string) *ProcessDeployer {
	return &ProcessDeployer{
		activeProcesses: make(map[string]*managedProcess, 10),
		rw:              sync.RWMutex{},
		apiBase:         apiBase,
	}
}

// Deploy resolves strategy.Profile to that profile's venv interpreter,
// builds the wrapper's environment (inheriting the current process's own
// env, plus APEX_STRATEGY_ID/APEX_STRATEGY_TOKEN/APEX_API_BASE) and starts
// strategy.Path (the wrapper entrypoint) as a managed process. onExit is
// invoked exactly once if the process later exits on its own (crashes)
// rather than via a deliberate Teardown - Deploy wraps it to also remove
// the dead entry from activeProcesses first, so a subsequent Teardown for
// the same key correctly reports "no such process" instead of operating on
// stale state.
func (pd *ProcessDeployer) Deploy(ctx context.Context, strategy *domain.Strategy, onExit func(err error, output string)) (string, error) {
	key := strategy.ID.String()

	pythonExe, err := PythonExeForProfile(strategy.Profile)
	if err != nil {
		return "", err
	}

	env := append(os.Environ(),
		"APEX_STRATEGY_ID="+strategy.ID.String(),
		"APEX_STRATEGY_TOKEN="+strategy.Token,
		"APEX_API_BASE="+pd.apiBase,
	)

	mp, err := run(strategy.Path, pythonExe, env, func(exitErr error, output string) {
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
