package upstream

import (
	"bytes"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// delayedLeaseReader simulates a transport read that outlives successful Close return.
type delayedLeaseReader struct {
	entered chan struct{} // signals first transport read admission
	proceed chan struct{} // permits blocked read to return
	once    sync.Once     // guards single admission signal closure
}

// TestBodyLeaseIndependentReplays keeps original and replay readers alive concurrently.
// Retirement must wait for both readers, preserve their immutable content, and disable
// future replay only after response ownership explicitly ends transparent retries.
func TestBodyLeaseIndependentReplays(t *testing.T) {
	request, err := http.NewRequest(http.MethodPost, "https://example.invalid", bytes.NewReader([]byte("immutable body")))
	require.NoError(t, err)
	lease := new(BodyLease)
	lease.Track(request)
	replay, err := request.GetBody()
	require.NoError(t, err)
	require.False(t, lease.Release())
	data, err := io.ReadAll(request.Body)
	require.NoError(t, err)
	require.Equal(t, "immutable body", string(data))
	require.NoError(t, request.Body.Close())
	require.False(t, lease.Release())
	data, err = io.ReadAll(replay)
	require.NoError(t, err)
	require.Equal(t, "immutable body", string(data))
	require.NoError(t, replay.Close())
	require.True(t, lease.Release())
	require.True(t, lease.Release())
	_, err = request.GetBody()
	require.Error(t, err)
}

// Read publishes read admission then waits for the test's explicit completion signal.
func (r *delayedLeaseReader) Read([]byte) (int, error) {
	r.once.Do(func() { close(r.entered) })
	<-r.proceed
	return 0, io.EOF
}

// Close returns before the intentionally delayed read finishes using its reader reference.
func (*delayedLeaseReader) Close() error { return nil }

// TestBodyLeaseLateReadCompletion reproduces asynchronous request-reader closure ordering.
// A completed Close cannot permit early retirement while an admitted Read still owns
// its underlying reader, and repeated closure must not decrement ownership twice.
func TestBodyLeaseLateReadCompletion(t *testing.T) {
	reader := &delayedLeaseReader{entered: make(chan struct{}), proceed: make(chan struct{})}
	request := &http.Request{Body: reader}
	lease := new(BodyLease)
	lease.Track(request)
	done := make(chan struct{})
	go func() { defer close(done); _, _ = request.Body.Read(make([]byte, 1)) }()
	<-reader.entered
	require.NoError(t, request.Body.Close())
	require.False(t, lease.Release())
	close(reader.proceed)
	<-done
	require.True(t, lease.Release())
	require.NoError(t, request.Body.Close())
	require.Equal(t, 0, lease.readers)
}
