package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

// slow_protection.go observes comparable upstream attempts and limits abnormal
// waiting concurrency without canceling established generations. Provider, routing
// model, reasoning level, and request-size band identify each bounded health window.
// Running requests contribute first-output wait evidence before a timeout completes,
// while completed requests contribute latency, failures, and recovery evidence.
// Administrative scheduling eligibility remains owned by selection and dispatch.
//
// All shared windows and reservations use one short-held mutex. Transport callbacks
// update attempt-local state under a separate mutex and never acquire the service
// mutex, keeping lock order consistent when readers aggregate active attempts.
// Observation mode records suggested restrictions but never rejects dispatch.
// Automatic mode caps waiting work and recovers in measured steps using ordinary
// traffic; this service never starts probes or writes provider scheduling settings.

// These bounds cap observation cardinality and retain recent diagnostics without an
// unbounded event queue, payload storage, or a background task per request.
const (
	slowMaxCohorts = 512
	slowMaxActive  = 4096
	slowMaxEvents  = 256
)

// ErrSlowProtectionBusy identifies a locally refused dispatch before upstream execution.
var ErrSlowProtectionBusy = errors.New("upstream protection retry or waiting budget exhausted")

// SlowCohort isolates latency evidence by provider and comparable request attributes.
type SlowCohort struct {
	ProviderID int64  `json:"provider_id"` // eligible physical provider identifier
	Model      string `json:"model"`       // ingress routing model identity
	Reasoning  string `json:"reasoning"`   // selected reasoning level label
	SizeBand   int    `json:"size_band"`   // request size band index
}

// SlowEvent records bounded state changes without retaining request or credential data.
type SlowEvent struct {
	At     time.Time  `json:"at"`     // observation transition time UTC
	Cohort SlowCohort `json:"cohort"` // affected comparable traffic scope
	Mode   string     `json:"mode"`   // global mode at transition
	Action string     `json:"action"` // suggested or applied transition
	Reason string     `json:"reason"` // numeric policy reason label
	Factor float64    `json:"factor"` // temporary relative selection weight
}

// SlowHealth describes recent completed evidence and currently waiting requests.
type SlowHealth struct {
	Cohort               SlowCohort `json:"cohort"`                  // comparable provider request attributes
	Samples              int        `json:"samples"`                 // completed observations within window
	P95MS                *float64   `json:"p95_ms"`                  // observed first output percentile
	ErrorRatio           float64    `json:"error_ratio"`             // upstream failure observation fraction
	TimeoutRatio         float64    `json:"timeout_ratio"`           // upstream timeout observation fraction
	SlowRatio            float64    `json:"slow_ratio"`              // completed slow observation fraction
	Waiting              int        `json:"waiting"`                 // active first output waiting count
	Generating           int        `json:"generating"`              // active useful output observed count
	Overdue              int        `json:"overdue"`                 // waiting beyond calibrated threshold
	MaxWaitMS            int64      `json:"max_wait_ms"`             // longest current first output wait
	MaxContentGapMS      int64      `json:"max_content_gap_ms"`      // completed upstream event arrival gap
	MaxNetworkIdleMS     int64      `json:"max_network_idle_ms"`     // longest observed physical read wait
	MaxDownstreamWriteMS int64      `json:"max_downstream_write_ms"` // longest synchronous downstream delivery
	OriginalWeight       float64    `json:"original_weight"`         // normalized unmodified selection multiplier
	Factor               float64    `json:"factor"`                  // temporary protection selection multiplier
	Reason               string     `json:"reason"`                  // active health condition explanation
	Supplier             string     `json:"supplier"`                // explicit supplier fault domain
	Restricted           bool       `json:"restricted"`              // sustained abnormal condition observed
}

// slowSample stores one completed attempt using scalar observations only.
type slowSample struct {
	at       time.Time // completion observation wall time
	latency  float64   // first output wait milliseconds
	failed   bool      // upstream attributable failure observed
	timedout bool      // reader reported upstream deadline
	gap      int64     // upstream content gap milliseconds
	network  int64     // maximum physical read milliseconds
	delivery int64     // maximum downstream delivery milliseconds
}

// slowRecord retains a fixed sample ring and staged recovery state.
type slowRecord struct {
	samples         [128]slowSample // bounded completed observation ring
	next            int             // next overwritten ring index
	seen            time.Time       // last cohort use time
	abnormalSince   time.Time       // continuous unhealthy observation origin
	restrictedAt    time.Time       // temporary restriction activation time
	healthySince    time.Time       // continuous healthy recovery observation origin
	recoverySamples int             // successful observations since recovery step
	factor          float64         // staged relative traffic multiplier
	reason          string          // last published policy reason
}

// SlowProtection owns bounded health state shared by the two scheduling strategies.
type SlowProtection struct {
	// mu protects config, records, active, events, generation, and retry counters.
	// updateMu orders administrative persistence without blocking request-side reads during database access.
	mu             sync.Mutex                               // guards shared observation state
	updateMu       sync.Mutex                               // orders administrative setting commits
	config         SlowProtectionConfig                     // published calibrated global policy
	store          SlowSettingsStore                        // optional configuration persistence source
	now            func() time.Time                         // concurrent safe observation clock
	records        map[SlowCohort]*slowRecord               // bounded comparable observation windows
	active         map[*SlowAttempt]struct{}                // live transport observation handles
	activeByCohort map[SlowCohort]map[*SlowAttempt]struct{} // indexed live comparable attempt handles
	suppliers      map[int64]string                         // published supplier membership lookup
	events         []SlowEvent                              // bounded recent transition records
	generation     uint64                                   // configuration publication generation identifier
	retryMinute    int64                                    // process extra retry window
	retries        int                                      // accepted extra dispatches this minute
}

// SlowAttempt retains live scalar timing until the owning exchange calls Finish.
type SlowAttempt struct {
	owner      *SlowProtection // shared observation service instance
	cohort     SlowCohort      // detached comparable request identity
	advanced   bool            // captured scheduling strategy flag
	generation uint64          // captured policy publication generation
	mu         sync.Mutex      // guards transport callback observations
	started    time.Time       // physical dispatch start time
	written    time.Time       // upstream request write completion
	first      time.Time       // first useful upstream event
	stream     slowStreamWatch // read and delivery interval accounting
	done       bool            // completion already recorded flag
	timedout   bool            // current physical attempt timed out
}

// SlowRetryBudget follows one logical request across provider switches and repairs.
// Its owner serializes dispatch calls; the service mutex protects mutations while
// charging both this request and the process-wide additional dispatch allowance.
type SlowRetryBudget struct {
	started   time.Time      // logical dispatch budget origin
	attempts  int            // physical HTTP dispatches observed
	suppliers map[string]int // explicit supplier dispatch counts
}

// NewSlowProtection initializes observation mode without loading storage or starting tasks.
// Assembly may Load before publication. Tests can supply an isolated clock and
// omitted persistence; runtime observations never read settings or write the database.
func NewSlowProtection(store SlowSettingsStore, now func() time.Time) *SlowProtection {
	if now == nil {
		now = time.Now
	}
	return &SlowProtection{store: store, now: now, config: DefaultSlowProtectionConfig(), records: map[SlowCohort]*slowRecord{}, active: map[*SlowAttempt]struct{}{}, activeByCohort: map[SlowCohort]map[*SlowAttempt]struct{}{}, suppliers: map[int64]string{}}
}

// NewSlowCohort detaches bounded identity labels and classifies immutable body length.
// Oversized labels suppress observation instead of merging unrelated model identities.
// Size boundaries correspond to the incident-analysis buckets used for comparisons.
func NewSlowCohort(id int64, model, reasoning string, bytes int) SlowCohort {
	if len(model) > 256 || len(reasoning) > 64 {
		return SlowCohort{}
	}
	band := 0
	for _, boundary := range []int{1 << 20, 5 << 20, 10 << 20, 20 << 20} {
		if bytes >= boundary {
			band++
		}
	}
	return SlowCohort{ProviderID: id, Model: strings.Clone(model), Reasoning: strings.Clone(reasoning), SizeBand: band}
}

// Begin reserves a bounded observation handle before an eligible provider dispatch.
// It checks abnormal waiting capacity atomically with registration. Existing generating
// attempts remain untouched, and observation mode keeps original dispatch behavior.
func (s *SlowProtection) Begin(cohort SlowCohort, advanced bool) (*SlowAttempt, error) {
	if s == nil || cohort.ProviderID <= 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.appliesLocked(advanced) {
		return nil, nil
	}
	health := s.healthLocked(cohort)
	if s.config.Mode == "automatic" && health.Restricted && (advanced || health.Reason == "upstream_failures" || health.Reason == "waiting_backlog" || health.Reason == "supplier_failure") && health.Waiting >= s.waitLimitLocked(health.Factor) {
		return nil, ErrSlowProtectionBusy
	}
	if len(s.active) >= slowMaxActive {
		// Exhausted observation capacity cannot grow memory indefinitely. Only automatic
		// mode rejects new work; observation drops tracking and preserves original routing.
		if s.config.Mode == "automatic" {
			return nil, ErrSlowProtectionBusy
		}
		return nil, nil
	}
	a := &SlowAttempt{owner: s, cohort: cohort, advanced: advanced, generation: s.generation, started: s.now()}
	s.active[a] = struct{}{}
	if s.activeByCohort[cohort] == nil {
		s.activeByCohort[cohort] = map[*SlowAttempt]struct{}{}
	}
	s.activeByCohort[cohort][a] = struct{}{}
	return a, nil
}

// Dispatch charges physical attempts, including same-provider protocol repairs, before I/O.
// The request context and original replay rules remain authoritative. Exhausted budgets
// deny only new automatic dispatches; observation records the prospective rejection.
func (a *SlowAttempt) Dispatch(ctx context.Context, budget *SlowRetryBudget) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a == nil || budget == nil {
		return nil
	}
	s := a.owner
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	c := s.config
	if !s.appliesLocked(a.advanced) {
		return nil
	}
	if budget.started.IsZero() {
		budget.started = now
		budget.suppliers = map[string]int{}
	}
	supplier := s.supplierLocked(a.cohort.ProviderID)
	minute := now.Unix() / 60
	if s.retryMinute != minute {
		s.retryMinute = minute
		s.retries = 0
	}
	extra := budget.attempts > 0
	blocked := extra && (c.MaxAttempts > 0 && budget.attempts >= c.MaxAttempts || c.WaitBudgetSeconds > 0 && now.Sub(budget.started) >= time.Duration(c.WaitBudgetSeconds)*time.Second || supplier != "" && c.SupplierAttempts > 0 && budget.suppliers[supplier] >= c.SupplierAttempts || c.ExtraRetriesPerMinute > 0 && s.retries >= c.ExtraRetriesPerMinute)
	if blocked {
		s.eventLocked(a.cohort, "retry_budget", "additional physical dispatch exceeds calibrated budget", 1)
		if c.Mode == "automatic" && s.appliesLocked(a.advanced) {
			return ErrSlowProtectionBusy
		}
	}
	budget.attempts++
	if extra {
		s.retries++
	}
	if supplier != "" {
		budget.suppliers[supplier]++
	}
	a.mu.Lock()
	a.started = now
	a.written, a.first = time.Time{}, time.Time{}
	a.stream = slowStreamWatch{}
	a.timedout = false
	a.mu.Unlock()
	return nil
}

// Observe updates upstream timing using transport or parser arrival timestamps.
// Content gaps accumulate physical read time after useful output, excluding overlapping
// synchronous downstream delivery. Heartbeats end individual network reads but do not
// reset the useful-content clock. These diagnostics never directly change routing.
func (a *SlowAttempt) Observe(kind string, at time.Time) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.done {
		return
	}
	a.stream.advance(at, !a.first.IsZero())
	switch kind {
	case "first_output_timeout", "network_timeout":
		a.timedout = true
	case "read_start":
		a.stream.reading = true
		a.stream.network = 0
	case "read_end":
		a.stream.reading = false
	case "delivery_start":
		a.stream.delivering = true
		a.stream.delivery = 0
	case "delivery_end":
		a.stream.delivering = false
	case "written":
		a.written = at
	case "output":
		if a.first.IsZero() {
			a.first = at
		}
		a.stream.content = 0
	}
}

// Finish retires the handle exactly once and appends attributable completion evidence.
// Cancellation and locally rejected requests are omitted from failure scoring. A
// configuration reset or explicit provider removal prevents late completion revival.
func (a *SlowAttempt) Finish(upstreamFailure, canceled bool) {
	if a == nil {
		return
	}
	s := a.owner
	s.mu.Lock()
	defer s.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.done {
		return
	}
	a.done = true
	a.stream.advance(s.now(), !a.first.IsZero())
	_, registered := s.active[a]
	delete(s.active, a)
	delete(s.activeByCohort[a.cohort], a)
	if len(s.activeByCohort[a.cohort]) == 0 {
		delete(s.activeByCohort, a.cohort)
	}
	if !registered || canceled || a.generation != s.generation || !s.appliesLocked(a.advanced) {
		return
	}
	r := s.recordLocked(a.cohort)
	if r == nil {
		return
	}
	start := a.written
	if start.IsZero() {
		start = a.started
	}
	latency := -1.0
	if !a.first.IsZero() && !a.first.Before(start) {
		latency = float64(a.first.Sub(start).Microseconds()) / 1000
	}
	upstreamFailure = upstreamFailure || a.timedout
	r.samples[r.next] = slowSample{at: s.now(), latency: latency, failed: upstreamFailure, timedout: a.timedout, gap: a.stream.maxContent, network: a.stream.maxNetwork, delivery: a.stream.maxDelivery}
	r.next = (r.next + 1) % len(r.samples)
	if !upstreamFailure && latency >= 0 && (s.config.SlowMS == 0 || latency < float64(s.config.SlowMS)) {
		r.recoverySamples++
	} else {
		r.recoverySamples = 0
		r.healthySince = time.Time{}
	}
	s.healthLocked(a.cohort)
}

// Forget removes provider scoring and active tracking after administrative exclusion.
// It never cancels the underlying request or changes the persisted scheduling switch.
// Late completion cannot recreate the discarded health window because registration is removed.
func (s *SlowProtection) Forget(id int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.records {
		if key.ProviderID == id {
			delete(s.records, key)
		}
	}
	for a := range s.active {
		if a.cohort.ProviderID == id {
			delete(s.active, a)
			delete(s.activeByCohort, a.cohort)
		}
	}
}

// Decision returns same-tier weight and eligibility for an already eligible candidate.
// Callers apply group membership and manual scheduling before invoking it. Basic
// scheduling intervenes only in sustained failures or serious waiting accumulation.
func (s *SlowProtection) Decision(c SlowCohort, advanced bool) (float64, bool) {
	if s == nil {
		return 1, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.appliesLocked(advanced) {
		return 1, true
	}
	h := s.healthLocked(c)
	if s.config.Mode != "automatic" || !h.Restricted {
		return 1, true
	}
	if !advanced && h.Reason != "upstream_failures" && h.Reason != "waiting_backlog" && h.Reason != "supplier_failure" {
		return 1, true
	}
	return h.Factor, h.Waiting < s.waitLimitLocked(h.Factor)
}

// Snapshot copies bounded health windows and event history for administrator display.
// The caller excludes manually disabled provider IDs before exposing these observations.
// Percentiles use retained comparable samples; missing first-output evidence stays absent.
func (s *SlowProtection) Snapshot() ([]SlowHealth, []SlowEvent) {
	if s == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]SlowCohort, 0, len(s.records))
	seen := map[SlowCohort]bool{}
	for key := range s.records {
		keys = append(keys, key)
		seen[key] = true
	}
	for a := range s.active {
		if !seen[a.cohort] {
			keys = append(keys, a.cohort)
			seen[a.cohort] = true
		}
	}
	out := make([]SlowHealth, 0, len(keys))
	for _, key := range keys {
		out = append(out, s.healthLocked(key))
	}
	slices.SortFunc(out, func(a, b SlowHealth) int {
		if a.Cohort.ProviderID < b.Cohort.ProviderID {
			return -1
		}
		if a.Cohort.ProviderID > b.Cohort.ProviderID {
			return 1
		}
		return strings.Compare(a.Cohort.Model, b.Cohort.Model)
	})
	return out, append([]SlowEvent{}, s.events...)
}

// appliesLocked selects the captured scheduler strategy under the current global mode.
func (s *SlowProtection) appliesLocked(advanced bool) bool {
	return s.config.Mode != "off" && (advanced && s.config.Advanced || !advanced && s.config.Basic)
}

// waitLimitLocked scales calibrated waiting capacity while permitting limited ordinary recovery.
func (s *SlowProtection) waitLimitLocked(factor float64) int {
	return max(1, int(math.Ceil(float64(s.config.MaxWaiting)*factor)))
}

// supplierLocked resolves only explicitly configured supplier memberships for one provider.
func (s *SlowProtection) supplierLocked(id int64) string {
	return s.suppliers[id]
}

// Automatic reports whether the current strategy permits runtime routing intervention.
// The scalar read avoids cloning supplier memberships on every selection. Callers
// still enforce eligibility through Decision and the physical dispatch gate.
func (s *SlowProtection) Automatic(advanced bool) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.config.Mode == "automatic" && s.appliesLocked(advanced)
}

// recordLocked obtains a bounded window, evicting the least recently used cohort.
// Active handles keep their own timestamps independently. Eviction loses old statistical
// evidence and therefore restarts minimum-sample qualification instead of inventing health.
func (s *SlowProtection) recordLocked(key SlowCohort) *slowRecord {
	if r := s.records[key]; r != nil {
		r.seen = s.now()
		return r
	}
	if len(s.records) >= slowMaxCohorts {
		var oldest SlowCohort
		var at time.Time
		for k, r := range s.records {
			if at.IsZero() || r.seen.Before(at) {
				oldest, at = k, r.seen
			}
		}
		delete(s.records, oldest)
	}
	r := &slowRecord{seen: s.now(), factor: 1}
	s.records[key] = r
	return r
}

// eventLocked retains recent state changes and sends the same scalar evidence to logs.
// Existing operational log persistence owns durable retention. Repeated retry-budget
// events are coalesced within ten seconds to bound diagnostic work during overload.
func (s *SlowProtection) eventLocked(key SlowCohort, action, reason string, factor float64) {
	now := s.now()
	if len(s.events) > 0 {
		last := s.events[len(s.events)-1]
		if last.Cohort == key && last.Action == action && now.Sub(last.At) < 10*time.Second {
			return
		}
	}
	e := SlowEvent{At: now, Cohort: key, Mode: s.config.Mode, Action: action, Reason: reason, Factor: factor}
	if len(s.events) == slowMaxEvents {
		copy(s.events, s.events[1:])
		s.events = s.events[:slowMaxEvents-1]
	}
	s.events = append(s.events, e)
	slog.Info("scheduler.slow_protection", "provider_id", key.ProviderID, "mode", e.Mode, "action", action, "reason", reason, "factor", factor)
}
