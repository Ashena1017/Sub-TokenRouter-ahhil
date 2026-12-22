package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
)

// TestRequestResourcesReleaseAndPromotion exhausts the huge-body allowance.
// Failed promotions must retain their previous charge, and repeated cleanup must return every reserved resource exactly once.
func TestRequestResourcesReleaseAndPromotion(t *testing.T) {
	resources := NewRequestResources(RequestResourceOptions{MaxConcurrent: 2, MaxPerTenant: 2, WorkingSetBytes: 1 << 30, HugeConcurrent: 1})
	first := &resourceLease{owner: resources}
	second := &resourceLease{owner: resources}
	resources.active = 2
	require.NoError(t, first.reserveBody(40<<20))
	require.NoError(t, second.reserveBody(32<<20))
	require.Error(t, second.reserveBody((32<<20)+1))
	require.Equal(t, int64(72<<20)*3, resources.bytes)
	first.close()
	first.close()
	require.NoError(t, second.reserveBody(40<<20))
	second.close()
	require.Zero(t, resources.bytes)
	require.Zero(t, resources.active)
	require.Zero(t, resources.huge)
}

// TestRequestResourcesSharedWorkingSet holds enough concurrent leases to pass
// both former large-body thresholds without allocating their payloads. Only
// growth beyond the shared allowance fails, leaving the prior charges intact.
func TestRequestResourcesSharedWorkingSet(t *testing.T) {
	const bodySize = 9 << 20
	const count = 160
	const budget = count * bodySize * 3
	resources := NewRequestResources(RequestResourceOptions{MaxConcurrent: count, WorkingSetBytes: budget, HugeConcurrent: 1})
	leases := make([]resourceLease, count)
	resources.active = count
	for index := range leases {
		leases[index].owner = resources
		require.NoError(t, leases[index].reserveBody(bodySize))
	}
	require.Error(t, leases[0].reserveBody(bodySize+1))
	require.EqualValues(t, budget, resources.bytes)
	leases[1].close()
	require.NoError(t, leases[0].reserveBody(bodySize+1))
	for index := range leases {
		leases[index].close()
	}
	require.Zero(t, resources.bytes)
	require.Zero(t, resources.active)
}

// TestRequestResourcesLargeJSONReaders passes a real large object through both
// decoding paths. Each read records decoded bytes and reserves its working set
// without waiting for or reporting a separate parsing slot.
func TestRequestResourcesLargeJSONReaders(t *testing.T) {
	payload := `{"input":"` + strings.Repeat("x", 8<<20) + `"}`
	for _, lenient := range []bool{false, true} {
		resources := NewRequestResources(RequestResourceOptions{MaxConcurrent: 1, MaxPerTenant: 1, WorkingSetBytes: 1 << 30, HugeConcurrent: 1})
		resources.active = 1
		lease := &resourceLease{owner: resources}
		ctx, stages := timing.WithStages(t.Context(), time.Now(), nil)
		ctx = context.WithValue(ctx, resourceContextKey{}, lease)
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/request", strings.NewReader(payload))
		var body []byte
		var err error
		if lenient {
			body, err = ReadLenientJSONRequestBodyWithPrealloc(request, 32<<20)
		} else {
			body, err = ReadRequestBodyWithPrealloc(request)
		}
		require.NoError(t, err)
		require.True(t, string(body) == payload)
		require.EqualValues(t, 3*len(payload), resources.bytes)
		snapshot := stages.Snapshot()
		require.EqualValues(t, len(payload), snapshot["request_decoded_bytes"])
		require.NotContains(t, snapshot, "body_parse_queue")
		lease.close()
		require.Zero(t, resources.bytes)
	}
}

// TestRequestResourcesCancelledBodyReaders supplies a cancelled request to
// both JSON readers. Neither may return an otherwise valid body for parsing.
func TestRequestResourcesCancelledBodyReaders(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, lenient := range []bool{false, true} {
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/request", strings.NewReader(`{"model":"test"}`))
		var err error
		if lenient {
			_, err = ReadLenientJSONRequestBodyWithPrealloc(request, 1<<20)
		} else {
			_, err = ReadRequestBodyWithPrealloc(request)
		}
		require.ErrorIs(t, err, context.Canceled)
	}
}

// TestRequestResourcesHTTPAdmission holds one user's request while another arrives.
// The same user receives a retryable limit response, another user can proceed,
// and completing the held handler returns all process and tenant reservations.
func TestRequestResourcesHTTPAdmission(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := NewRequestResources(RequestResourceOptions{MaxConcurrent: 2, MaxPerTenant: 1, WorkingSetBytes: 1 << 30, HugeConcurrent: 1})
	entered, release := make(chan struct{}), make(chan struct{})
	engine := gin.New()
	engine.Use(r.Middleware, func(c *gin.Context) {
		user := int64(1)
		if c.GetHeader("User") == "other" {
			user = 2
		}
		c.Set("api_key", &apikey.APIKey{UserID: user})
		c.Next()
	}, r.TenantMiddleware)
	engine.POST("/request", func(c *gin.Context) {
		_, err := ReadRequestBodyWithPrealloc(c.Request)
		if abortRequestCapacity(c, err) {
			return
		}
		if c.GetHeader("Hold") == "yes" {
			close(entered)
			<-release
		}
		c.Status(http.StatusNoContent)
	})
	first := httptest.NewRequest(http.MethodPost, "/request", strings.NewReader(`{}`))
	first.Header.Set("Hold", "yes")
	finished := make(chan struct{})
	// Hold one live lease while synchronous requests exercise both tenant paths.
	// Joining the handler makes the final reservation checks independent of scheduling.
	go func() {
		defer close(finished)
		engine.ServeHTTP(httptest.NewRecorder(), first)
	}()
	<-entered
	blocked := httptest.NewRecorder()
	engine.ServeHTTP(blocked, httptest.NewRequest(http.MethodPost, "/request", strings.NewReader(`{}`)))
	require.Equal(t, http.StatusServiceUnavailable, blocked.Code)
	require.Equal(t, "1", blocked.Header().Get("Retry-After"))
	other := httptest.NewRequest(http.MethodPost, "/request", strings.NewReader(`{}`))
	other.Header.Set("User", "other")
	accepted := httptest.NewRecorder()
	engine.ServeHTTP(accepted, other)
	require.Equal(t, http.StatusNoContent, accepted.Code)
	close(release)
	<-finished
	require.Zero(t, r.active)
	require.Zero(t, r.bytes)
	require.Empty(t, r.tenants)
}
