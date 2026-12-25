package ops

import (
	"math"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestRuntimeMonitorConcurrentReaders overlaps the sampler with dashboard and minute queries.
// Returned scalar pointers belong to their snapshots, so a reader can modify its
// local copy without racing later samples or changing another administrator's result.
func TestRuntimeMonitorConcurrentReaders(t *testing.T) {
	monitor := &RuntimeMonitor{}
	var workers sync.WaitGroup
	workers.Go(func() {
		for range 100 {
			point := RuntimePoint{At: time.Now(), Seconds: 10}
			point.Values[0] = float64Ptr(1)
			monitor.Add(point)
		}
	})
	for range 4 {
		workers.Go(func() {
			for range 100 {
				if point := monitor.Current(time.Now()); point != nil && point.Values[0] != nil {
					*point.Values[0] = 99
				}
				monitor.Window()
			}
		})
	}
	workers.Wait()
	require.Equal(t, 1.0, *monitor.Current(time.Now()).Values[0])
}

// TestRuntimeMonitorWindow merges histogram counts from unequal sample sizes.
// The window percentile must use the combined distribution and clear after consumption.
func TestRuntimeMonitorWindow(t *testing.T) {
	monitor := &RuntimeMonitor{}
	now := time.Now()
	first := RuntimePoint{At: now, Seconds: 10, PauseCounts: []uint64{99, 0}, PauseBounds: []float64{0, .001, .1}}
	first.Values[0] = float64Ptr(1)
	monitor.Add(first)
	second := RuntimePoint{At: now.Add(10 * time.Second), Seconds: 10, PauseCounts: []uint64{0, 1}, PauseBounds: first.PauseBounds}
	second.Values[0] = float64Ptr(3)
	monitor.Add(second)
	window := monitor.Window()
	require.Equal(t, 2.0, *window.Values[0])
	require.Equal(t, 1.0, *window.Values[9])
	require.Equal(t, 1.0, *window.Values[10])
	require.Nil(t, monitor.Window())
	current := monitor.Current(second.At)
	*current.Values[0] = 100
	require.Equal(t, 3.0, *monitor.Current(second.At).Values[0])
	require.Nil(t, monitor.Current(second.At.Add(time.Minute)))
}

// TestRuntimeMonitorMissingSamples distinguishes unavailable rates from observed
// zeros. Long sampling gaps discard old window contributions and empty histograms have no computed pause percentile.
func TestRuntimeMonitorMissingSamples(t *testing.T) {
	monitor := &RuntimeMonitor{}
	now := time.Now()
	first := RuntimePoint{At: now}
	first.Values[0] = float64Ptr(5)
	first.Values[1] = float64Ptr(math.NaN())
	monitor.Add(first)
	require.Nil(t, monitor.Current(now).Values[1])
	second := RuntimePoint{At: now.Add(time.Minute), Seconds: 10}
	second.Values[0] = float64Ptr(0)
	monitor.Add(second)
	window := monitor.Window()
	require.Equal(t, 0.0, *window.Values[0])
	require.Nil(t, window.Values[9])
	require.Nil(t, RuntimePauseQuantile([]uint64{1}, []float64{0, math.Inf(1)}, .99))
}
