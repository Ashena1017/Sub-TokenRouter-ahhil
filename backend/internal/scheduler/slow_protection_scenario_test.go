package scheduler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// slow_protection_scenario_test.go combines slow_protection.go, slow_protection_config.go,
// slow_protection_health.go, and slow_protection_stream.go against a controlled clock.
// Scenarios distinguish observation from intervention, isolate supplier membership,
// and verify ongoing waits, recovery, budget rejection, and administrative removal.

// slowSettingsMemory isolates policy persistence and permits failure injection in tests.
type slowSettingsMemory struct {
	value string // isolated stored policy JSON
	fail  bool   // injected persistence failure switch
}

// TestSlowProtectionConcurrentObservation overlaps request callbacks, snapshots, and policy resets.
// Retired attempts cannot revive discarded windows, and both active indexes must drain
// after every goroutine finishes, including handles removed by administrative disablement.
func TestSlowProtectionConcurrentObservation(t *testing.T) {
	s := NewSlowProtection(&slowSettingsMemory{}, time.Now)
	var workers sync.WaitGroup
	for worker := range 8 {
		workers.Go(func() {
			for range 40 {
				key := NewSlowCohort(int64(worker+1), "model", "high", 100)
				a, err := s.Begin(key, worker%2 == 0)
				if err != nil {
					t.Error(err)
					return
				}
				var budget SlowRetryBudget
				if err := a.Dispatch(t.Context(), &budget); err != nil {
					t.Error(err)
				}
				a.Observe("written", time.Now())
				a.Observe("read_start", time.Now())
				s.StallMetric("upstream_network_idle_ms")
				a.Observe("read_end", time.Now())
				a.Observe("output", time.Now())
				s.Snapshot()
				if worker%2 == 0 {
					s.Forget(key.ProviderID)
				}
				a.Finish(false, false)
			}
		})
	}
	workers.Go(func() {
		for range 15 {
			if err := s.Save(t.Context(), DefaultSlowProtectionConfig()); err != nil {
				t.Error(err)
			}
		}
	})
	workers.Wait()
	require.Empty(t, s.active)
	require.Empty(t, s.activeByCohort)
}

// TestSlowProtectionStreamClocks separates heartbeat reads from semantic progress and delivery.
// A live downstream block suppresses upstream alarms, while heartbeat-only reads after
// useful output accumulate content wait without being mistaken for new useful output.
func TestSlowProtectionStreamClocks(t *testing.T) {
	now := time.Unix(100, 0)
	s := NewSlowProtection(&slowSettingsMemory{}, func() time.Time { return now })
	a, err := s.Begin(NewSlowCohort(1, "model", "high", 100), true)
	require.NoError(t, err)
	a.Observe("written", now)
	a.Observe("read_start", now)
	now = now.Add(time.Second)
	value, ok := s.StallMetric("upstream_first_output_wait_ms")
	require.True(t, ok)
	require.Equal(t, 1000.0, value)
	a.Observe("read_end", now)
	a.Observe("output", now)
	for range 3 {
		a.Observe("read_start", now)
		now = now.Add(time.Second)
		a.Observe("read_end", now)
	}
	a.Observe("read_start", now)
	value, _ = s.StallMetric("upstream_content_stall_ms")
	require.Equal(t, 3000.0, value)
	a.Observe("delivery_start", now)
	now = now.Add(20 * time.Second)
	value, _ = s.StallMetric("upstream_content_stall_ms")
	require.Zero(t, value)
	value, _ = s.StallMetric("upstream_downstream_write_ms")
	require.Equal(t, 20000.0, value)
	a.Observe("delivery_end", now)
	now = now.Add(time.Second)
	value, _ = s.StallMetric("upstream_content_stall_ms")
	require.Equal(t, 4000.0, value)
	a.Observe("network_timeout", now)
	a.Finish(false, false)
	health, _ := s.Snapshot()
	require.Equal(t, int64(4000), health[0].MaxContentGapMS)
	require.Equal(t, int64(1000), health[0].MaxNetworkIdleMS)
	require.Equal(t, int64(20000), health[0].MaxDownstreamWriteMS)
	require.Equal(t, 1.0, health[0].TimeoutRatio)
	_, ok = s.StallMetric("upstream_network_idle_ms")
	require.False(t, ok)
}

// TestSlowProtectionRecoveryAndSupplierIsolation exercises staged recovery and explicit correlation.
// Two sustained failing members can qualify their shared domain; removing those members
// stops new correlated restrictions, and fresh healthy samples restore traffic in steps.
func TestSlowProtectionRecoveryAndSupplierIsolation(t *testing.T) {
	now := time.Unix(100, 0)
	s := NewSlowProtection(&slowSettingsMemory{}, func() time.Time { return now })
	c := calibratedSlowConfig()
	c.Mode = "automatic"
	c.WindowSeconds = 60
	c.SupplierGroups = []SupplierFaultGroup{{Name: "shared", ProviderIDs: []int64{1, 2, 3, 4}}}
	require.NoError(t, s.Save(context.Background(), c))
	for _, id := range []int64{1, 2} {
		key := NewSlowCohort(id, "model", "high", 100)
		for range c.MinSamples {
			a, err := s.Begin(key, true)
			require.NoError(t, err)
			a.Finish(true, false)
		}
		now = now.Add(3 * time.Second)
		factor, _ := s.Decision(key, true)
		require.Equal(t, .25, factor)
	}
	key := NewSlowCohort(3, "model", "high", 100)
	s.Decision(key, true)
	now = now.Add(3 * time.Second)
	factor, _ := s.Decision(key, true)
	require.Equal(t, .25, factor)
	s.Forget(1)
	s.Forget(2)
	factor, _ = s.Decision(NewSlowCohort(4, "model", "high", 100), true)
	require.Equal(t, 1.0, factor)
	now = now.Add(61 * time.Second)
	for _, expected := range []float64{.5, .75, 1} {
		for range c.MinSamples {
			a, err := s.Begin(key, true)
			require.NoError(t, err)
			a.Observe("written", now)
			a.Observe("output", now.Add(time.Millisecond))
			a.Finish(false, false)
		}
		now = now.Add(3 * time.Second)
		factor, _ = s.Decision(key, true)
		require.Equal(t, expected, factor)
	}
}

// GetValue returns the isolated saved policy without accessing external services.
func (s *slowSettingsMemory) GetValue(context.Context, string) (string, error) { return s.value, nil }

// Set preserves the previous value when the test injects a persistence failure.
func (s *slowSettingsMemory) Set(_ context.Context, _ string, value string) error {
	if s.fail {
		return errors.New("storage unavailable")
	}
	s.value = value
	return nil
}

// calibratedSlowConfig constructs explicit synthetic thresholds for deterministic protection scenarios.
func calibratedSlowConfig() SlowProtectionConfig {
	c := DefaultSlowProtectionConfig()
	c.Calibrated = true
	c.SlowMS = 1000
	c.SlowRatio = .5
	c.ErrorRatio = .5
	c.MaxWaiting = 4
	c.SustainSeconds = 2
	c.CooldownSeconds = 2
	c.RecoverySeconds = 2
	c.MinSamples = 5
	c.MaxAttempts = 3
	c.WaitBudgetSeconds = 10
	c.SupplierAttempts = 2
	c.ExtraRetriesPerMinute = 10
	return c
}

// TestSlowProtectionLiveBacklog exercises ongoing waits before any request completes.
// Observation preserves dispatch, while automatic mode caps only waiting traffic and
// continues counting semantic generations separately from heartbeats and response headers.
func TestSlowProtectionLiveBacklog(t *testing.T) {
	for _, mode := range []string{"observe", "automatic"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Unix(100, 0)
			s := NewSlowProtection(&slowSettingsMemory{}, func() time.Time { return now })
			c := calibratedSlowConfig()
			c.Mode = mode
			require.NoError(t, s.Save(context.Background(), c))
			key := NewSlowCohort(1, "model", "high", 10<<20)
			attempts := []*SlowAttempt{}
			for range 4 {
				a, err := s.Begin(key, true)
				require.NoError(t, err)
				a.Observe("written", now)
				attempts = append(attempts, a)
			}
			now = now.Add(2 * time.Second)
			_, allowed := s.Decision(key, true)
			require.True(t, allowed)
			now = now.Add(3 * time.Second)
			factor, allowed := s.Decision(key, true)
			if mode == "automatic" {
				require.False(t, allowed)
				require.Equal(t, .25, factor)
			} else {
				require.True(t, allowed)
				require.Equal(t, 1.0, factor)
			}
			health, _ := s.Snapshot()
			require.Len(t, health, 1)
			require.Equal(t, 4, health[0].Overdue)
			require.Nil(t, health[0].P95MS)
			attempts[0].Observe("heartbeat", now)
			health, _ = s.Snapshot()
			require.Equal(t, 4, health[0].Waiting)
			for _, a := range attempts {
				a.Observe("output", now)
			}
			health, _ = s.Snapshot()
			require.Equal(t, 0, health[0].Waiting)
			require.Equal(t, 4, health[0].Generating)
			_, allowed = s.Decision(key, true)
			require.True(t, allowed)
			for _, a := range attempts {
				a.Finish(false, false)
				a.Finish(false, false)
			}
			health, _ = s.Snapshot()
			require.Equal(t, 4, health[0].Samples)
		})
	}
}

// TestSlowProtectionBudgetsAndRemoval exercises physical repairs, supplier budgets, and disablement.
// Rejected dispatches do not spend another ticket, and late completion cannot recreate
// a provider's observations after its manual scheduling state has been removed.
func TestSlowProtectionBudgetsAndRemoval(t *testing.T) {
	now := time.Unix(100, 0)
	s := NewSlowProtection(&slowSettingsMemory{}, func() time.Time { return now })
	c := calibratedSlowConfig()
	c.Mode = "automatic"
	c.SupplierGroups = []SupplierFaultGroup{{Name: "explicit", ProviderIDs: []int64{1, 2}}}
	require.NoError(t, s.Save(context.Background(), c))
	budget := new(SlowRetryBudget)
	a, err := s.Begin(NewSlowCohort(1, "model", "high", 100), true)
	require.NoError(t, err)
	require.NoError(t, a.Dispatch(context.Background(), budget))
	require.NoError(t, a.Dispatch(context.Background(), budget))
	b, err := s.Begin(NewSlowCohort(2, "model", "high", 100), true)
	require.NoError(t, err)
	require.ErrorIs(t, b.Dispatch(context.Background(), budget), ErrSlowProtectionBusy)
	require.Equal(t, 2, budget.attempts)
	s.Forget(1)
	a.Finish(true, false)
	health, _ := s.Snapshot()
	for _, h := range health {
		require.NotEqual(t, int64(1), h.Cohort.ProviderID)
	}
	b.Finish(false, true)
	c.Mode = "observe"
	require.NoError(t, s.Save(context.Background(), c))
	a, err = s.Begin(NewSlowCohort(1, "model", "high", 100), true)
	require.NoError(t, err)
	for range 6 {
		require.NoError(t, a.Dispatch(context.Background(), budget))
	}
	a.Finish(false, true)
}

// TestSlowProtectionSaveFailureAndCohorts checks calibrated enablement and publication ordering.
// Failed writes retain observation policy, and incomparable model or reasoning cohorts
// cannot inherit another cohort's failures merely because they share a provider.
func TestSlowProtectionSaveFailureAndCohorts(t *testing.T) {
	store := &slowSettingsMemory{}
	now := time.Unix(100, 0)
	s := NewSlowProtection(store, func() time.Time { return now })
	c := DefaultSlowProtectionConfig()
	c.Mode = "automatic"
	require.Error(t, s.Save(context.Background(), c))
	c = calibratedSlowConfig()
	c.Mode = "automatic"
	store.fail = true
	require.Error(t, s.Save(context.Background(), c))
	require.Equal(t, "observe", s.Config().Mode)
	store.fail = false
	require.NoError(t, s.Save(context.Background(), c))
	key := NewSlowCohort(1, "model", "high", 100)
	for range 5 {
		a, err := s.Begin(key, true)
		require.NoError(t, err)
		a.Finish(true, false)
	}
	now = now.Add(3 * time.Second)
	factor, _ := s.Decision(key, true)
	require.Equal(t, .25, factor)
	for _, other := range []SlowCohort{NewSlowCohort(1, "other", "high", 100), NewSlowCohort(1, "model", "low", 100), NewSlowCohort(1, "model", "high", 10<<20)} {
		factor, allowed := s.Decision(other, true)
		require.Equal(t, 1.0, factor)
		require.True(t, allowed)
	}
	// Empty windows do not count as successful recovery traffic.
	now = now.Add(10 * time.Minute)
	factor, _ = s.Decision(key, true)
	require.Equal(t, .25, factor)
}
