package selection

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// slow_protection_scenario_test.go exercises slow_protection.go with the compatible
// selector's group admission and provider-read interfaces. Explicit fixture membership
// verifies priority ordering and current manual scheduling state before dispatch.

// slowSelectionStore retains isolated policy configuration for priority-fence tests.
type slowSelectionStore struct{}

// slowSelectionProviders supplies group membership and current scheduling records explicitly.
type slowSelectionProviders struct {
	Providers                                     // unused repository methods from shared interface
	values    []gatewayprovider.ExecutionProvider // mutable fixture provider record collection
}

// GetValue returns absent policy so test assembly retains observation by default.
func (slowSelectionStore) GetValue(context.Context, string) (string, error) { return "", nil }

// Set accepts isolated test settings without writing any persistent application state.
func (slowSelectionStore) Set(context.Context, string, string) error { return nil }

// ListSchedulableByGroupIDAndPlatform returns only the requested group's fixture members.
func (r *slowSelectionProviders) ListSchedulableByGroupIDAndPlatform(_ context.Context, group int64, _ string) ([]gatewayprovider.ExecutionProvider, error) {
	result := []gatewayprovider.ExecutionProvider{}
	for _, p := range r.values {
		if slices.Contains(p.Record.GroupIDs, group) {
			result = append(result, p)
		}
	}
	return result, nil
}

// GetByID reads current fixture state so a later manual disablement is visible.
func (r *slowSelectionProviders) GetByID(_ context.Context, id int64) (*gatewayprovider.ExecutionProvider, error) {
	for i := range r.values {
		if r.values[i].Record.ID == id {
			return &r.values[i], nil
		}
	}
	return nil, nil
}

// TestProtectionPriorityFenceAndManualDisable isolates two groups with different member priorities.
// Automatic protection must enter one priority layer at a time, stop on a usable
// choice, and exclude manually stopped providers from selection and later dispatch.
func TestProtectionPriorityFenceAndManualDisable(t *testing.T) {
	stats := scheduler.NewRuntimeStats(time.Now)
	stats.SlowProtection = scheduler.NewSlowProtection(slowSelectionStore{}, time.Now)
	config := scheduler.DefaultSlowProtectionConfig()
	config.Mode = "automatic"
	config.Calibrated = true
	config.SlowMS = 1000
	config.SlowRatio = .5
	config.ErrorRatio = .5
	config.MaxWaiting = 10
	config.SustainSeconds = 5
	config.CooldownSeconds = 10
	config.RecoverySeconds = 10
	config.MaxAttempts = 3
	config.WaitBudgetSeconds = 30
	config.SupplierAttempts = 2
	config.ExtraRetriesPerMinute = 10
	require.NoError(t, stats.SlowProtection.Save(context.Background(), config))
	repo := &slowSelectionProviders{}
	for _, value := range []struct {
		id       int64
		priority int
		group    int64
		enabled  bool
	}{{1, 0, 1, true}, {2, 10, 1, true}, {3, -1, 2, true}, {4, -2, 1, false}} {
		repo.values = append(repo.values, gatewayprovider.ExecutionProvider{Record: provider.Record{ID: value.id, Priority: value.priority, GroupIDs: []int64{value.group}, Schedulable: value.enabled, Status: "active", Platform: "openai", Type: "apikey", LoadLocation: time.LoadLocation}})
	}
	s := NewCompatible(CompatibleDependencies{Reads: Reads{Providers: repo}, Shared: Shared{Feedback: stats}}, DefaultOptions())
	ctx := context.WithValue(context.Background(), slowRequestKey{}, scheduler.NewSlowCohort(0, "model", "high", 100))
	group := int64(1)
	var layers [][]int64
	choose := func(_ context.Context, blocked map[int64]struct{}) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
		allowed := []int64{}
		for _, p := range repo.values {
			if slices.Contains(p.Record.GroupIDs, group) {
				if _, skip := blocked[p.Record.ID]; !skip {
					allowed = append(allowed, p.Record.ID)
				}
			}
		}
		layers = append(layers, allowed)
		if slices.Contains(allowed, int64(1)) {
			return nil, scheduler.PlatformDecision{}, scheduler.ErrNoAvailableProviders
		}
		if slices.Contains(allowed, int64(2)) {
			return &gatewayprovider.SelectionResult{Provider: &repo.values[1]}, scheduler.PlatformDecision{}, nil
		}
		return nil, scheduler.PlatformDecision{}, scheduler.ErrNoAvailableProviders
	}
	result, _, err, handled := s.protectedPrioritySelection(ctx, &group, "openai", nil, choose)
	require.True(t, handled)
	require.NoError(t, err)
	require.Equal(t, int64(2), result.Provider.Record.ID)
	require.Equal(t, [][]int64{{1}, {2}}, layers)
	repo.values[1].Record.Schedulable = false
	require.ErrorIs(t, s.CheckDispatchScheduling(ctx, result.Provider), scheduler.ErrNoAvailableProviders)
	for _, mode := range []string{"off", "observe"} {
		config.Mode = mode
		require.NoError(t, stats.SlowProtection.Save(ctx, config))
		layers = nil
		_, _, _, handled = s.protectedPrioritySelection(ctx, &group, "openai", nil, choose)
		require.False(t, handled)
		require.Empty(t, layers)
	}
}
