package provider

import (
	"context"
	"math"
	"os"
	"runtime"
	"runtime/metrics"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/process"

	"github.com/TokenFlux/TokenRouter/internal/ops"
)

// runtime_performance.go samples Go counters and process CPU for Ops. Each
// observer owns reusable metric and histogram buffers, so repeated ten-second
// reads do not build a history in memory. CPU counters are differenced against
// their own previous observations; host utilization is independent of process
// CPU and the Go runtime's available CPU time.
//
// The first sample establishes baselines and still reports current memory
// gauges. Counter rollback or a long sampling gap discards interval rates.
// Histogram deltas describe GC pauses during the same interval and are copied
// into the monitor before another sample can overwrite them. Callers serialize
// sampling and reset through the collector's single runtime loop.

// runtimeMetricNames orders cumulative counters and memory gauges for the
// observer. Public chart indices are assigned when constructing RuntimePoint.
var runtimeMetricNames = [...]string{
	"/cpu/classes/total:cpu-seconds",
	"/cpu/classes/gc/total:cpu-seconds",
	"/cpu/classes/gc/mark/assist:cpu-seconds",
	"/memory/classes/total:bytes",
	"/memory/classes/heap/released:bytes",
	"/memory/classes/heap/objects:bytes",
	"/gc/heap/live:bytes",
	"/gc/gomemlimit:bytes",
	"/gc/heap/allocs:bytes",
	"/gc/cycles/total:gc-cycles",
	"/gc/pauses:seconds",
}

// runtimeObserver retains the latest counters used by one serial sampling loop.
type runtimeObserver struct {
	// samples and histogram buffers belong to the collector's serial runtime loop.
	// SampleRuntime returns borrowed histogram deltas that the monitor consumes before reuse.
	samples      []metrics.Sample // reusable Go runtime metric slots
	previous     [10]float64      // cumulative counters and prior gauges
	present      [10]bool         // preceding metric availability flags
	previousAt   time.Time        // previous observation clock timestamp
	process      *process.Process // current process CPU counter reader
	processCPU   float64          // previous user plus system seconds
	processValid bool             // previous process counter read succeeded
	hostTotal    float64          // previous aggregate host CPU seconds
	hostBusy     float64          // previous nonidle host CPU seconds
	hostValid    bool             // previous host counter read succeeded
	counts       []uint64         // previous cumulative pause histogram counts
	deltaCounts  []uint64         // reusable interval pause count differences
}

// ResetRuntime discards counters when monitoring is disabled. The next sample
// establishes fresh baselines before reporting rates, so time spent disabled
// cannot produce a misleading interval spike.
func (observer *HostObserver) ResetRuntime() {
	observer.runtime = nil
}

// SampleRuntime reads one process-local sample without database access. Callers
// serialize calls with ResetRuntime and consume histogram deltas before the
// next sample because histogram storage is reused between observations.
func (observer *HostObserver) SampleRuntime(ctx context.Context) ops.RuntimePoint {
	if observer.runtime == nil {
		state := &runtimeObserver{samples: make([]metrics.Sample, len(runtimeMetricNames))}
		for index, name := range runtimeMetricNames {
			state.samples[index].Name = name
		}
		state.process, _ = process.NewProcess(int32(os.Getpid()))
		observer.runtime = state
	}
	return observer.runtime.sample(ctx)
}

// sample computes interval rates only after two usable observations. Missing
// metrics remain absent and reset their own baseline; a pause-counter rollback
// drops the whole pause interval before any quantile is calculated.
func (state *runtimeObserver) sample(ctx context.Context) ops.RuntimePoint {
	now := time.Now()
	seconds := now.Sub(state.previousAt).Seconds()
	validInterval := !state.previousAt.IsZero() && seconds > 0 && seconds <= 30
	point := ops.RuntimePoint{At: now, Seconds: seconds}
	if !validInterval {
		point.Seconds = 0
	}
	metrics.Read(state.samples)
	var current [10]float64
	var present [10]bool
	var deltas [10]*float64
	for index := range current {
		value := state.samples[index].Value
		switch value.Kind() {
		case metrics.KindUint64:
			current[index] = float64(value.Uint64())
			present[index] = true
		case metrics.KindFloat64:
			current[index] = value.Float64()
			present[index] = true
		}
		if validInterval && present[index] && state.present[index] && current[index] >= state.previous[index] {
			deltas[index] = runtimeNumber(current[index] - state.previous[index])
		}
	}
	if deltas[0] != nil && *deltas[0] > 0 {
		if deltas[1] != nil {
			point.Values[1] = runtimeNumber(*deltas[1] / *deltas[0] * 100)
		}
		if deltas[2] != nil {
			point.Values[2] = runtimeNumber(*deltas[2] / *deltas[0] * 100)
		}
	}
	if present[3] && present[4] && current[3] >= current[4] {
		point.Values[3] = runtimeNumber((current[3] - current[4]) / bytesPerMB)
	}
	for index := 5; index <= 7; index++ {
		if present[index] && (index != 7 || current[index] < math.MaxInt64) {
			point.Values[index-1] = runtimeNumber(current[index] / bytesPerMB)
		}
	}
	if deltas[8] != nil {
		point.Values[7] = runtimeNumber(*deltas[8] / seconds / bytesPerMB)
	}
	if deltas[9] != nil {
		point.Values[8] = runtimeNumber(*deltas[9] / seconds)
	}
	state.samplePauses(&point, validInterval)
	state.sampleCPU(ctx, &point, validInterval, seconds)
	if used, _, ok := readCgroupMemoryBytes(); ok {
		point.Values[13] = runtimeNumber(float64(used) / bytesPerMB)
	}
	state.previous = current
	state.present = present
	state.previousAt = now
	return point
}

// samplePauses records bucket differences and rebases the cumulative histogram.
// A changed bucket count or any rollback invalidates that interval, while the
// next read can again calculate deltas from the replacement baseline.
func (state *runtimeObserver) samplePauses(point *ops.RuntimePoint, valid bool) {
	value := state.samples[10].Value
	if value.Kind() != metrics.KindFloat64Histogram {
		state.counts = nil
		return
	}
	histogram := value.Float64Histogram()
	if len(state.counts) != len(histogram.Counts) {
		state.counts = make([]uint64, len(histogram.Counts))
		state.deltaCounts = make([]uint64, len(histogram.Counts))
		valid = false
	}
	for index, count := range histogram.Counts {
		if count < state.counts[index] {
			valid = false
		}
		state.deltaCounts[index] = count - state.counts[index]
		state.counts[index] = count
	}
	if valid {
		point.PauseCounts = state.deltaCounts
		point.PauseBounds = histogram.Buckets
		point.Values[9] = ops.RuntimePauseQuantile(point.PauseCounts, point.PauseBounds, .95)
		point.Values[10] = ops.RuntimePauseQuantile(point.PauseCounts, point.PauseBounds, .99)
	}
}

// sampleCPU keeps process and host counter baselines independent. Failed reads
// invalidate that source's next rate, preventing a longer cumulative delta from
// being divided by a shorter sampling interval.
func (state *runtimeObserver) sampleCPU(ctx context.Context, point *ops.RuntimePoint, valid bool, seconds float64) {
	point.Values[11] = runtimeNumber(float64(runtime.NumCPU()))
	if count, err := cpu.CountsWithContext(ctx, true); err == nil && count > 0 {
		point.Values[11] = runtimeNumber(float64(count))
	}
	if state.process != nil {
		usage, err := state.process.TimesWithContext(ctx)
		if err == nil {
			total := usage.User + usage.System
			if valid && state.processValid && total >= state.processCPU {
				point.Values[0] = runtimeNumber((total - state.processCPU) / seconds)
			}
			state.processCPU = total
		}
		state.processValid = err == nil
	}
	times, err := cpu.TimesWithContext(ctx, false)
	if err == nil && len(times) == 1 {
		usage := times[0]
		busy := usage.User + usage.Nice + usage.System + usage.Irq + usage.Softirq + usage.Steal
		total := busy + usage.Idle + usage.Iowait
		if valid && state.hostValid && total > state.hostTotal && busy >= state.hostBusy {
			point.Values[12] = runtimeNumber((busy - state.hostBusy) / (total - state.hostTotal) * 100)
		}
		state.hostTotal = total
		state.hostBusy = busy
		state.hostValid = true
	} else {
		state.hostValid = false
	}
}

// runtimeNumber allocates one finite scalar for nullable observation fields.
func runtimeNumber(value float64) *float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil
	}
	return &value
}
