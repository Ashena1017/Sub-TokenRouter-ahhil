package openai

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"
)

// stream_wait.go bounds the two distinct waits in passthrough Responses streams.
// A first-output deadline runs until useful content is observed; lifecycle
// events do not extend it. The idle deadline runs only during a source Read,
// so downstream conversion and client backpressure do not count as an idle
// upstream connection. Request cancellation interrupts either wait.
//
// Timer callbacks and source reads coordinate under a mutex before selecting
// an error. Closing the source happens outside that lock because a transport
// closer can wait for a blocked read to unwind. Stop and output observation
// invalidate their timers under the same lock, preventing a stale callback
// from interrupting a completed wait or a later read interval.

// passthroughWait bounds reads from one exclusively owned upstream response.
type passthroughWait struct {
	// mu protects first, reading, done, readDeadline and err across timer callbacks
	// and reader operations. Timers inspect this state before closing source;
	// source and idle remain fixed, and reads themselves are serialized by callers.
	source       io.ReadCloser // exclusively wrapped upstream body
	mu           sync.Mutex    // timer state and selected error
	first        bool          // useful output still awaited
	reading      bool          // source Read currently active
	done         bool          // wrapper has completed cleanup
	idle         time.Duration // network read idle budget
	readDeadline time.Time     // current source read deadline
	firstTimer   *time.Timer   // first useful output timer
	idleTimer    *time.Timer   // current network read timer
	stopContext  func() bool   // cancellation callback deregistration
	err          error         // selected timeout or cancellation
}

// newPassthroughWait wraps source and starts an optional first-output deadline.
// The caller closes the wrapper on every return and calls Output when useful
// content arrives. Cancellation closes source to release an outstanding Read.
// The first deadline is measured from the supplied attempt start, so time
// already spent obtaining headers consumes that same budget. Callback state
// is initialized before timers are published, and timeout selection uses the
// wrapper mutex before closing the independently progressing transport.
func newPassthroughWait(ctx context.Context, source io.ReadCloser, start time.Time, first, idle time.Duration) *passthroughWait {
	w := &passthroughWait{source: source, first: first > 0, idle: idle}
	if first > 0 {
		w.firstTimer = time.AfterFunc(max(0, time.Until(start.Add(first))), func() { w.expire(true) })
	}
	w.stopContext = context.AfterFunc(ctx, func() {
		w.mu.Lock()
		if w.done || w.err != nil {
			w.mu.Unlock()
			return
		}
		w.err = ctx.Err()
		w.mu.Unlock()
		_ = w.source.Close()
	})
	return w
}

// expire selects an elapsed timeout only while its corresponding wait is active.
// Output observation and Read completion can win the same mutex first, making
// stale callbacks harmless. The selected error survives the source's close
// error so callers can distinguish first-output and network idle failures.
// Source closure occurs after unlocking to let transport cleanup finish any
// concurrent read without waiting for a lock held by its own closer.
func (w *passthroughWait) expire(first bool) {
	w.mu.Lock()
	if w.done || w.err != nil || (first && !w.first) || (!first && (!w.reading || time.Now().Before(w.readDeadline))) {
		w.mu.Unlock()
		return
	}
	phase := "network read idle"
	if first {
		phase = "first useful output"
	}
	w.err = fmt.Errorf("upstream %s timeout", phase)
	w.mu.Unlock()
	_ = w.source.Close()
}

// Read applies the network idle budget only while the source call is blocked.
// Source bytes and errors retain normal io.Reader behavior. A selected wait
// error replaces a transport close error so retry policy sees its actual cause.
// Each read installs its own deadline under the timer mutex. A callback from
// an earlier read checks that current deadline before acting, so timer reuse
// cannot expire a subsequent read based on stale timing information.
func (w *passthroughWait) Read(p []byte) (int, error) {
	w.mu.Lock()
	if w.err != nil {
		err := w.err
		w.mu.Unlock()
		return 0, err
	}
	w.reading = true
	if w.idle > 0 {
		w.readDeadline = time.Now().Add(w.idle)
		if w.idleTimer == nil {
			w.idleTimer = time.AfterFunc(w.idle, func() { w.expire(false) })
		} else {
			w.idleTimer.Reset(w.idle)
		}
	}
	w.mu.Unlock()
	n, err := w.source.Read(p)
	w.mu.Lock()
	w.reading = false
	if w.idleTimer != nil {
		w.idleTimer.Stop()
	}
	if w.err != nil {
		err = w.err
	}
	w.mu.Unlock()
	return n, err
}

// Output ends the first-output wait after useful response content is observed.
// It can be called repeatedly; later events leave the independently managed
// network idle timer active for subsequent source reads.
// Observation and expiration contend for the same mutex. If expiration has
// already selected an error, observing content cannot revoke source closure;
// otherwise clearing first makes a timer callback harmless even when Stop
// reports that the callback has already started running.
func (w *passthroughWait) Output() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.first = false
	if w.firstTimer != nil {
		w.firstTimer.Stop()
	}
}

// Close stops timers, unregisters cancellation, and releases the wrapped source.
// Call it after scanning finishes. Repeated calls return nil; transport closure
// happens outside the mutex so a source can join its own reader safely.
// Publishing done first prevents later timer callbacks from selecting another
// error during cleanup. A callback that already selected an error can still
// close the HTTP response concurrently, so the wrapped source must permit
// closure while a read or another close is completing.
func (w *passthroughWait) Close() error {
	w.mu.Lock()
	if w.done {
		w.mu.Unlock()
		return nil
	}
	w.done = true
	if w.firstTimer != nil {
		w.firstTimer.Stop()
	}
	if w.idleTimer != nil {
		w.idleTimer.Stop()
	}
	w.mu.Unlock()
	w.stopContext()
	return w.source.Close()
}
