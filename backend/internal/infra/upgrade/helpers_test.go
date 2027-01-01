package upgrade

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// helpers_test.go creates disposable executable fixtures and bounded observation.
// Tests use short temporary paths for Unix sockets and ephemeral loopback ports;
// all environment changes, files, listeners, and child processes belong to one test.

// fixtureEnvironment identifies private files and ports used by one supervisor scenario.
type fixtureEnvironment struct {
	dir       string // owned temporary directory
	exe       string // stable serving executable
	candidate string // staged target executable
	trace     string // process transition log
	address   string // ephemeral loopback listener
	port      int    // readiness listener port
}

// newFixtureEnvironment creates the old and target scripts and installs scoped environment.
// Tests using this helper must remain sequential because Running describes process
// identity. Cleanup restores identity and removes only the test-owned directory.
func newFixtureEnvironment(t *testing.T) *fixtureEnvironment {
	t.Helper()
	dir, err := os.MkdirTemp("", "tru-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	tcpAddress, ok := listener.Addr().(*net.TCPAddr)
	require.True(t, ok)
	port := tcpAddress.Port
	require.NoError(t, listener.Close())
	fixture := &fixtureEnvironment{dir: dir, exe: filepath.Join(dir, "tokenrouter"), candidate: filepath.Join(dir, "target"), trace: filepath.Join(dir, "trace"), address: address, port: port}
	old := Running
	Running = Build{Version: "0.6.7", Commit: "old", Protocol: 1, DataEpoch: 1}
	t.Cleanup(func() { Running = old })
	t.Setenv("TOKENROUTER_EXECUTABLE", fixture.exe)
	t.Setenv("TOKENROUTER_CHILD", "1")
	t.Setenv("CONFIG_FILE", filepath.Join(dir, "config.yaml"))
	fixture.writeBinary(t, fixture.exe, "old")
	fixture.writeBinary(t, fixture.candidate, "new")
	return fixture
}

// writeBinary builds a shell fixture whose control flags model database outcomes.
// The serving branch reexecutes this test binary in isolated fixture mode. Every
// shell value is quoted and comes from the test's temporary environment.
func (f *fixtureEnvironment) writeBinary(t *testing.T, path, commit string) {
	t.Helper()
	binary, err := os.Executable()
	require.NoError(t, err)
	build, _ := json.Marshal(Build{Version: "0.6.7", Commit: commit, Protocol: 1, DataEpoch: 1})
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	script := "#!/bin/sh\ncase \"$1\" in\n" +
		"--build-info) printf '%s\\n' " + quote(string(build)) + "; exit 0;;\n" +
		"--update-preflight) test ! -f " + quote(filepath.Join(f.dir, "deny-"+commit)) + "; exit $?;;\n" +
		"--update-prepare) printf '%s\\n' " + quote("prepare:"+commit) + " >> " + quote(f.trace) + "; test ! -f " + quote(filepath.Join(f.dir, "prepare-failure")) + "; exit $?;;\n" +
		"esac\nexport TR_UPGRADE_FIXTURE=1\n" +
		"export TR_FIXTURE_BUILD=" + quote(string(build)) + "\n" +
		"export TR_FIXTURE_ADDRESS=" + quote(f.address) + "\n" +
		"export TR_FIXTURE_TRACE=" + quote(f.trace) + "\n" +
		"export TR_FIXTURE_START_FAILURE=" + quote(filepath.Join(f.dir, "start-failure-"+commit)) + "\n" +
		"export TR_FIXTURE_DRAIN_FAILURE=" + quote(filepath.Join(f.dir, "drain-failure-"+commit)) + "\n" +
		"exec " + quote(binary) + "\n"
	require.NoError(t, os.WriteFile(path, []byte(script), 0o700))
}

// supervise starts a parent scoped to the test and waits for the first child.
// Cleanup cancels that parent and awaits its drain before fixture files disappear.
// A bounded wait makes leaked or blocked child processes visible as test failures.
func (f *fixtureEnvironment) supervise(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Supervise(ctx, f.port) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(8 * time.Second):
			t.Error("fixture supervisor did not stop")
		}
	})
	require.Eventually(t, func() bool { raw, _ := os.ReadFile(f.trace); return strings.Contains(string(raw), "start:") }, 4*time.Second, 20*time.Millisecond)
}

// waitPhase waits for a durable terminal phase or reports the observed state.
func waitPhase(t *testing.T, phase string) *State {
	t.Helper()
	var observed *State
	require.Eventually(t, func() bool {
		value, err := ReadState()
		if err == nil {
			observed = value
		}
		return err == nil && value.Phase == phase
	}, 12*time.Second, 25*time.Millisecond, "wanted %s", phase)
	return observed
}
