package scheduler

import "time"

// slow_protection_stream.go separates physical read waits, useful-content stalls,
// and synchronous downstream delivery. A content interval starts after the first
// useful output and advances while a response read is pending. Heartbeats reset
// individual read intervals while leaving the content interval open. Time between
// reads belongs to application processing or delivery and contributes no upstream
// wait, including time spent waiting for a bounded scanner queue to drain.
//
// A scanner can read concurrently with downstream delivery. Overlapping delivery
// pauses both upstream clocks to avoid assigning client backpressure to a provider.
// The attempt mutex serializes callbacks and live snapshots; no timer or goroutine
// is created for these diagnostics. Existing alert evaluation supplies calibrated
// thresholds and duration, while these measurements never directly trigger failover.

// slowStreamWatch accumulates nonoverlapping waits under its owning attempt mutex.
type slowStreamWatch struct {
	last        time.Time     // latest accounted observation timestamp
	reading     bool          // physical body read currently active
	delivering  bool          // synchronous downstream operation currently active
	network     time.Duration // current read excluding overlapping delivery
	content     time.Duration // read waits since useful content
	delivery    time.Duration // current synchronous delivery elapsed time
	maxNetwork  int64         // maximum network read milliseconds
	maxContent  int64         // maximum content wait milliseconds
	maxDelivery int64         // maximum downstream delivery milliseconds
}

// advance accounts elapsed time using the state that preceded the current event.
// The owner holds its attempt mutex and invokes this before changing reading or
// delivery state. Rounded parser timestamps can precede physical read timestamps;
// those events change state without subtracting already accounted durations. Concurrent
// delivery suppresses upstream accumulation, while content accumulation additionally
// requires a first useful output. Maxima include unfinished operations so ongoing
// stalls become visible before a response eventually completes or times out.
func (watch *slowStreamWatch) advance(at time.Time, generating bool) {
	if watch.last.IsZero() {
		watch.last = at
		return
	}
	if !at.After(watch.last) {
		return
	}
	elapsed := at.Sub(watch.last)
	watch.last = at
	if watch.delivering {
		watch.delivery += elapsed
		watch.maxDelivery = max(watch.maxDelivery, watch.delivery.Milliseconds())
	} else if watch.reading {
		watch.network += elapsed
		watch.maxNetwork = max(watch.maxNetwork, watch.network.Milliseconds())
		if generating {
			watch.content += elapsed
			watch.maxContent = max(watch.maxContent, watch.content.Milliseconds())
		}
	}
}

// StallMetric returns the largest active comparable wait for a global Ops alert.
// Empty or disabled observation returns unavailable, allowing the alert evaluator to
// reset continuity. Completed maxima remain in the health page's bounded sample window.
func (s *SlowProtection) StallMetric(metric string) (float64, bool) {
	if s == nil {
		return 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var value int64
	observed := false
	for a := range s.active {
		if a.generation != s.generation || !s.appliesLocked(a.advanced) {
			continue
		}
		a.mu.Lock()
		a.stream.advance(now, !a.first.IsZero())
		observed = true
		switch metric {
		case "upstream_first_output_wait_ms":
			if a.first.IsZero() && !a.written.IsZero() {
				value = max(value, now.Sub(a.written).Milliseconds())
			}
		case "upstream_network_idle_ms":
			if a.stream.reading && !a.stream.delivering {
				value = max(value, a.stream.network.Milliseconds())
			}
		case "upstream_content_stall_ms":
			if a.stream.reading && !a.stream.delivering && !a.first.IsZero() {
				value = max(value, a.stream.content.Milliseconds())
			}
		case "upstream_downstream_write_ms":
			if a.stream.delivering {
				value = max(value, a.stream.delivery.Milliseconds())
			}
		default:
			observed = false
		}
		a.mu.Unlock()
	}
	return float64(value), observed
}
