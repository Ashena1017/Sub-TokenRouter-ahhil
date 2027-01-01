package upgrade

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// supervisor_test.go exercises actual disposable child processes and update files.
// Scenarios observe startup ordering, compatible recovery, interrupted handoffs,
// and capability-protected progress without touching the production executable.

// TestSupervisorInitialCancellationKeepsIdle cancels a live child before readiness.
// A normal stop must leave no interrupted update or recovery requirement, and
// the next startup in the same runtime directory must reach its serving child.
func TestSupervisorInitialCancellationKeepsIdle(t *testing.T) {
	fixture := newFixtureEnvironment(t)
	hold := filepath.Join(fixture.dir, "hold-ready")
	require.NoError(t, os.WriteFile(hold, nil, 0o600))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Supervise(ctx, fixture.port) }()
	// Cancellation is registered before assertions so an early failure still
	// stops this test's child before the temporary runtime directory is removed.
	t.Cleanup(cancel)
	require.Eventually(t, func() bool {
		raw, _ := os.ReadFile(fixture.trace)
		return strings.Contains(string(raw), "start:")
	}, 4*time.Second, 20*time.Millisecond)
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(8 * time.Second):
		t.Fatal("cancelled supervisor did not exit")
	}
	state, err := ReadState()
	require.NoError(t, err)
	require.Equal(t, "idle", state.Phase)
	require.False(t, state.Active())
	require.NoError(t, os.Remove(hold))
	require.NoError(t, os.Remove(fixture.trace))
	fixture.supervise(t)
}

// TestSupervisorInitialFailureReturns rejects the initial application startup.
// The error must reach the service manager within the startup budget, retaining
// idle update history so a corrected configuration can start normally.
func TestSupervisorInitialFailureReturns(t *testing.T) {
	fixture := newFixtureEnvironment(t)
	marker := filepath.Join(fixture.dir, "start-failure-old")
	require.NoError(t, os.WriteFile(marker, nil, 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err := Supervise(ctx, fixture.port)
	require.ErrorContains(t, err, "application exited before readiness")
	require.NoError(t, ctx.Err())
	state, err := ReadState()
	require.NoError(t, err)
	require.Equal(t, "idle", state.Phase)
	require.NoError(t, os.Remove(marker))
	fixture.supervise(t)
}

// TestSupervisorRestartsAfterUnscopedStartupFailure loads an early build's startup error.
// Without an operation identity there are no saved update files to recover, so
// the installed executable must get a normal startup attempt.
func TestSupervisorRestartsAfterUnscopedStartupFailure(t *testing.T) {
	fixture := newFixtureEnvironment(t)
	dir := filepath.Join(fixture.dir, ".upgrade")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, writeState(filepath.Join(dir, "state.json"), &State{Phase: "needs_attention", Error: "readiness cancelled"}))
	fixture.supervise(t)
}

// TestSupervisorParentDeathRetainsExclusiveDrain kills an isolated supervisor.
// Its child must receive termination and retain the runtime lock until drainage
// finishes, so a replacement supervisor cannot overlap the surviving process.
func TestSupervisorParentDeathRetainsExclusiveDrain(t *testing.T) {
	fixture := newFixtureEnvironment(t)
	hold := filepath.Join(fixture.dir, "hold-drain")
	require.NoError(t, os.WriteFile(hold, nil, 0o600))
	binary, err := os.Executable()
	require.NoError(t, err)
	parent := exec.Command(binary)
	parent.Env = append(os.Environ(), "TR_UPGRADE_PARENT=1", "TR_FIXTURE_PORT="+strconv.Itoa(fixture.port))
	parent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, parent.Start())
	// The process group belongs solely to this fixture. Cleanup also terminates
	// an orphan when the behavior under test fails before its normal drain.
	t.Cleanup(func() {
		_ = os.Remove(hold)
		_ = syscall.Kill(-parent.Process.Pid, syscall.SIGKILL)
		_ = parent.Wait()
	})
	require.Eventually(t, func() bool { raw, _ := os.ReadFile(fixture.trace); return strings.Contains(string(raw), "start:") }, 4*time.Second, 20*time.Millisecond)
	require.NoError(t, parent.Process.Kill())
	require.Error(t, parent.Wait())
	require.Eventually(t, func() bool { _, err := os.Stat(hold + "-started"); return err == nil }, 2*time.Second, 20*time.Millisecond)
	lock, err := os.OpenFile(filepath.Join(fixture.dir, ".upgrade", "supervisor.lock"), os.O_RDWR, 0o600)
	require.NoError(t, err)
	defer func() { _ = lock.Close() }()
	require.ErrorIs(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB), syscall.EWOULDBLOCK)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	require.ErrorContains(t, Supervise(ctx, fixture.port), "supervisor already running")
	require.NoError(t, os.Remove(hold))
	require.Eventually(t, func() bool { return syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil }, 3*time.Second, 20*time.Millisecond)
	require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_UN))
	fixture.supervise(t)
}

// TestSupervisorCompletesAfterReadiness switches distinct same-version fixtures.
// It requires old-process exit before preparation and new startup, retained
// recovery bytes, and a completed state carrying the exact candidate digest.
func TestSupervisorCompletesAfterReadiness(t *testing.T) {
	fixture := newFixtureEnvironment(t)
	original, err := os.ReadFile(fixture.exe)
	require.NoError(t, err)
	fixture.supervise(t)
	require.NoError(t, Queue(t.Context(), fixture.candidate))
	state := waitPhase(t, "completed")
	require.Equal(t, "new", state.Target.Commit)
	digest, err := Digest(fixture.exe)
	require.NoError(t, err)
	require.Equal(t, state.SHA256, digest)
	saved, err := os.ReadFile(filepath.Join(fixture.dir, ".upgrade", state.ID, "previous"))
	require.NoError(t, err)
	require.Equal(t, original, saved)
	trace, err := os.ReadFile(fixture.trace)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(trace)), "\n")
	require.Len(t, lines, 4)
	require.Contains(t, lines[0], "start:")
	require.Contains(t, lines[1], "stop:")
	require.Equal(t, "prepare:new", lines[2])
	require.Contains(t, lines[3], "new")
}

// TestSupervisorFailedStartRestoresCompatibleBuild rejects target startup.
// Recovery must restart the saved source before recording recovered, while
// retaining the target failure and leaving the saved candidate available.
func TestSupervisorFailedStartRestoresCompatibleBuild(t *testing.T) {
	fixture := newFixtureEnvironment(t)
	require.NoError(t, os.WriteFile(filepath.Join(fixture.dir, "start-failure-new"), nil, 0o600))
	fixture.supervise(t)
	require.NoError(t, Queue(t.Context(), fixture.candidate))
	state := waitPhase(t, "recovered")
	require.NotEmpty(t, state.Error)
	build, err := Inspect(t.Context(), fixture.exe)
	require.NoError(t, err)
	require.Equal(t, "old", build.Commit)
}

// TestSupervisorBlocksIncompatibleRecovery changes source compatibility before failure.
// The parent must remain in needs_attention and keep the failed target bytes,
// never starting an old build that rejects the current database state.
func TestSupervisorBlocksIncompatibleRecovery(t *testing.T) {
	fixture := newFixtureEnvironment(t)
	require.NoError(t, os.WriteFile(filepath.Join(fixture.dir, "start-failure-new"), nil, 0o600))
	fixture.supervise(t)
	require.NoError(t, Queue(t.Context(), fixture.candidate))
	require.NoError(t, os.WriteFile(filepath.Join(fixture.dir, "deny-old"), nil, 0o600))
	state := waitPhase(t, "needs_attention")
	require.Contains(t, state.Error, "recovery blocked")
	build, err := Inspect(t.Context(), fixture.exe)
	require.NoError(t, err)
	require.Equal(t, "new", build.Commit)
}

// TestSupervisorRejectsIncompleteDrain models an application cleanup error.
// The candidate must never run preparation or replace source bytes; only the
// source is restarted and the operation retains its failed drain result.
func TestSupervisorRejectsIncompleteDrain(t *testing.T) {
	fixture := newFixtureEnvironment(t)
	require.NoError(t, os.WriteFile(filepath.Join(fixture.dir, "drain-failure-old"), nil, 0o600))
	fixture.supervise(t)
	require.NoError(t, Queue(t.Context(), fixture.candidate))
	waitPhase(t, "failed")
	build, err := Inspect(t.Context(), fixture.exe)
	require.NoError(t, err)
	require.Equal(t, "old", build.Commit)
	trace, err := os.ReadFile(fixture.trace)
	require.NoError(t, err)
	require.NotContains(t, string(trace), "prepare:")
}

// TestSupervisorStatusCapability sends independent status reads during an update.
// Unauthorized readers receive no state, and authorized responses redact the
// capability even though its authenticated owner can follow the operation.
func TestSupervisorStatusCapability(t *testing.T) {
	fixture := newFixtureEnvironment(t)
	fixture.supervise(t)
	require.NoError(t, Queue(t.Context(), fixture.candidate))
	state, err := ReadState()
	require.NoError(t, err)
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(fixture.dir, ".upgrade", "status.sock"))
	}}}
	t.Cleanup(client.CloseIdleConnections)
	for _, token := range []string{"wrong", state.Token} {
		request, err := http.NewRequest(http.MethodGet, "http://fixture/__tokenrouter/update-status", nil)
		require.NoError(t, err)
		request.Header.Set("X-Update-Token", token)
		response, err := client.Do(request)
		require.NoError(t, err)
		raw, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		require.NoError(t, err)
		if token == "wrong" {
			require.Equal(t, 401, response.StatusCode)
			continue
		}
		require.Equal(t, 200, response.StatusCode)
		var public State
		require.NoError(t, json.Unmarshal(raw, &public))
		require.Equal(t, state.ID, public.ID)
		require.Empty(t, public.Token)
	}
}
