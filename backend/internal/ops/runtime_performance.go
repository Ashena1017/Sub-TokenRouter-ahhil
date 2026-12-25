package ops

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"
)

// runtime_performance.go aggregates process observations for the runtime panel.
// Samples belong to one process and carry nullable values when a counter has
// no baseline. The collector keeps one current sample and one bounded window;
// queries copy those values before accessing historical storage.
//
// Pause counts are merged before calculating a minute percentile. Persisted
// percentiles use a maximum when several minutes share a chart bucket, because
// averaging percentiles would imply a distribution that was never measured.
// Sampling and publication are serialized by the monitor mutex, while database
// work happens after that mutex is released so an unavailable database cannot
// delay the gateway or retain an expanding observation queue.

// RuntimeMetricCount fixes the version-one storage order shared by the sampler,
// PostgreSQL array and frontend. Append changes require a versioned migration.
const RuntimeMetricCount = 14

// RuntimePoint contains independent scalar measurements from one sampling window.
type RuntimePoint struct {
	At time.Time `json:"at"` // sample or historical bucket timestamp
	// Values distinguishes unobserved metrics from measured zeros. Monitor and storage
	// readers return independent scalars before concurrent consumers can retain them.
	Values [RuntimeMetricCount]*float64 `json:"values"` // ordered nullable numerical observations
	// PauseCounts and PauseBounds borrow the sampler's reusable histogram storage.
	// Add consumes them synchronously before the next sample; Current omits both slices.
	PauseCounts []uint64  `json:"-"` // interval observations per pause bucket
	PauseBounds []float64 `json:"-"` // seconds at histogram bucket boundaries
	Seconds     float64   `json:"-"` // elapsed valid sampling interval seconds
}

// RuntimeSampler supplies samples and supports discarding stale counter baselines.
type RuntimeSampler interface {
	// SampleRuntime reads scalar gauges and counter deltas for one serialized sampler.
	// Callers consume borrowed histogram slices before invoking the next sample or reset.
	SampleRuntime(context.Context) RuntimePoint
	// ResetRuntime discards previous counters so resumed collection establishes a fresh baseline.
	// Callers serialize reset with sampling; the next observation reports gauges without interval rates.
	ResetRuntime()
}

// RuntimeHistoryReader reads bounded history from the existing system-metric table.
type RuntimeHistoryReader interface {
	// RuntimeHistory reads nullable global samples using a bounded interval and bucket size.
	// Implementations honor cancellation and reject windows exceeding thirty days or 1,440 points.
	RuntimeHistory(context.Context, time.Time, time.Time, int) ([]RuntimePoint, error)
}

// RuntimePerformance combines a live sample with separately requested historical data.
type RuntimePerformance struct {
	Enabled       bool           `json:"enabled"`          // independent runtime collection enablement
	Current       *RuntimePoint  `json:"current"`          // fresh process observation or null
	Points        []RuntimePoint `json:"points,omitempty"` // optional ordered historical chart samples
	BucketSeconds int            `json:"bucket_seconds"`   // historical aggregation interval in seconds
}

// RuntimeMonitor owns a current snapshot and a single minute's aggregation state.
// Readers receive immutable scalar copies; sampling buffers remain with their owner.
type RuntimeMonitor struct {
	// mu guards the current snapshot and unfinished window together. Database work
	// starts only after Window copies and clears the aggregate under this mutex.
	mu       sync.Mutex                  // guards sampling and query publication
	current  *RuntimePoint               // latest independent scalar observation
	sums     [RuntimeMetricCount]float64 // time-weighted sums for ordinary metrics
	weights  [RuntimeMetricCount]float64 // valid elapsed weight per metric
	counts   []uint64                    // summed interval pause bucket counts
	bounds   []float64                   // owned pause bucket boundaries seconds
	windowAt time.Time                   // last contributing sample timestamp
}

// Add publishes a sample and accumulates finite observations with elapsed-time
// weights. A sample gap longer than thirty seconds starts a fresh window, so
// disabled monitoring and delayed samplers cannot manufacture continuous data.
// Ordinary gauges use each sample's actual interval; a baseline gauge gets unit
// weight because no elapsed counter interval exists yet. Histogram counts merge
// independently of gauge weights, so a minute percentile reflects all recorded
// pauses rather than an average of percentile estimates from unequal sample sizes.
func (monitor *RuntimeMonitor) Add(point RuntimePoint) {
	monitor.mu.Lock()
	defer monitor.mu.Unlock()
	if monitor.current != nil && point.At.Sub(monitor.current.At) > 30*time.Second {
		monitor.resetWindow()
	}
	copyPoint := point
	copyPoint.PauseCounts = nil
	copyPoint.PauseBounds = nil
	for index, value := range point.Values {
		if value == nil || math.IsNaN(*value) || math.IsInf(*value, 0) {
			copyPoint.Values[index] = nil
			continue
		}
		copyPoint.Values[index] = float64Ptr(*value)
		if index == 9 || index == 10 {
			continue
		}
		weight := point.Seconds
		if weight <= 0 {
			weight = 1
		}
		monitor.sums[index] += *value * weight
		monitor.weights[index] += weight
	}
	monitor.current = &copyPoint
	monitor.windowAt = point.At
	if len(point.PauseCounts) > 0 && len(point.PauseBounds) == len(point.PauseCounts)+1 {
		if len(monitor.counts) != len(point.PauseCounts) {
			monitor.counts = make([]uint64, len(point.PauseCounts))
			monitor.bounds = append([]float64(nil), point.PauseBounds...)
		}
		for index, count := range point.PauseCounts {
			monitor.counts[index] += count
		}
	}
}

// Current returns a copied live observation while it remains within thirty
// seconds of now. A missing or stale sample is unavailable, including after
// monitoring stops, rather than an observed zero.
func (monitor *RuntimeMonitor) Current(now time.Time) *RuntimePoint {
	monitor.mu.Lock()
	defer monitor.mu.Unlock()
	if monitor.current == nil || now.Sub(monitor.current.At) > 30*time.Second {
		return nil
	}
	point := *monitor.current
	for index, value := range point.Values {
		if value != nil {
			point.Values[index] = float64Ptr(*value)
		}
	}
	return &point
}

// Window consumes the accumulated window before a persistence attempt. Failure
// to store that snapshot leaves a gap; it does not retain old samples or add
// them to a later minute's measurements.
func (monitor *RuntimeMonitor) Window() *RuntimePoint {
	monitor.mu.Lock()
	defer monitor.mu.Unlock()
	if monitor.windowAt.IsZero() {
		return nil
	}
	point := &RuntimePoint{At: monitor.windowAt}
	for index, weight := range monitor.weights {
		if weight > 0 {
			point.Values[index] = float64Ptr(monitor.sums[index] / weight)
		}
	}
	point.Values[9] = RuntimePauseQuantile(monitor.counts, monitor.bounds, .95)
	point.Values[10] = RuntimePauseQuantile(monitor.counts, monitor.bounds, .99)
	monitor.resetWindow()
	return point
}

// resetWindow clears aggregation while retaining bounded histogram allocations.
func (monitor *RuntimeMonitor) resetWindow() {
	clear(monitor.sums[:])
	clear(monitor.weights[:])
	clear(monitor.counts)
	monitor.windowAt = time.Time{}
}

// RuntimePauseQuantile estimates a millisecond percentile using the histogram's
// finite upper bucket bound. Empty samples and an unbounded selected bucket
// return nil; callers display those cases as unavailable observations.
func RuntimePauseQuantile(counts []uint64, bounds []float64, quantile float64) *float64 {
	if len(bounds) != len(counts)+1 || quantile <= 0 || quantile > 1 {
		return nil
	}
	var total uint64
	for _, count := range counts {
		total += count
	}
	if total == 0 {
		return nil
	}
	target := uint64(math.Ceil(float64(total) * quantile))
	var cumulative uint64
	for index, count := range counts {
		cumulative += count
		if cumulative >= target {
			value := bounds[index+1] * 1000
			if math.IsInf(value, 0) || math.IsNaN(value) {
				return nil
			}
			return float64Ptr(value)
		}
	}
	return nil
}

// GetRuntimePerformance checks monitoring and optionally reads at most 1,440
// history points. Live-only calls do not access historical storage; both forms
// return a stale live observation as null.
func (service *OpsService) GetRuntimePerformance(ctx context.Context, start, end time.Time, history bool) (*RuntimePerformance, error) {
	if err := service.RequireMonitoringEnabled(ctx); err != nil {
		return nil, err
	}
	result := &RuntimePerformance{Enabled: !service.OpsAdvancedSettingsSnapshot().RuntimePerformanceDisabled}
	if !result.Enabled {
		return result, nil
	}
	if service.runtimeMonitor != nil {
		result.Current = service.runtimeMonitor.Current(time.Now())
	}
	if !history {
		return result, nil
	}
	if !end.After(start) || end.Sub(start) > 30*24*time.Hour {
		return nil, fmt.Errorf("runtime history requires a positive window of at most 30 days")
	}
	reader, ok := service.opsRepo.(RuntimeHistoryReader)
	if !ok {
		return nil, fmt.Errorf("runtime history unavailable")
	}
	result.BucketSeconds = max(60, int(math.Ceil(end.Sub(start).Seconds()/1439/60))*60)
	var err error
	result.Points, err = reader.RuntimeHistory(ctx, start, end, result.BucketSeconds)
	return result, err
}

// Reset discards current and pending samples when collection is administratively disabled.
// The sampler separately drops counter baselines. Reenabling therefore starts with
// missing rates instead of averaging measurements across the disabled interval.
func (monitor *RuntimeMonitor) Reset() {
	monitor.mu.Lock()
	defer monitor.mu.Unlock()
	monitor.current = nil
	monitor.resetWindow()
}

// RuntimeAlertMetric reads a fresh process measurement for the existing alert evaluator.
// Missing baselines, disabled monitoring, and stale samples break alert continuity.
// Heap pressure compares live heap with a finite positive configured soft limit.
func (service *OpsService) RuntimeAlertMetric(ctx context.Context, name string) (float64, bool) {
	if service == nil || service.runtimeMonitor == nil || !service.IsMonitoringEnabled(ctx) || service.OpsAdvancedSettingsSnapshot().RuntimePerformanceDisabled {
		return 0, false
	}
	point := service.runtimeMonitor.Current(time.Now())
	if point == nil {
		return 0, false
	}
	index := -1
	switch name {
	case "gc_cpu_percent":
		index = 1
	case "gc_assist_percent":
		index = 2
	case "allocation_mib_per_second":
		index = 7
	case "live_heap_limit_percent":
		if point.Values[5] != nil && point.Values[6] != nil && *point.Values[6] > 0 {
			return *point.Values[5] / *point.Values[6] * 100, true
		}
	}
	if index >= 0 && point.Values[index] != nil {
		return *point.Values[index], true
	}
	return 0, false
}
