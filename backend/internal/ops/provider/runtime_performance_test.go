package provider

import (
	"context"
	"runtime"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/ops"
)

// TestRuntimeSamplerBaseline samples the local test process before and after
// resetting observation state. First samples expose gauges but never invented rates.
func TestRuntimeSamplerBaseline(t *testing.T) {
	observer := NewHostObserver(nil, nil)
	first := observer.SampleRuntime(context.Background())
	require.Nil(t, first.Values[0])
	require.Nil(t, first.Values[1])
	require.Nil(t, first.Values[7])
	require.NotNil(t, first.Values[3])
	require.NotNil(t, first.Values[11])
	second := observer.SampleRuntime(context.Background())
	require.NotNil(t, second.Values[7])
	observer.ResetRuntime()
	require.Nil(t, observer.SampleRuntime(context.Background()).Values[7])
}

// BenchmarkRuntimeSampling measures the existing process sampler without running
// application traffic. The measurement includes process and host counter reads from the operating system.
func BenchmarkRuntimeSampling(b *testing.B) {
	observer := NewHostObserver(nil, nil)
	ctx := context.Background()
	observer.SampleRuntime(ctx)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		observer.SampleRuntime(ctx)
	}
}

// TestRuntimeMonitorFootprint measures retained sampler storage after representative sampling.
// It runs only in the isolated test process, using explicit GC to separate retained
// buffers from temporary operating-system reads and reporting the observed heap difference.
func TestRuntimeMonitorFootprint(t *testing.T) {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	observer := NewHostObserver(nil, nil)
	monitor := new(ops.RuntimeMonitor)
	for range 12 {
		monitor.Add(observer.SampleRuntime(context.Background()))
		monitor.Window()
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	retained := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	t.Logf("retained_heap_delta_bytes=%d observer_struct_bytes=%d", retained, unsafe.Sizeof(runtimeObserver{}))
	require.Less(t, retained, int64(1<<20))
	runtime.KeepAlive(observer)
	runtime.KeepAlive(monitor)
}
