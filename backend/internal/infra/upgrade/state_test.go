package upgrade

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// state_test.go exercises admission and durable handoff independently of switching.
// A temporary Unix listener models a live supervisor while assertions inspect
// unchanged serving bytes, rejected duplicate preparation, and recovery records.

// TestQueueRejectsUnavailableSupervisor keeps the serving executable untouched.
// A child flag alone cannot authorize an update when no parent status socket
// is listening, so no pending record may be published in this state.
func TestQueueRejectsUnavailableSupervisor(t *testing.T) {
	fixture := newFixtureEnvironment(t)
	require.ErrorContains(t, Queue(t.Context(), fixture.candidate), "supervisor is unavailable")
	_, err := os.Stat(filepath.Join(fixture.dir, ".upgrade", "pending.json"))
	require.True(t, os.IsNotExist(err))
}

// TestQueueKeepsSourceAndRejectsDuplicate publishes one immutable prepared operation.
// Another submission must not replace that operation, while cancellation and
// incompatible metadata must fail before any serving executable replacement.
func TestQueueKeepsSourceAndRejectsDuplicate(t *testing.T) {
	fixture := newFixtureEnvironment(t)
	dir := filepath.Join(fixture.dir, ".upgrade")
	require.NoError(t, os.Mkdir(dir, 0o700))
	listener, err := net.Listen("unix", filepath.Join(dir, "status.sock"))
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()
	configuration := []byte("server:\n  port: 4321\n")
	require.NoError(t, os.WriteFile(os.Getenv("CONFIG_FILE"), configuration, 0o600))
	require.ErrorIs(t, Queue(t.Context(), fixture.exe), ErrAlreadyCurrent)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	require.Error(t, Queue(cancelled, fixture.candidate))
	require.NoError(t, Queue(t.Context(), fixture.candidate))
	pending, err := ReadState()
	require.NoError(t, err)
	require.Equal(t, "queued", pending.Phase)
	require.NotEmpty(t, pending.Token)
	saved, err := os.ReadFile(filepath.Join(dir, pending.ID, "config.yaml"))
	require.NoError(t, err)
	require.Equal(t, configuration, saved)
	original, err := Inspect(t.Context(), fixture.exe)
	require.NoError(t, err)
	require.Equal(t, "old", original.Commit)
	require.ErrorContains(t, Queue(t.Context(), fixture.candidate), "queued")
	after, err := ReadState()
	require.NoError(t, err)
	require.Equal(t, pending.ID, after.ID)
}

// TestReadStateRejectsUnknownPhase refuses a syntactically valid damaged record.
// An unrecognized phase cannot safely authorize another executable operation;
// reporting idle would discard the only persistent recovery information.
func TestReadStateRejectsUnknownPhase(t *testing.T) {
	fixture := newFixtureEnvironment(t)
	dir := filepath.Join(fixture.dir, ".upgrade")
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"phase":"unknown","id":"damaged"}`), 0o600))
	_, err := ReadState()
	require.ErrorContains(t, err, "phase")
}

// TestSupervisorRecoversInterruptedHandoff starts with a fully durable queued operation.
// The newly started parent must inspect and restore the saved source, observe
// readiness, and retain the interrupted operation rather than repeat its switch.
func TestSupervisorRecoversInterruptedHandoff(t *testing.T) {
	fixture := newFixtureEnvironment(t)
	dir := filepath.Join(fixture.dir, ".upgrade")
	require.NoError(t, os.Mkdir(dir, 0o700))
	listener, err := net.Listen("unix", filepath.Join(dir, "status.sock"))
	require.NoError(t, err)
	require.NoError(t, Queue(t.Context(), fixture.candidate))
	require.NoError(t, listener.Close())
	fixture.supervise(t)
	state := waitPhase(t, "recovered")
	require.Contains(t, state.Error, "interrupted")
	original, err := Inspect(t.Context(), fixture.exe)
	require.NoError(t, err)
	require.Equal(t, "old", original.Commit)
}
