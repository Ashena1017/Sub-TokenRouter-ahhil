package scheduler

import (
	"math"
	"slices"
	"time"
)

// slow_protection_health.go combines completed comparable samples with current
// first-output waits and maintains temporary protection recovery. Missing first
// output is not a zero-latency sample. A channel can therefore accumulate overdue
// requests before enough failures have completed, without diluting observed latency
// percentiles with synthetic successful responses or unrelated reasoning workloads.
//
// Restrictions require continuous evidence and explicitly calibrated thresholds.
// Supplier correlation examines already sustained member failures in the same model,
// reasoning, and size cohort; membership never admits a new routing candidate.
// Recovery requires ordinary successful traffic, minimum samples, cooldown, and a
// healthy interval for each traffic step. An empty window cannot reopen a channel,
// and administrative removal discards state instead of scheduling a recovery probe.

// healthLocked aggregates one cohort and advances sustained restriction or recovery.
// The caller holds the service mutex. Active callbacks use only their local mutex,
// so reading timestamps cannot deadlock against a callback waiting for global state.
//
// Completed observations expire by time and count. Current overdue requests can
// establish serious backlog independently of completed latency samples. Supplier
// correlation uses other members' sustained restrictions, and recovery cannot proceed
// until fresh ordinary successes satisfy both sample and duration requirements.
func (s *SlowProtection) healthLocked(key SlowCohort) SlowHealth {
	now := s.now()
	c := s.config
	h := SlowHealth{Cohort: key, OriginalWeight: 1, Factor: 1, Supplier: s.supplierLocked(key.ProviderID)}
	r := s.recordLocked(key)
	latencies := make([]float64, 0, len(r.samples))
	failures, slow, timeouts := 0, 0, 0
	cutoff := now.Add(-time.Duration(c.WindowSeconds) * time.Second)
	for _, sample := range r.samples {
		if sample.at.IsZero() || sample.at.Before(cutoff) {
			continue
		}
		h.Samples++
		if sample.failed {
			failures++
		}
		if sample.timedout {
			timeouts++
		}
		if sample.latency >= 0 {
			latencies = append(latencies, sample.latency)
			if c.SlowMS > 0 && sample.latency >= float64(c.SlowMS) {
				slow++
			}
		}
		h.MaxContentGapMS = max(h.MaxContentGapMS, sample.gap)
		h.MaxNetworkIdleMS = max(h.MaxNetworkIdleMS, sample.network)
		h.MaxDownstreamWriteMS = max(h.MaxDownstreamWriteMS, sample.delivery)
	}
	if h.Samples > 0 {
		h.ErrorRatio = float64(failures) / float64(h.Samples)
		h.TimeoutRatio = float64(timeouts) / float64(h.Samples)
	}
	if len(latencies) > 0 {
		slices.Sort(latencies)
		value := latencies[int(math.Ceil(float64(len(latencies))*.95))-1]
		h.P95MS = &value
		h.SlowRatio = float64(slow) / float64(len(latencies))
	}
	for a := range s.activeByCohort[key] {
		if a.generation != s.generation {
			continue
		}
		a.mu.Lock()
		a.stream.advance(now, !a.first.IsZero())
		if a.first.IsZero() {
			h.Waiting++
			if !a.written.IsZero() {
				wait := max(int64(0), now.Sub(a.written).Milliseconds())
				h.MaxWaitMS = max(h.MaxWaitMS, wait)
				if c.SlowMS > 0 && wait >= int64(c.SlowMS) {
					h.Overdue++
				}
			}
		} else {
			h.Generating++
		}
		h.MaxContentGapMS = max(h.MaxContentGapMS, a.stream.maxContent)
		h.MaxNetworkIdleMS = max(h.MaxNetworkIdleMS, a.stream.maxNetwork)
		h.MaxDownstreamWriteMS = max(h.MaxDownstreamWriteMS, a.stream.maxDelivery)
		a.mu.Unlock()
	}
	reason := ""
	if h.Samples >= c.MinSamples && c.ErrorRatio > 0 && h.ErrorRatio >= c.ErrorRatio {
		reason = "upstream_failures"
	}
	if reason == "" && len(latencies) >= c.MinSamples && c.SlowRatio > 0 && h.SlowRatio >= c.SlowRatio {
		reason = "slow_first_output"
	}
	if c.MaxWaiting > 0 && h.Overdue >= c.MaxWaiting {
		reason = "waiting_backlog"
	}
	// Correlation requires two independently sustained members, with enough completed
	// observations or severe live backlog already establishing each member's restriction.
	if reason == "" && h.Supplier != "" {
		members := map[int64]bool{}
		for other, state := range s.records {
			if other.ProviderID != key.ProviderID && other.Model == key.Model && other.Reasoning == key.Reasoning && other.SizeBand == key.SizeBand && s.supplierLocked(other.ProviderID) == h.Supplier && !state.restrictedAt.IsZero() && !state.abnormalSince.IsZero() && state.reason != "supplier_failure" && !state.seen.Before(cutoff) {
				members[other.ProviderID] = true
			}
		}
		if len(members) >= 2 {
			reason = "supplier_failure"
		}
	}
	if reason != "" {
		r.healthySince = time.Time{}
		r.recoverySamples = 0
		if r.abnormalSince.IsZero() {
			r.abnormalSince = now
		}
		if c.SustainSeconds > 0 && now.Sub(r.abnormalSince) >= time.Duration(c.SustainSeconds)*time.Second && (r.restrictedAt.IsZero() || r.factor > .25) {
			r.restrictedAt = now
			r.factor = .25
			r.reason = reason
			s.eventLocked(key, "restrict", reason, r.factor)
		}
	} else {
		r.abnormalSince = time.Time{}
		if !r.restrictedAt.IsZero() && r.recoverySamples >= c.MinSamples && h.Samples >= c.MinSamples {
			if r.healthySince.IsZero() {
				r.healthySince = now
			}
			if c.RecoverySeconds > 0 && now.Sub(r.healthySince) >= time.Duration(c.RecoverySeconds)*time.Second && now.Sub(r.restrictedAt) >= time.Duration(c.CooldownSeconds)*time.Second {
				r.factor = min(1, r.factor+.25)
				r.recoverySamples = 0
				r.healthySince = time.Time{}
				s.eventLocked(key, "recovery", "sustained healthy ordinary traffic", r.factor)
				if r.factor == 1 {
					r.restrictedAt = time.Time{}
					r.reason = ""
				}
			}
		}
	}
	h.Restricted = !r.restrictedAt.IsZero()
	h.Factor = r.factor
	h.Reason = r.reason
	if !h.Restricted {
		h.Reason = reason
	}
	return h
}
