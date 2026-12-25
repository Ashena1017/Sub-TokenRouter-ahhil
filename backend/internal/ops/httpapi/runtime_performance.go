package httpapi

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	response "github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// runtime_performance.go exposes process-local runtime samples and bounded
// historical series through the administrator Ops router. The shared monitoring
// gate applies before any historical read, and live polling avoids a database
// query when the client omits the history parameter.

// GetRuntimePerformance serves live metrics and optional history to protected
// administrator callers. History uses one of the fixed supported ranges;
// process metrics do not accept provider, model or user dimensions.
func (handler *OpsHandler) GetRuntimePerformance(ctx *gin.Context) {
	if handler.opsService == nil {
		response.Error(ctx, http.StatusServiceUnavailable, "Ops service not available")
		return
	}
	ranges := map[string]time.Duration{
		"1h":  time.Hour,
		"6h":  6 * time.Hour,
		"24h": 24 * time.Hour,
		"7d":  7 * 24 * time.Hour,
		"30d": 30 * 24 * time.Hour,
	}
	duration, ok := ranges[ctx.DefaultQuery("time_range", "6h")]
	if !ok {
		response.BadRequest(ctx, "Invalid runtime time range")
		return
	}
	end := time.Now().UTC()
	result, err := handler.opsService.GetRuntimePerformance(ctx.Request.Context(), end.Add(-duration), end, ctx.Query("history") == "true")
	if err != nil {
		response.ErrorFrom(ctx, err)
		return
	}
	response.Success(ctx, result)
}
