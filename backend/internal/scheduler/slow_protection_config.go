package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// slow_protection_config.go persists the global slow-upstream policy and validates
// administrator-supplied calibration. Observation is the initial mode, so installing
// this feature cannot silently change an existing group's scheduling behavior.
// Thresholds for intervention remain absent until an administrator supplies them.
// The configuration names supplier fault domains explicitly rather than inferring
// shared infrastructure from provider names, credentials, or routing-group membership.
//
// Configuration writes complete before runtime publication. A separate update lock
// serializes administrative saves without holding the observation mutex during SQL
// work; request selection reads only the published in-memory value. Changing policy
// discards previous health windows, preventing observations collected under one
// threshold from immediately activating a different policy.

// SlowProtectionSetting identifies one atomic settings record shared by the global
// mode, strategy switches, calibrated thresholds, and explicit supplier memberships.
const SlowProtectionSetting = "scheduler_slow_protection"

// SlowSettingsStore supplies only the persistence operations required by this policy.
type SlowSettingsStore interface {
	// GetValue reads saved configuration during startup, outside business request dispatch.
	// Return an empty value for absent settings. Load validates stored JSON before
	// publishing it and retains the initial observation policy when reading fails.
	GetValue(context.Context, string) (string, error)
	// Set commits a complete validated configuration before runtime publication occurs.
	// Honor the supplied context and return storage failures to Save. A failed
	// call leaves the previously published policy and its health windows active.
	Set(context.Context, string, string) error
}

// SupplierFaultGroup identifies administrator-confirmed providers sharing an upstream dependency.
type SupplierFaultGroup struct {
	Name        string  `json:"name"`         // explicit supplier domain name
	ProviderIDs []int64 `json:"provider_ids"` // configured member provider identifiers
}

// SlowProtectionConfig contains global controls and calibrated intervention budgets.
type SlowProtectionConfig struct {
	Mode                  string               `json:"mode"`                     // off, observe, or automatic
	Basic                 bool                 `json:"basic"`                    // basic scheduler application switch
	Advanced              bool                 `json:"advanced"`                 // advanced scheduler application switch
	Calibrated            bool                 `json:"calibrated"`               // administrator confirmed observation baseline
	WindowSeconds         int                  `json:"window_seconds"`           // completed observation retention seconds
	MinSamples            int                  `json:"min_samples"`              // minimum completed comparable observations
	SlowMS                int                  `json:"slow_ms"`                  // calibrated first output threshold
	SlowRatio             float64              `json:"slow_ratio"`               // abnormal slow observation fraction
	ErrorRatio            float64              `json:"error_ratio"`              // abnormal upstream failure fraction
	MaxWaiting            int                  `json:"max_waiting"`              // abnormal channel waiting concurrency
	SustainSeconds        int                  `json:"sustain_seconds"`          // required continuous abnormal seconds
	CooldownSeconds       int                  `json:"cooldown_seconds"`         // minimum restriction lifetime seconds
	RecoverySeconds       int                  `json:"recovery_seconds"`         // successful recovery step duration
	MaxAttempts           int                  `json:"max_attempts"`             // total physical dispatch budget
	WaitBudgetSeconds     int                  `json:"wait_budget_seconds"`      // retry elapsed time budget
	SupplierAttempts      int                  `json:"supplier_attempts"`        // dispatches per explicit supplier group
	ExtraRetriesPerMinute int                  `json:"extra_retries_per_minute"` // process-wide extra dispatch allowance
	SupplierGroups        []SupplierFaultGroup `json:"supplier_groups"`          // administrator supplied correlated domains
}

// DefaultSlowProtectionConfig observes existing traffic without supplying intervention thresholds.
// Window and sample limits only bound observation storage. Automatic mode requires
// explicit calibration and complete budgets before it can be saved.
func DefaultSlowProtectionConfig() SlowProtectionConfig {
	return SlowProtectionConfig{Mode: "observe", Basic: true, Advanced: true, WindowSeconds: 300, MinSamples: 20, SupplierGroups: []SupplierFaultGroup{}}
}

// Validate rejects unknown modes, unbounded windows, conflicting domains, and incomplete
// automatic protection. Observation accepts missing thresholds so baseline collection
// can precede intervention; supplied thresholds must still have valid units and ranges.
func (c SlowProtectionConfig) Validate() error {
	if c.Mode != "off" && c.Mode != "observe" && c.Mode != "automatic" {
		return errors.New("mode must be off, observe, or automatic")
	}
	if c.WindowSeconds < 60 || c.WindowSeconds > 3600 || c.MinSamples < 5 || c.MinSamples > 128 {
		return errors.New("window_seconds must be 60..3600 and min_samples 5..128")
	}
	if c.SlowMS < 0 || c.SlowMS > 3600000 || c.MaxWaiting < 0 || c.MaxWaiting > 4096 || c.SlowRatio < 0 || c.SlowRatio > 1 || c.ErrorRatio < 0 || c.ErrorRatio > 1 {
		return errors.New("invalid latency, concurrency, or ratio calibration")
	}
	if c.SustainSeconds < 0 || c.SustainSeconds > 3600 || c.CooldownSeconds < 0 || c.CooldownSeconds > 3600 || c.RecoverySeconds < 0 || c.RecoverySeconds > 3600 || c.WaitBudgetSeconds < 0 || c.WaitBudgetSeconds > 3600 || c.MaxAttempts < 0 || c.MaxAttempts > 16 || c.SupplierAttempts < 0 || c.SupplierAttempts > 16 || c.ExtraRetriesPerMinute < 0 || c.ExtraRetriesPerMinute > 10000 {
		return errors.New("invalid protection time or retry budget")
	}
	if c.Mode == "automatic" && (!c.Calibrated || c.SlowMS == 0 || c.SlowRatio == 0 || c.ErrorRatio == 0 || c.MaxWaiting == 0 || c.SustainSeconds == 0 || c.CooldownSeconds == 0 || c.RecoverySeconds == 0 || c.MaxAttempts == 0 || c.WaitBudgetSeconds == 0 || c.SupplierAttempts == 0 || c.ExtraRetriesPerMinute == 0) {
		return errors.New("automatic protection requires calibrated thresholds and retry budgets")
	}
	if len(c.SupplierGroups) > 128 {
		return errors.New("at most 128 supplier fault groups are supported")
	}
	ids := map[int64]bool{}
	names := map[string]bool{}
	for _, g := range c.SupplierGroups {
		if strings.TrimSpace(g.Name) == "" || len(g.Name) > 80 || names[g.Name] || len(g.ProviderIDs) < 2 || len(g.ProviderIDs) > 128 {
			return errors.New("supplier groups require unique names and 2..128 provider IDs")
		}
		names[g.Name] = true
		for _, id := range g.ProviderIDs {
			if id <= 0 || ids[id] {
				return fmt.Errorf("invalid or duplicated supplier provider ID: %d", id)
			}
			ids[id] = true
		}
	}
	return nil
}

// Load reads startup policy with a bounded context and retains observation on failure.
// It runs before this instance is shared with dispatchers. Malformed stored policy
// is returned as an error so assembly can report the fallback explicitly.
func (s *SlowProtection) Load(ctx context.Context) error {
	if s == nil || s.store == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	raw, err := s.store.GetValue(ctx, SlowProtectionSetting)
	if err != nil {
		return err
	}
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	c := DefaultSlowProtectionConfig()
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return err
	}
	if err := c.Validate(); err != nil {
		return err
	}
	s.config = cloneSlowConfig(c)
	s.suppliers = slowSupplierIndex(c)
	return nil
}

// Save commits configuration before replacing the active policy and health windows.
// Concurrent saves are serialized independently of metric reads. Failed persistence
// leaves both runtime configuration and accumulated observations unchanged.
//
// Request selection keeps reading the previously published policy while storage is
// updated. After a successful write, publication replaces configuration and supplier
// membership under the observation mutex, then advances the generation. Existing
// requests may finish normally, but their old generation cannot repopulate windows
// that belong to the newly saved calibration. The caller retains ownership of its
// input slices; runtime publication copies nested supplier membership before use.
func (s *SlowProtection) Save(ctx context.Context, c SlowProtectionConfig) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if s == nil || s.store == nil {
		return errors.New("slow protection settings unavailable")
	}
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := s.store.Set(ctx, SlowProtectionSetting, string(raw)); err != nil {
		return err
	}
	// Persist first so a failed administrative save cannot partially enable protection.
	// Existing attempts finish under their captured generation without repopulating reset windows.
	s.mu.Lock()
	s.config = cloneSlowConfig(c)
	s.suppliers = slowSupplierIndex(c)
	s.records = make(map[SlowCohort]*slowRecord)
	s.generation++
	s.eventLocked(SlowCohort{}, "configuration", "global policy updated", 1)
	s.mu.Unlock()
	return nil
}

// slowSupplierIndex builds immutable membership lookup after configuration validation succeeds.
// Validation rejects duplicate membership, so each identifier has one domain. Publishing
// this index with configuration avoids repeated group scans during provider selection.
func slowSupplierIndex(c SlowProtectionConfig) map[int64]string {
	index := make(map[int64]string)
	for _, group := range c.SupplierGroups {
		for _, id := range group.ProviderIDs {
			index[id] = group.Name
		}
	}
	return index
}

// Config returns independent supplier slices while retaining immutable scalar settings.
func (s *SlowProtection) Config() SlowProtectionConfig {
	if s == nil {
		return SlowProtectionConfig{Mode: "off"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneSlowConfig(s.config)
}

// cloneSlowConfig detaches nested membership slices for administrative readers and writers.
func cloneSlowConfig(c SlowProtectionConfig) SlowProtectionConfig {
	c.SupplierGroups = append([]SupplierFaultGroup{}, c.SupplierGroups...)
	for i := range c.SupplierGroups {
		c.SupplierGroups[i].ProviderIDs = append([]int64(nil), c.SupplierGroups[i].ProviderIDs...)
	}
	return c
}
