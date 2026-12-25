package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/server/adminapi"
	response "github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// slow_protection.go exposes the single global provider-list policy and bounded
// health diagnostics through the existing administrator router. A batch eligibility
// read removes disabled providers from health and supplier evidence before display;
// request dispatch continues to use its independent current scheduling checks.

// SlowProtectionSnapshot combines current policy with bounded health and transition evidence.
type SlowProtectionSnapshot struct {
	Config scheduler.SlowProtectionConfig `json:"config"` // current global runtime configuration
	Health []scheduler.SlowHealth         `json:"health"` // enabled comparable upstream observations
	Events []scheduler.SlowEvent          `json:"events"` // bounded recent protection transitions
}

// SetSlowProtection binds shared policy and a batch current-eligibility reader at assembly.
// Assembly calls this before registering routes. The reader must reject read failures
// instead of presenting stale providers as eligible for scoring or correlated protection.
func (h *DiagnosticsHandler) SetSlowProtection(service *scheduler.SlowProtection, eligible func(context.Context, []int64) (map[int64]bool, error)) {
	h.protection = service
	h.eligible = eligible
}

// GetSlowProtection returns global configuration and optionally bounded administrator diagnostics.
// Ordinary provider-list loads request configuration only. Health reads prune manually
// disabled records before taking the final snapshot; failed eligibility reads return errors.
func (h *DiagnosticsHandler) GetSlowProtection(c *gin.Context) {
	if h.protection == nil {
		response.Error(c, http.StatusServiceUnavailable, "Slow protection unavailable")
		return
	}
	out := SlowProtectionSnapshot{Config: h.protection.Config(), Health: []scheduler.SlowHealth{}, Events: []scheduler.SlowEvent{}}
	if c.Query("health") == "true" {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()
		health, events := h.protection.Snapshot()
		ids := []int64{}
		seen := map[int64]bool{}
		for _, value := range health {
			if !seen[value.Cohort.ProviderID] {
				ids = append(ids, value.Cohort.ProviderID)
				seen[value.Cohort.ProviderID] = true
			}
		}
		for _, value := range events {
			if value.Cohort.ProviderID > 0 && !seen[value.Cohort.ProviderID] {
				ids = append(ids, value.Cohort.ProviderID)
				seen[value.Cohort.ProviderID] = true
			}
		}
		if h.eligible == nil {
			response.Error(c, http.StatusServiceUnavailable, "Provider eligibility unavailable")
			return
		}
		eligible, err := h.eligible(ctx, ids)
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		for _, id := range ids {
			if !eligible[id] {
				h.protection.Forget(id)
			}
		}
		health, events = h.protection.Snapshot()
		for _, value := range health {
			if eligible[value.Cohort.ProviderID] {
				out.Health = append(out.Health, value)
			}
		}
		for _, value := range events {
			if value.Cohort.ProviderID == 0 || eligible[value.Cohort.ProviderID] {
				out.Events = append(out.Events, value)
			}
		}
	}
	response.Success(c, out)
}

// UpdateSlowProtection validates a bounded configuration object and commits it atomically.
// Automatic mode requires explicit calibration. Persistence failures leave the active
// configuration untouched; the endpoint never edits provider switches or priorities.
func (h *DiagnosticsHandler) UpdateSlowProtection(c *gin.Context) {
	if h.protection == nil {
		response.Error(c, http.StatusServiceUnavailable, "Slow protection unavailable")
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10))
	decoder.DisallowUnknownFields()
	var config scheduler.SlowProtectionConfig
	if err := decoder.Decode(&config); err != nil {
		response.BadRequest(c, "Invalid slow protection configuration")
		return
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		response.BadRequest(c, "Expected one configuration object")
		return
	}
	if err := config.Validate(); err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	if err := h.protection.Save(c.Request.Context(), config); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, h.protection.Config())
}

// registerSlowProtection mounts global routes on the already protected provider router.
func registerSlowProtection(group *gin.RouterGroup, h *DiagnosticsHandler) {
	adminapi.Register(group, ManagementOperations["providers.slow_protection.get"], h.GetSlowProtection)
	adminapi.Register(group, ManagementOperations["providers.slow_protection.update"], h.UpdateSlowProtection)
}
