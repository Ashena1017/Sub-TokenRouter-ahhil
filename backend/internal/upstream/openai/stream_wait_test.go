package openai

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestPassthroughWaitFirstOutputDeadline streams lifecycle bytes without useful output.
// Read activity must not postpone the first-output deadline, and expiration must unblock the source reader.
func TestPassthroughWaitFirstOutputDeadline(t *testing.T) {
	reader, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	wait := newPassthroughWait(context.Background(), reader, time.Now().Add(-time.Second), time.Millisecond, 0)
	defer func() { _ = wait.Close() }()
	_, err := wait.Read(make([]byte, 1))
	require.ErrorContains(t, err, "first useful output timeout")
}

// TestPassthroughWaitOutputAndIdle distinguishes active generation from a stalled source.
// Useful output cancels the first deadline, while the independent network read deadline still interrupts a later stalled read.
func TestPassthroughWaitOutputAndIdle(t *testing.T) {
	reader, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	wait := newPassthroughWait(context.Background(), reader, time.Now(), time.Hour, 10*time.Millisecond)
	defer func() { _ = wait.Close() }()
	wait.Output()
	_, err := wait.Read(make([]byte, 1))
	require.ErrorContains(t, err, "network read idle timeout")
}

// TestPassthroughWaitCancellation closes a source blocked before its first byte.
// The reader receives cancellation and can exit without retaining a request goroutine or waiting for a network timeout.
func TestPassthroughWaitCancellation(t *testing.T) {
	reader, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	wait := newPassthroughWait(ctx, reader, time.Now(), 0, 0)
	defer func() { _ = wait.Close() }()
	cancel()
	_, err := wait.Read(make([]byte, 1))
	require.ErrorIs(t, err, context.Canceled)
}
