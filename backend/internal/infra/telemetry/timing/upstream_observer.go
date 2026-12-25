package timing

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

// upstream_observer.go carries optional scalar transport observations through an
// attempt context. The gateway owns the observer and its lifetime, while transport
// and protocol readers report dispatch, completed upload, and useful content without
// importing scheduling policy or retaining request payloads in telemetry snapshots.
// Each selected attempt has a separate callback slot; retirement removes its live
// dispatch closure while preserving descendant context values used by completion.
//
// The final HTTP writer captures its delivery observer before entering a blocking
// operation. Both endpoints therefore reach the same attempt even if another exchange
// becomes current before the write returns. Callbacks run outside the collector lock,
// allowing health observation and timing snapshots to progress independently. Copies
// made for asynchronous usage persistence omit these live callbacks entirely.

// UpstreamObserver binds per-attempt admission and serialized scalar arrival observations.
type UpstreamObserver struct {
	// BeforeDispatch runs before each physical HTTP attempt, including repairs. A
	// returned error prevents network execution without suppressing previously captured usage.
	BeforeDispatch func(context.Context) error // optional physical dispatch gate
	Observe        func(string, time.Time)     // thread safe scalar event callback
}

// upstreamObserverKey isolates live callbacks from detached completion snapshot storage.
type upstreamObserverKey struct{}

// DispatchRefusal identifies admission rejection before a physical exchange starts.
// Protocol adapters return this error before transport-failure scoring because no
// upstream request executed; Unwrap preserves cancellation and scheduler sentinel checks.
type DispatchRefusal struct {
	Cause error // original local dispatch rejection
}

// upstreamObserverSlot allows a finished attempt to release its dispatch closure.
// Context descendants can retain protocol evidence after forwarding returns, so
// clearing callbacks must preserve those descendants and their independent values.
type upstreamObserverSlot struct {
	mu    sync.RWMutex     // protects callback publication and retirement
	value UpstreamObserver // callbacks for this attempt only
}

// observedUpstreamBody reports time spent reading bytes before protocol processing occurs.
// The response owner retains Close responsibility; the wrapper forwards cancellation
// through the underlying body and stores neither payloads nor complete request objects.
type observedUpstreamBody struct {
	io.ReadCloser                         // borrowed physical response reader
	observe       func(string, time.Time) // synchronized scalar observation callback
}

// Error exposes the original local rejection message for gateway classification.
func (e *DispatchRefusal) Error() string { return e.Cause.Error() }

// Unwrap preserves the rejected gate's original error identity for callers.
func (e *DispatchRefusal) Unwrap() error { return e.Cause }

// IsDispatchRefusal reports whether an error represents refusal before upstream execution.
func IsDispatchRefusal(err error) bool {
	var refusal *DispatchRefusal
	return errors.As(err, &refusal)
}

// ObserveUpstreamBody wraps a physical response reader when health observation is enabled.
// Read intervals exclude time between caller reads, including parser work and queued
// downstream delivery. The response owner closes the returned reader as usual.
func ObserveUpstreamBody(ctx context.Context, body io.ReadCloser) io.ReadCloser {
	observer := UpstreamObserverFromContext(ctx)
	if body == nil || observer.Observe == nil {
		return body
	}
	return &observedUpstreamBody{ReadCloser: body, observe: observer.Observe}
}

// Read brackets a physical read even when EOF arrives alongside the final bytes.
// The paired observations measure reader wait time. They do not classify heartbeat
// bytes as useful output; protocol parsing supplies that independent observation.
func (body *observedUpstreamBody) Read(data []byte) (int, error) {
	body.observe("read_start", time.Now())
	n, err := body.ReadCloser.Read(data)
	body.observe("read_end", time.Now())
	return n, err
}

// WithUpstreamObserver attaches gateway-owned callbacks to a selected attempt context.
// The caller retains ownership until dispatch and response reading have both finished.
// Completion snapshots deliberately omit these callbacks and retain scalar evidence only.
func WithUpstreamObserver(ctx context.Context, observer UpstreamObserver) context.Context {
	return context.WithValue(ctx, upstreamObserverKey{}, &upstreamObserverSlot{value: observer})
}

// ClearUpstreamObserver releases callbacks after the owning synchronous exchange finishes.
// Descendant contexts keep their protocol and billing observations. Existing callback
// copies can finish concurrently; retirement prevents future lookups from capturing
// the request session through its dispatch gate. Each provider attempt installs its
// own slot, so retiring an earlier attempt cannot clear a later attempt's observer.
func ClearUpstreamObserver(ctx context.Context) {
	if ctx == nil {
		return
	}
	if slot, ok := ctx.Value(upstreamObserverKey{}).(*upstreamObserverSlot); ok {
		slot.mu.Lock()
		slot.value = UpstreamObserver{}
		slot.mu.Unlock()
	}
}

// UpstreamObserverFromContext returns optional live callbacks without allocating observer state.
func UpstreamObserverFromContext(ctx context.Context) UpstreamObserver {
	if ctx == nil {
		return UpstreamObserver{}
	}
	slot, _ := ctx.Value(upstreamObserverKey{}).(*upstreamObserverSlot)
	if slot == nil {
		return UpstreamObserver{}
	}
	slot.mu.RLock()
	defer slot.mu.RUnlock()
	return slot.value
}

// BindUpstreamObserver attaches an optional observer only to the current exchange.
// The ordinal prevents delayed binding from changing another attempt's callback.
// Snapshot cloning omits this runtime-only owner before asynchronous usage recording.
func (stages *Stages) BindUpstreamObserver(attempt int64, observer UpstreamObserver) {
	stages.mu.Lock()
	defer stages.mu.Unlock()
	if stages.attempt == attempt && stages.performance != nil {
		stages.performance.origin = stages.start
		stages.performance.onOutput = observer.Observe
	}
}

// DeliveryObserver captures the current attempt's scalar observer for one HTTP operation.
// Callers pair delivery_start and delivery_end on this same returned callback, even
// if a retry replaces the collector's current exchange while the operation blocks.
// A nil result means that no attempt has enabled observation.
//
// The callback is copied under the collector lock and invoked after that lock is
// released. It can therefore inspect request timing or acquire the health monitor's
// lock without holding the collector across network writes or downstream flushes.
func (stages *Stages) DeliveryObserver() func(string, time.Time) {
	if stages == nil {
		return nil
	}
	stages.mu.Lock()
	defer stages.mu.Unlock()
	if stages.performance == nil {
		return nil
	}
	return stages.performance.onOutput
}
