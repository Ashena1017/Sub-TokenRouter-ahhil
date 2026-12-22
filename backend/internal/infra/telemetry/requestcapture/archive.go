package requestcapture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"filippo.io/age"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
)

// archive.go stores encrypted request metadata and byte streams outside the
// ordinary logs. The first enabled request provisions a private age identity.
// Processes sharing a directory publish the key with a no-replace link before
// using its public recipient. Metadata replacements become visible atomically.
//
// An archive session follows the gateway entry across attempts and WebSocket
// turns. The feature switch can change during a connection. Each lookup checks
// the switch and the operation's capture policy so a generated image download
// can share the request deadline and identifiers without adding its delivery
// URL to the generation archive.

var localID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Archive owns the private on-disk archive. Construction performs no I/O.
type Archive struct {
	dir       string
	mu        sync.Mutex
	recipient *age.HybridRecipient
}

type contextKey struct{}

// Session ties ingress, transport retries and WebSocket messages to one gateway entry.
type Session struct {
	id        string
	dir       string
	recipient *age.HybridRecipient
	sequence  atomic.Uint64
	enabled   func() bool
}

// payload keeps binary data in its original encoding and streams it directly
// to an age writer. EOF, source length, and archive failures determine whether
// a consumer can replay the entire entity. The owning exchange serializes access.
type payload struct {
	File       string `json:"file,omitempty"`
	Bytes      int64  `json:"bytes"`
	Complete   bool   `json:"complete"`
	Failed     bool   `json:"archive_failed,omitempty"`
	file       *os.File
	writer     io.WriteCloser
	finished   bool
	readFailed bool
}

// NewArchive selects the archive directory. Only successful admission starts storage.
func NewArchive(dir string) *Archive { return &Archive{dir: dir} }

// FromContext returns the ingress session carried by this operation, including
// child turns. It returns nil for auxiliary downloads, disabled sessions and
// contexts that never entered the archive middleware.
func FromContext(ctx context.Context) *Session {
	if ctx == nil || telemetry.RequestCaptureSuppressed(ctx) {
		return nil
	}
	session, _ := ctx.Value(contextKey{}).(*Session)
	if session != nil && session.enabled != nil && !session.enabled() {
		return nil
	}
	return session
}

func (a *Archive) start(id string) (*Session, error) {
	if !localID.MatchString(id) {
		return nil, errors.New("invalid gateway request ID")
	}
	recipient, err := a.publicKey()
	if err != nil {
		return nil, err
	}
	day := filepath.Join(a.dir, time.Now().UTC().Format(time.DateOnly), id[:2])
	if err := os.MkdirAll(day, 0o700); err != nil {
		return nil, err
	}
	dir := filepath.Join(day, id)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	return &Session{id: id, dir: dir, recipient: recipient}, nil
}

func (a *Archive) publicKey() (*age.HybridRecipient, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.recipient != nil {
		return a.recipient, nil
	}
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(a.dir, "identity.txt")
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := a.createIdentity(path); err != nil {
			return nil, err
		}
		key, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}
	identity, err := age.ParseHybridIdentity(strings.TrimSpace(string(key)))
	if err != nil {
		return nil, errors.New("invalid request capture identity")
	}
	a.recipient = identity.Recipient()
	return a.recipient, nil
}

func (a *Archive) createIdentity(path string) error {
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(a.dir, ".identity-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = io.WriteString(file, identity.String()+"\n")
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err = os.Link(file.Name(), path); errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}

// Prune removes UTC date partitions whose newest possible entry predates cutoff.
// The archive identity stays available across retention runs and switch changes.
func (a *Archive) Prune(ctx context.Context, cutoff time.Time) error {
	entries, err := os.ReadDir(a.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		day, err := time.Parse(time.DateOnly, entry.Name())
		if err != nil || !entry.IsDir() || day.AddDate(0, 0, 1).After(cutoff) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(a.dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (s *Session) nextName(kind string) string {
	return fmt.Sprintf("%06d-%s", s.sequence.Add(1), kind)
}

func (s *Session) save(name string, value any) {
	file, err := os.CreateTemp(s.dir, ".metadata-*")
	if err != nil {
		s.warn(err)
		return
	}
	defer func() { _ = os.Remove(file.Name()) }()
	writer, err := age.Encrypt(file, s.recipient)
	if err == nil {
		err = json.NewEncoder(writer).Encode(value)
		err = errors.Join(err, writer.Close())
	}
	if err = errors.Join(err, file.Close()); err == nil {
		err = os.Rename(file.Name(), filepath.Join(s.dir, name+".json.age"))
	}
	if err != nil {
		s.warn(err)
	}
}

func (s *Session) warn(err error) {
	slog.Warn("gateway request archive write failed", "request_id", s.id, "error", err)
}

func (p *payload) append(s *Session, name string, data []byte) {
	if len(data) == 0 || p.finished || p.Failed {
		return
	}
	var err error
	if p.writer == nil {
		p.file, err = os.OpenFile(filepath.Join(s.dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			p.File = name
			p.writer, err = age.Encrypt(p.file, s.recipient)
		}
	}
	if err == nil {
		var count int
		count, err = p.writer.Write(data)
		p.Bytes += int64(count)
	}
	if err != nil {
		p.Failed = true
		s.warn(err)
	}
}

func (p *payload) finish(s *Session, complete bool) {
	if p.finished {
		return
	}
	p.finished = true
	var err error
	if p.writer != nil {
		err = p.writer.Close()
		p.writer = nil
	}
	if p.file != nil {
		err = errors.Join(err, p.file.Close())
		p.file = nil
	}
	if err != nil {
		p.Failed = true
		s.warn(err)
	}
	p.Complete = complete && !p.Failed && !p.readFailed
}
