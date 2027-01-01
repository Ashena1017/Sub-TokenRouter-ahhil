package upgrade

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
)

// supervisor.go owns one serving child and executable switches across that
// child's lifetime. The parent remains alive while the child drains, database
// preparation runs, and the selected executable starts. A local Unix listener
// exposes capability-protected progress independently of the business server.
//
// Every switch records its phase before changing persistent files or processes.
// Candidates must pass their own read-only preflight and short preparation
// commands. A failed start can restore the saved predecessor only after that
// predecessor accepts the current database. Interrupted switches recover through
// the same compatibility check. Unresolved failures keep the parent alive for
// inspection instead of delegating an unbounded crash loop to Docker.

// childProcess publishes Wait's result before closing its completion channel.
type childProcess struct {
	// lock is borrowed from Supervise and inherited by the child, keeping the
	// runtime directory exclusive until both processes have closed their copies.
	lock    *os.File
	command *exec.Cmd     // owned serving subprocess
	done    chan struct{} // process completion notification
	err     error         // result published before done
	token   string        // per-process readiness capability
}

// Supervise runs the serving executable and consumes durable update handoffs.
// Invoke once in the outer process, with the configured business listener port.
// Context cancellation drains the child; the Unix status listener remains open
// until that drain finishes or its bounded waiting period expires.
//
// A filesystem lock prevents two parents from sharing the runtime directory.
// Each child inherits that lock and receives SIGTERM if its creating parent
// thread exits, retaining exclusion throughout any orphaned graceful drain.
// Pending operations survive process replacement and container restarts. On
// interrupted operations the predecessor must pass current schema inspection
// before restoration, and a failure leaves the executable and database available
// for operator recovery. The parent never restores a database backup.
// Ordinary startup failures return to the service manager and cancellation drains
// the child without creating an update operation. Only an identified recovery
// retains a failed readiness result for operator intervention.
func Supervise(ctx context.Context, port int) error {
	exe, err := Executable()
	if err != nil {
		return err
	}
	dir, err := Directory()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "supervisor.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("supervisor already running: %w", err)
	}
	// A crashed preparation leaves no published handoff. The parent exclusively
	// owns this directory now, so its stale admission marker can be retired.
	if err := os.Remove(filepath.Join(dir, "admission")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	socket := filepath.Join(dir, "status.sock")
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	// The listener has no write routes. A reverse proxy from another Unix user
	// can connect, but each read still requires the private per-operation capability.
	if err := os.Chmod(socket, 0o666); err != nil {
		return err
	}
	statusServer := &http.Server{Handler: http.HandlerFunc(serveStatus), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 10 * time.Second}
	defer func() { _ = statusServer.Close() }()
	go func() { _ = statusServer.Serve(listener) }()
	state, err := ReadState()
	if err != nil {
		return err
	}
	// Early builds stored ordinary startup failures without an update identity.
	// Those records have no saved predecessor, so retry the installed executable.
	if state.Phase == "needs_attention" && state.ID == "" {
		state = &State{Phase: "idle"}
		if err := publish(dir, state); err != nil {
			return err
		}
	}
	if state.Active() {
		state.Error = "An interrupted update requires recovery of the saved compatible executable."
		if err := recoverExecutable(ctx, exe, dir, state); err != nil {
			state.Phase = "needs_attention"
			state.Error = err.Error()
			_ = publish(dir, state)
			<-ctx.Done()
			return nil
		}
	}
	child, err := startChild(exe, lock)
	if err != nil {
		return err
	}
	defer func() { _ = child.stop() }()
	if err := child.awaitReady(ctx, port); err != nil {
		// A stop during initial readiness does not imply a failed update. Retain
		// any existing operation so a later start can resume its actual recovery.
		if ctx.Err() != nil {
			return nil
		}
		if state.Phase != "recovering" {
			return fmt.Errorf("initial application startup: %w", err)
		}
		state.Phase = "needs_attention"
		state.Error = err.Error()
		_ = publish(dir, state)
		_ = child.stop()
		<-ctx.Done()
		return nil
	}
	if state.Phase == "recovering" {
		state.Phase = "recovered"
		if err := publish(dir, state); err != nil {
			return err
		}
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-child.done:
			if child.err != nil {
				state.Phase = "needs_attention"
				state.Error = "Serving process exited unexpectedly; inspect application logs."
				_ = publish(dir, state)
				<-ctx.Done()
				return nil
			}
			child, err = startChild(exe, lock)
			if err == nil {
				err = child.awaitReady(ctx, port)
			}
			if err != nil {
				return err
			}
		case <-ticker.C:
			if _, err := os.Stat(filepath.Join(dir, "pending.json")); errors.Is(err, os.ErrNotExist) {
				continue
			}
			state, err = ReadState()
			if err != nil {
				return err
			}
			if !state.Active() {
				continue
			}
			child, err = switchExecutable(ctx, exe, dir, port, state, child)
			if err != nil {
				state.Phase = "needs_attention"
				state.Error = err.Error()
				_ = publish(dir, state)
				<-ctx.Done()
				return nil
			}
		}
	}
}

// serveStatus exposes redacted operation state to holders of its read capability.
// The reverse proxy forwards X-Update-Token and must disable response caching.
// Unknown paths and capabilities receive no operation details or configuration.
func serveStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet || r.URL.Path != "/__tokenrouter/update-status" {
		http.NotFound(w, r)
		return
	}
	state, err := ReadState()
	if err != nil {
		http.Error(w, "state unavailable", http.StatusServiceUnavailable)
		return
	}
	if state.Token == "" || subtle.ConstantTimeCompare([]byte(state.Token), []byte(r.Header.Get("X-Update-Token"))) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	state.Token = ""
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(state)
}

// publish makes a parent-owned phase visible before retiring the pending handoff.
// Write failure leaves the handoff available for recovery. All phase transitions
// use this order so readers can always find either pending or durable state.
// Removing pending first would let a crash erase an accepted operation before
// its replacement phase becomes durable. A failed removal or directory sync
// therefore stops further process changes; the next supervisor reads whichever
// complete record survived and applies the ordinary interrupted-operation checks.
func publish(dir string, state *State) error {
	if err := writeState(filepath.Join(dir, "state.json"), state); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, "pending.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDirectory(dir)
}

// startChild launches one serving process with readiness identity and runtime ownership.
// The caller retains lock until supervision finishes and stops this child before
// replacing it. The child inherits the same open-file lock, so an orphan retains
// exclusion while handling the kernel's parent-death termination signal.
//
// Linux associates that signal with the thread creating the process. Starting
// and waiting on one locked runtime thread keeps that thread alive until child
// exit. Wait publishes its result before closing done, allowing readiness and
// shutdown observers to read the result after receiving completion.
func startChild(exe string, lock *os.File) (*childProcess, error) {
	child := &childProcess{command: exec.Command(exe), done: make(chan struct{}), token: randomID(), lock: lock}
	child.command.Env = append(os.Environ(), "TOKENROUTER_CHILD=1", "TOKENROUTER_EXECUTABLE="+exe, "TOKENROUTER_READY_TOKEN="+child.token)
	child.command.Stdout = os.Stdout
	child.command.Stderr = os.Stderr
	child.command.ExtraFiles = []*os.File{lock}
	child.command.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	started := make(chan error, 1)
	// Keep the creator thread alive through Wait: releasing it earlier could
	// terminate a healthy child when Go retires that otherwise unused OS thread.
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := child.command.Start()
		started <- err
		if err == nil {
			child.err = child.command.Wait()
		} else {
			child.err = err
		}
		close(child.done)
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return child, nil
}

// stop requests graceful application drain and bounds how long the parent waits.
// A timeout leaves the child untouched and forbids executable switching; callers
// retain the process handle for inspection or a later shutdown attempt.
func (c *childProcess) stop() error {
	if c == nil {
		return nil
	}
	select {
	case <-c.done:
		return c.err
	default:
	}
	if err := c.command.Process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	timer := time.NewTimer(170 * time.Second)
	defer timer.Stop()
	select {
	case <-c.done:
		return c.err
	case <-timer.C:
		return fmt.Errorf("application drain exceeded 170 seconds; executable switch stopped")
	}
}

// awaitReady observes the new process's dependency-aware readiness endpoint.
// Success requires the expected commit and this process's random capability.
// Timeout and early exit return errors while leaving process cleanup to callers.
func (c *childProcess) awaitReady(ctx context.Context, port int) error {
	if c == nil {
		return fmt.Errorf("serving process was not started")
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	client, err := httpclient.GetClient(httpclient.Options{Timeout: 3 * time.Second, AllowPrivateHosts: true, HTTP1Only: true})
	if err != nil {
		return err
	}
	expected, err := Inspect(ctx, c.command.Path)
	if err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("readiness not reached: %w", ctx.Err())
		case <-c.done:
			return fmt.Errorf("application exited before readiness: %v", c.err)
		case <-ticker.C:
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/__tokenrouter/ready", nil)
			if err != nil {
				return err
			}
			request.Header.Set("X-Update-Token", c.token)
			response, err := client.Do(request)
			if err != nil {
				continue
			}
			var observed Build
			err = json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&observed)
			_ = response.Body.Close()
			if err == nil && response.StatusCode == http.StatusOK && observed == expected {
				return nil
			}
		}
	}
}

// switchExecutable drains the serving child, prepares schema, and starts the target.
// Every persistent transition precedes its side effect. A drain failure cancels
// the switch, while later failures restore the saved executable only after its
// own current-database compatibility check passes.
//
// Readiness success commits the operation's completed state. A failed candidate
// must finish shutdown before recovery begins, preventing overlapping business
// processes. Failure to drain or recover returns the surviving process handle
// and leaves the parent in an inspectable maintenance state.
func switchExecutable(ctx context.Context, exe, dir string, port int, state *State, child *childProcess) (*childProcess, error) {
	lock := child.lock
	candidate := filepath.Join(dir, state.ID, "candidate")
	digest, err := Digest(candidate)
	if err != nil || digest != state.SHA256 {
		return child, fmt.Errorf("staged executable digest differs")
	}
	if err := Check(ctx, candidate, "--update-preflight"); err != nil {
		state.Phase = "failed"
		state.Error = err.Error()
		return child, publish(dir, state)
	}
	state.Phase = "draining"
	if err := publish(dir, state); err != nil {
		return child, err
	}
	if err := child.stop(); err != nil {
		select {
		case <-child.done:
			state.Phase = "failed"
			state.Error = "Application drain failed; update cancelled."
			if err := publish(dir, state); err != nil {
				return child, err
			}
			replacement, startErr := startChild(exe, lock)
			if startErr != nil {
				return child, startErr
			}
			return replacement, replacement.awaitReady(ctx, port)
		default:
			return child, err
		}
	}
	state.Phase = "preparing"
	if err := publish(dir, state); err != nil {
		return child, err
	}
	err = Check(ctx, candidate, "--update-prepare")
	if err == nil {
		err = Copy(candidate, exe, 0o755)
	}
	if err == nil {
		state.Phase = "starting"
		err = publish(dir, state)
	}
	if err == nil {
		child, err = startChild(exe, lock)
		if err == nil {
			err = child.awaitReady(ctx, port)
		}
	}
	if err == nil {
		state.Phase = "completed"
		state.Error = ""
		return child, publish(dir, state)
	}
	state.Error = err.Error()
	if child != nil {
		stopErr := child.stop()
		select {
		case <-child.done:
		default:
			return child, stopErr
		}
	}
	if err := recoverExecutable(ctx, exe, dir, state); err != nil {
		return child, err
	}
	child, err = startChild(exe, lock)
	if err != nil {
		return child, err
	}
	if err := child.awaitReady(ctx, port); err != nil {
		return child, err
	}
	state.Phase = "recovered"
	return child, publish(dir, state)
}

// recoverExecutable restores the saved program after checking the current schema.
// The caller must ensure no serving child remains. Original failure text stays
// in the recovered operation so successful recovery cannot be mistaken for update success.
//
// The saved bytes and declared data generation are checked before database
// compatibility, and the recovering phase is persisted before replacement.
// Database contents are retained throughout recovery. An incompatible predecessor
// leaves the failed target available for a forward repair by the operator.
func recoverExecutable(ctx context.Context, exe, dir string, state *State) error {
	previous := filepath.Join(dir, state.ID, "previous")
	digest, err := Digest(previous)
	if err != nil || digest != state.PreviousSHA256 {
		return fmt.Errorf("saved executable is unavailable or changed")
	}
	if _, err := Inspect(ctx, previous); err != nil {
		return err
	}
	if err := Check(ctx, previous, "--update-preflight"); err != nil {
		return fmt.Errorf("automatic recovery blocked: %w", err)
	}
	state.Phase = "recovering"
	if err := publish(dir, state); err != nil {
		return err
	}
	return Copy(previous, exe, 0o755)
}
