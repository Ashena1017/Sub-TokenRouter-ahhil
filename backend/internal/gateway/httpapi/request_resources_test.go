package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
)

// request_resources_test.go exercises gateway admission and body reads through
// shared process and tenant counters. Held handlers expose the live count while
// other requests enter and leave, and completed handlers release their slots.

// TestRequestResourcesUnavailable distinguishes a missing or disabled counter
// from a gateway with no traffic. Only the configured gateway reports zero.
func TestRequestResourcesUnavailable(t *testing.T) {
	var absent *RequestResources
	require.Nil(t, absent.ActiveRequests())
	require.Nil(t, NewRequestResources(RequestResourceOptions{}).ActiveRequests())
	require.Equal(t, new(0), NewRequestResources(RequestResourceOptions{MaxConcurrent: 1}).ActiveRequests())
}

// TestRequestResourcesConcurrentLargeBodies holds eleven requests past the
// former size-class and shared working-set thresholds. Replaying one immutable
// payload avoids allocating a separate copy for every active handler. The
// sample taken at capacity must survive the release of every slot.
func TestRequestResourcesConcurrentLargeBodies(t *testing.T) {
	const count = 11
	resources := NewRequestResources(RequestResourceOptions{MaxConcurrent: count, MaxPerTenant: count})
	payload := []byte(`{"input":"` + strings.Repeat("x", 33<<20) + `"}`)
	entered := make(chan bool, count)
	release := make(chan struct{})
	finished := make(chan int, count)
	engine := gin.New()
	engine.Use(resources.Middleware)
	engine.POST("/", func(ctx *gin.Context) {
		body, err := ReadLenientJSONRequestBodyWithPrealloc(ctx.Request, 0)
		entered <- err == nil && len(body) == len(payload)
		<-release
		ctx.Status(http.StatusNoContent)
	})
	for range count {
		go func() {
			request := httptest.NewRequest(http.MethodPost, "/", nil)
			SetRequestBody(request, payload)
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)
			finished <- recorder.Code
		}()
	}
	for range count {
		select {
		case complete := <-entered:
			assert.True(t, complete)
		case status := <-finished:
			close(release)
			t.Fatalf("request rejected before body read: %d", status)
		}
	}
	sample := resources.ActiveRequests()
	close(release)
	for range count {
		require.Equal(t, http.StatusNoContent, <-finished)
	}
	require.Equal(t, new(count), sample)
	require.Equal(t, new(0), resources.ActiveRequests())
}

// TestRequestResourcesLargeJSONReaders checks both decoding paths report the
// complete payload without a parser queue or a body-size admission charge.
func TestRequestResourcesLargeJSONReaders(t *testing.T) {
	payload := `{"input":"` + strings.Repeat("x", 8<<20) + `"}`
	for _, lenient := range []bool{false, true} {
		ctx, stages := timing.WithStages(t.Context(), time.Now(), nil)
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
		snapshot := stages.Snapshot()
		require.EqualValues(t, len(payload), snapshot["request_decoded_bytes"])
		require.NotContains(t, snapshot, "body_parse_queue")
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
// and the held handler counts once until it returns both reservations.
func TestRequestResourcesHTTPAdmission(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := NewRequestResources(RequestResourceOptions{MaxConcurrent: 2, MaxPerTenant: 1})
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
		if err != nil {
			c.Status(http.StatusBadRequest)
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
	assert.Equal(t, new(1), r.ActiveRequests())
	blocked := httptest.NewRecorder()
	engine.ServeHTTP(blocked, httptest.NewRequest(http.MethodPost, "/request", strings.NewReader(`{}`)))
	assert.Equal(t, new(1), r.ActiveRequests())
	require.Equal(t, http.StatusServiceUnavailable, blocked.Code)
	require.Equal(t, "1", blocked.Header().Get("Retry-After"))
	other := httptest.NewRequest(http.MethodPost, "/request", strings.NewReader(`{}`))
	other.Header.Set("User", "other")
	accepted := httptest.NewRecorder()
	engine.ServeHTTP(accepted, other)
	require.Equal(t, http.StatusNoContent, accepted.Code)
	close(release)
	<-finished
	require.Equal(t, new(0), r.ActiveRequests())
	require.Empty(t, r.tenants)
}
