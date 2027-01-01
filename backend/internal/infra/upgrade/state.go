package upgrade

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/config"
)

// state.go persists executable maintenance across application restarts. The
// serving child prepares an immutable candidate and previous executable before
// publishing a pending operation. The supervising parent owns subsequent state
// transitions, and readers can recover the operation after losing an HTTP reply.
//
// Each operation has a separate directory containing its executables and any
// available file configuration. Files are synced before atomic publication;
// the pending record is the final handoff. The previous executable is retained
// after completion, while compatibility is checked again against the actual
// database before recovery. A status capability grants read access to one
// operation and carries no authority to submit commands or read configuration.

var (
	// Running is assigned once by main before HTTP services or workers start.
	Running Build
	// ErrAlreadyCurrent reports identical executable bytes before maintenance admission.
	ErrAlreadyCurrent = errors.New("the selected executable is already running")
)

// Build identifies executable content and its declared maintenance compatibility generation.
type Build struct {
	Version   string `json:"version"`    // displayed release version
	Commit    string `json:"commit"`     // compiled source commit
	Protocol  int    `json:"protocol"`   // supported supervisor protocol
	DataEpoch int    `json:"data_epoch"` // supported business data generation
}

// State records a maintenance operation and the files needed for recovery.
type State struct {
	ID             string    `json:"id"`              // random operation identity
	Phase          string    `json:"phase"`           // persisted maintenance phase
	StartedAt      time.Time `json:"started_at"`      // operation acceptance timestamp
	UpdatedAt      time.Time `json:"updated_at"`      // last state transition
	Source         Build     `json:"source"`          // previous executable capabilities
	Target         Build     `json:"target"`          // candidate executable capabilities
	SHA256         string    `json:"sha256"`          // fixed candidate content digest
	PreviousSHA256 string    `json:"previous_sha256"` // saved executable digest
	Token          string    `json:"token,omitempty"` // read-only status capability
	Error          string    `json:"error,omitempty"` // operator failure description
}

// Executable resolves the stable application path shared with the supervising parent.
// Child processes receive this path through their environment. Standalone callers
// use the current executable and receive path-resolution failures directly.
func Executable() (string, error) {
	path := os.Getenv("TOKENROUTER_EXECUTABLE")
	if path == "" {
		var err error
		path, err = os.Executable()
		if err != nil {
			return "", err
		}
	}
	return filepath.EvalSymlinks(path)
}

// Directory returns the persistent maintenance directory beside the stable executable.
func Directory() (string, error) {
	path, err := Executable()
	return filepath.Join(filepath.Dir(path), ".upgrade"), err
}

// ReadState returns a pending handoff before the parent's most recent state.
// Missing state returns an idle view. Other read failures are reported rather
// than converting damaged recovery information into an apparently idle updater.
// Pending publication wins while both records exist, because the parent writes
// its durable phase before removing the handoff. Recognized phases and local
// operation identifiers are required before callers may use the result to
// authorize another update or locate saved executables.
func ReadState() (*State, error) {
	dir, err := Directory()
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"pending.json", "state.json"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var state State
		if err := json.Unmarshal(raw, &state); err != nil {
			return nil, err
		}
		switch state.Phase {
		case "idle", "queued", "draining", "preparing", "starting", "completed", "recovering", "recovered", "failed", "needs_attention":
		default:
			return nil, fmt.Errorf("unknown update phase %q", state.Phase)
		}
		if state.ID != "" && (filepath.Base(state.ID) != state.ID || state.ID == "." || state.ID == "..") {
			return nil, fmt.Errorf("invalid update operation identity")
		}
		return &state, nil
	}
	return &State{Phase: "idle"}, nil
}

// Active reports whether persisted maintenance still owns the next executable switch.
func (s *State) Active() bool {
	switch s.Phase {
	case "queued", "draining", "preparing", "starting", "recovering", "needs_attention":
		return true
	default:
		return false
	}
}

// Inspect reads candidate capabilities without initializing its application services.
// The caller supplies a trusted local executable downloaded through the release
// installer. A ten-second limit bounds malformed or obsolete command behavior.
func Inspect(ctx context.Context, path string) (Build, error) {
	var build Build
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// #nosec G702 -- Runs a checksum-verified local release executable directly, without a shell, to inspect its managed-update capabilities.
	raw, err := exec.CommandContext(ctx, path, "--build-info").Output()
	if err != nil {
		return build, fmt.Errorf("executable lacks managed update support: %w", err)
	}
	if err := json.Unmarshal(raw, &build); err != nil {
		return build, err
	}
	if build.Protocol != 1 || build.DataEpoch != Running.DataEpoch {
		return build, fmt.Errorf("executable maintenance or data generation is incompatible")
	}
	return build, nil
}

// Check invokes the candidate's database preflight or bounded preparation command.
// Callers choose one of the two internal flags. The command inherits deployment
// configuration, while captured diagnostics are limited in the returned error.
func Check(ctx context.Context, path, flag string) error {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, flag).CombinedOutput()
	if err == nil {
		return nil
	}
	message := strings.TrimSpace(string(out))
	if len(message) > 1600 {
		message = message[len(message)-1600:]
	}
	return fmt.Errorf("%s: %w: %s", flag, err, message)
}

// Queue prepares durable recovery files and publishes one candidate for the parent.
// Call through the application's serialized maintenance operation. Publication
// requires a live supervisor, compatible candidate capabilities, successful
// read-only database preflight, and differing executable bytes.
//
// The pending record is written after candidate and source files are synced.
// Before that record exists a failed attempt leaves the serving executable
// untouched. Recovery directories remain available for inspection, and an
// exclusive admission file prevents concurrent preparations from overwriting
// each other's handoff even when their request contexts differ.
func Queue(ctx context.Context, candidate string) error {
	if os.Getenv("TOKENROUTER_CHILD") != "1" {
		return fmt.Errorf("restart under the managed launcher before updating")
	}
	dir, err := Directory()
	if err != nil {
		return err
	}
	connection, err := net.DialTimeout("unix", filepath.Join(dir, "status.sock"), time.Second)
	if err != nil {
		return fmt.Errorf("managed supervisor is unavailable: %w", err)
	}
	_ = connection.Close()
	claim, err := os.OpenFile(filepath.Join(dir, "admission"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("another update preparation is active: %w", err)
	}
	_ = claim.Close()
	defer func() { _ = os.Remove(filepath.Join(dir, "admission")) }()
	old, err := ReadState()
	if err != nil {
		return err
	}
	if old.Active() {
		return fmt.Errorf("operation %s is %s", old.ID, old.Phase)
	}
	target, err := Inspect(ctx, candidate)
	if err != nil {
		return err
	}
	if err := Check(ctx, candidate, "--update-preflight"); err != nil {
		return err
	}
	exe, err := Executable()
	if err != nil {
		return err
	}
	source, err := Inspect(ctx, exe)
	if err != nil {
		return err
	}
	digest, err := Digest(candidate)
	if err != nil {
		return err
	}
	previous, err := Digest(exe)
	if err != nil {
		return err
	}
	if digest == previous {
		return ErrAlreadyCurrent
	}
	state := &State{ID: randomID(), Token: randomID(), Phase: "queued", StartedAt: time.Now().UTC(), Source: source, Target: target, SHA256: digest, PreviousSHA256: previous}
	opDir := filepath.Join(dir, state.ID)
	if err := os.Mkdir(opDir, 0o700); err != nil {
		return err
	}
	if err := Copy(candidate, filepath.Join(opDir, "candidate"), 0o700); err != nil {
		return err
	}
	if err := Copy(exe, filepath.Join(opDir, "previous"), 0o700); err != nil {
		return err
	}
	// Resolve exactly the configuration used by startup, including CONFIG_FILE
	// and DATA_DIR overrides, so recovery retains the selected deployment settings.
	configPath, exists, err := config.ResolveConfigFile()
	if err != nil {
		return err
	}
	if exists {
		if err := Copy(configPath, filepath.Join(opDir, "config.yaml"), 0o600); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return writeState(filepath.Join(dir, "pending.json"), state)
}

// QueueRollback selects the saved predecessor and applies current database compatibility checks.
// The saved file remains available after submission. Obsolete executables that
// cannot inspect the current schema are rejected before any process is stopped.
func QueueRollback(ctx context.Context) error {
	state, err := ReadState()
	if err != nil {
		return err
	}
	if state.ID == "" {
		return fmt.Errorf("no managed recovery executable is available")
	}
	dir, err := Directory()
	if err != nil {
		return err
	}
	return Queue(ctx, filepath.Join(dir, state.ID, "previous"))
}

// Digest hashes a local executable for installation and recovery identity checks.
func Digest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// Copy publishes synced file contents using a rename within the destination directory.
// Callers retain ownership of both paths and specify executable or private
// configuration permissions. Failures before rename leave the previous target
// intact; a directory-sync failure after rename reports uncertain durability
// even though the replacement is already visible. The temporary file stays on
// the destination filesystem so rename never crosses a mount, and deferred
// cleanup removes an unpublished temporary file after a failed preparation.
func Copy(source, target string, mode os.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.CreateTemp(filepath.Dir(target), ".copy-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(out.Name()) }()
	defer func() { _ = out.Close() }()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	if err := out.Chmod(mode); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(out.Name(), target); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(target))
}

// writeState syncs one JSON record before replacing its persistent state pathname.
// The parent is the sole writer after handoff. A directory sync makes the
// rename part of the durability boundary before the next process transition.
// UpdatedAt changes on every attempted publication, while readers continue to
// see the preceding complete record until rename. An error after rename may
// leave the new record visible, so callers stop the transition and retain
// recovery files rather than assuming the previous phase is still authoritative.
func writeState(path string, state *State) error {
	state.UpdatedAt = time.Now().UTC()
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(path), ".state-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(out.Name()) }()
	defer func() { _ = out.Close() }()
	if _, err = out.Write(data); err != nil {
		return err
	}
	if err = out.Sync(); err != nil {
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	if err = os.Rename(out.Name(), path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

// syncDirectory commits directory-entry changes after publishing files by rename.
func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}

// randomID supplies an unpredictable operation or read-only capability identifier.
func randomID() string {
	return hex.EncodeToString([]byte(rand.Text()))
}
