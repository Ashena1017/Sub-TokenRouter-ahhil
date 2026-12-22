package openai

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
)

// first_output_stage.go holds uncommitted upstream output for one attempt.
// Standard and passthrough streams retain their preambles independently until
// delivery is safe. Neither a single attempt nor competing streams consume a
// shared byte quota. Guarded streams use a short event queue for backpressure.
//
// Larger stages can move to a temporary descriptor. On Unix the file is
// unlinked before any data is written. A failed unlink selects memory for
// future writes and retains cleanup evidence for Close. Commit copies buffered
// bytes before closing storage, so cleanup failure after delivery does not
// turn delivered output into an upstream failure.

// The spill threshold selects storage without limiting total staged bytes.
const (
	OpenAIFirstOutputStageMemoryLimit = 64 * 1024
	OpenAIFirstOutputGuardQueueSize   = 1
	OpenAIDefaultStreamQueueSize      = 16
)

// OpenAIFirstOutputStage owns pre-commit bytes for one serialized attempt.
type OpenAIFirstOutputStage struct {
	size     int64        // accepted staged byte count
	memory   bytes.Buffer // in-memory staged response bytes
	tempFile *os.File     // owned unlinked spool descriptor
	// tempPath retains the temporary name until removal succeeds or reports absent;
	// failed unlink cleanup can therefore be retried by Close.
	tempPath   string
	createTemp func() (*os.File, error) // temporary spool creation callback
	removeFile func(string) error       // temporary path removal callback
	// memoryOnly selects buffer storage on Windows or after unlink failure; future
	// writes then avoid creating another spool in this stage.
	memoryOnly bool
	// cleanupErr stores deferred cleanup evidence, including failures after
	// successful delivery; Close drains it into the next returned cleanup error.
	cleanupErr error
	closed     bool // ended staging lifetime flag
}

// NewDefaultOpenAIFirstOutputStage prepares an independent attempt buffer.
// Callers serialize writes and close the stage on delivery or abandonment.
func NewDefaultOpenAIFirstOutputStage() *OpenAIFirstOutputStage {
	return &OpenAIFirstOutputStage{
		createTemp: func() (*os.File, error) { return os.CreateTemp("", "tokenrouter-openai-first-output-*") },
		removeFile: os.Remove,
		memoryOnly: runtime.GOOS == "windows",
	}
}

// OpenAIFirstOutputEventQueueSize selects the queue capacity for guarded or
// ordinary streams. Guarded attempts use one slot to apply producer
// backpressure while output remains undecided; ordinary streams use the
// standard capacity.
func OpenAIFirstOutputEventQueueSize(guardFirstOutput bool) int {
	if guardFirstOutput {
		return OpenAIFirstOutputGuardQueueSize
	}
	return OpenAIDefaultStreamQueueSize
}

// Buffered returns the stored byte count before delivery or cleanup.
func (s *OpenAIFirstOutputStage) Buffered() int64 {
	if s == nil {
		return 0
	}
	return s.size
}

// WriteString appends value to the active stage and returns bytes written.
// Storage failures can report partial progress. Callers serialize writes and cleanup.
func (s *OpenAIFirstOutputStage) WriteString(value string) (int, error) {
	if err := s.prepareWrite(len(value)); err != nil {
		return 0, err
	}
	var n int
	var err error
	if s.tempFile == nil {
		n, err = s.memory.WriteString(value)
	} else {
		n, err = io.WriteString(s.tempFile, value)
	}
	s.size += int64(n)
	if err != nil {
		return n, fmt.Errorf("write first-output stage: %w", err)
	}
	return n, nil
}

// Write appends p and reports the bytes stored, including partial writes.
func (s *OpenAIFirstOutputStage) Write(p []byte) (int, error) {
	if err := s.prepareWrite(len(p)); err != nil {
		return 0, err
	}
	var n int
	var err error
	if s.tempFile == nil {
		n, err = s.memory.Write(p)
	} else {
		n, err = s.tempFile.Write(p)
	}
	s.size += int64(n)
	if err != nil {
		return n, fmt.Errorf("write first-output stage: %w", err)
	}
	return n, nil
}

// prepareWrite selects storage for an append. Closed stages return os.ErrClosed.
// Existing spooled and memory-only stages keep their storage choice.
//
// A spill first creates and unlinks the empty temporary file, then copies the
// memory buffer before publishing the descriptor. Unlink failure closes that
// file, retries removal, records cleanup errors, and selects memory for later
// writes so named request plaintext is not written. A failed initial copy
// closes the descriptor and leaves existing memory available for the caller to
// handle the write failure.
func (s *OpenAIFirstOutputStage) prepareWrite(incoming int) error {
	if s == nil || s.closed {
		return os.ErrClosed
	}
	// Spill only when accepted and incoming bytes exceed memory storage.
	if s.tempFile != nil || s.memoryOnly || s.size+int64(incoming) <= OpenAIFirstOutputStageMemoryLimit {
		return nil
	}
	file, err := s.createTemp()
	if err != nil {
		return fmt.Errorf("create first-output spool: %w", err)
	}
	path := file.Name()
	// Unlink before writing request data. Unix keeps the descriptor readable while
	// a crash or SIGKILL cannot leave a named plaintext spool file.
	if unlinkErr := s.removeFile(path); unlinkErr != nil {
		closeErr := file.Close()
		removeErr := s.removeFile(path)
		// A path removed by another cleanup attempt is already resolved; normalize
		// that absence while retaining the original unlink failure for diagnostic reporting.
		if errors.Is(removeErr, os.ErrNotExist) {
			removeErr = nil
		}
		// The path could remain named after unlink failure. Keep request data in
		// memory for this stage and retain the empty path for deferred cleanup retries.
		s.memoryOnly = true
		if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			s.tempPath = path
		}
		s.cleanupErr = errors.Join(
			s.cleanupErr,
			fmt.Errorf("unlink first-output spool before use: %w", unlinkErr),
			closeErr,
			removeErr,
		)
		return nil
	}
	if _, err := file.Write(s.memory.Bytes()); err != nil {
		// The new descriptor is not published yet. Close it on failed copying
		// while the memory buffer retains the data already accepted by this attempt.
		_ = file.Close()
		return fmt.Errorf("initialize first-output spool: %w", err)
	}
	s.tempFile = file
	s.tempPath = path
	s.memory.Reset()
	return nil
}

// CommitTo copies all staged bytes to dst and closes staging after successful
// delivery. Callers serialize this operation with writes and cleanup; nil or
// closed stages return os.ErrClosed. A write, seek, or copy failure leaves
// cleanup to the caller and can follow partial downstream output.
//
// Spool delivery seeks to the beginning and copies the recorded byte count,
// matching memory delivery from its current buffer. Once copying succeeds,
// cleanup errors are retained in the stage and the method reports success
// because the bytes have already been delivered. Callers can inspect a later
// Close error for cleanup diagnostics without treating those delivered bytes as
// an upstream stream failure.
func (s *OpenAIFirstOutputStage) CommitTo(dst io.Writer) error {
	if s == nil || s.closed {
		return os.ErrClosed
	}
	if s.tempFile == nil {
		if _, err := io.Copy(dst, bytes.NewReader(s.memory.Bytes())); err != nil {
			return err
		}
	} else {
		if _, err := s.tempFile.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("seek first-output spool: %w", err)
		}
		if _, err := io.CopyN(dst, s.tempFile, s.size); err != nil {
			return err
		}
	}
	if err := s.Close(); err != nil {
		// Delivery succeeded. Retain cleanup errors for deferred cleanup or logging
		// instead of reporting already-delivered bytes as a stream failure.
		s.cleanupErr = errors.Join(s.cleanupErr, err)
	}
	return nil
}

// Close ends staging, resets buffered bytes, and attempts descriptor and path
// cleanup. Nil stages return nil, and callers serialize access with writes or
// commit. A closed stage can be closed again when a previous removal failure
// left a path to retry.
//
// Cleanup combines recorded failures with the descriptor close and path removal
// results. Successful removal or an absent path clears the pending path; other
// removal errors retain it for the next call. After all storage and errors are
// cleared, repeated Close returns nil. This supports deferred cleanup after
// commit and retry of a failed unlink without reopening the stage.
func (s *OpenAIFirstOutputStage) Close() error {
	if s == nil {
		return nil
	}
	if s.closed && s.tempFile == nil && s.tempPath == "" && s.cleanupErr == nil {
		return nil
	}
	s.closed = true
	s.size = 0
	s.memory = bytes.Buffer{}
	closeErr := s.cleanupErr
	s.cleanupErr = nil
	// End descriptor ownership before removing any retained path, and clear the
	// published descriptor so a later cleanup retry cannot close the same handle again.
	if s.tempFile != nil {
		closeErr = errors.Join(closeErr, s.tempFile.Close())
		s.tempFile = nil
	}
	if s.tempPath != "" {
		removeErr := s.removeFile(s.tempPath)
		// Unix spools were unlinked before request bytes were accepted; an absent
		// path therefore completes cleanup just like successful removal of a retained name.
		if removeErr == nil || errors.Is(removeErr, os.ErrNotExist) {
			s.tempPath = ""
		} else {
			closeErr = errors.Join(closeErr, removeErr)
		}
	}
	return closeErr
}

// Closed reports whether staging has ended for this attempt.
func (s *OpenAIFirstOutputStage) Closed() bool { return s.closed }
