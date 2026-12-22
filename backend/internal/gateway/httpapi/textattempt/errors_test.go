package textattempt

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// TestOpenAIAttemptBridgesSelectionFailureWithPriorFailoverUsesExhausted
// simulates a same-provider retry that records an upstream 429 failure while
// leaving excludedCount at zero before subsequent selection fails. Responses,
// Chat, and OpenAI Messages attempt bridges must render the retained 429
// failover error instead of initial selection diagnosis.
func TestOpenAIAttemptBridgesSelectionFailureWithPriorFailoverUsesExhausted(t *testing.T) {
	failoverErr := &failover.UpstreamFailoverError{
		StatusCode:   http.StatusTooManyRequests,
		ResponseBody: []byte(`{"error":{"message":"rate limited"}}`),
	}
	last := &failover.AttemptFailure{Cause: failoverErr, Policy: failoverErr.RetryFailure()}
	selectErr := &routing.GroupModelUnsupportedError{RequestedModel: "gpt-5.4", AvailableModels: []string{"gpt-5.4-mini"}}
	gid := int64(9)
	groupID := &gid

	runtime := New(Bindings{})

	t.Run("responses bridge", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		streamStarted := false
		bridge := &textSession{
			bindings:      runtime.bindings,
			c:             c,
			apiKey:        &apikey.APIKey{GroupID: groupID},
			reqModel:      "gpt-5.4",
			streamStarted: &streamStarted,
			reqLog:        zap.NewNop(),
		}
		bridge.SelectionFailure(scheduler.ErrNoAvailableProviders, 0, last)
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.False(t, gatewayhttp.HasOpsClientBusinessLimited(c))
	})

	t.Run("chat bridge", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		streamStarted := false
		bridge := &textSession{
			source:        wire.ProtocolOpenAIChatCompletions,
			bindings:      runtime.bindings,
			c:             c,
			apiKey:        &apikey.APIKey{GroupID: groupID},
			reqModel:      "gpt-5.4",
			streamStarted: &streamStarted,
			reqLog:        zap.NewNop(),
		}
		bridge.SelectionFailure(selectErr, 0, last)
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.False(t, gatewayhttp.HasOpsClientBusinessLimited(c))
	})

	t.Run("openai messages bridge", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		streamStarted := false
		bridge := &textSession{
			source:        wire.ProtocolAnthropicMessages,
			bindings:      runtime.bindings,
			c:             c,
			apiKey:        &apikey.APIKey{GroupID: groupID},
			reqModel:      "gpt-5.4",
			streamStarted: &streamStarted,
			reqLog:        zap.NewNop(),
		}
		bridge.SelectionFailure(selectErr, 0, last)
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.False(t, gatewayhttp.HasOpsClientBusinessLimited(c))
	})
}

// TestOtherFailureCanceledSkipsProviderFeedback ends requests before or after
// downstream commitment. Each text protocol returns before invoking any bound
// provider feedback, warning, or fallback dependency, preserving the selected
// wire status and emitting one informational cancellation observation.
func TestOtherFailureCanceledSkipsProviderFeedback(t *testing.T) {
	for _, protocol := range []string{"chat", "responses", "messages"} {
		for _, committed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%t", protocol, committed), func(t *testing.T) {
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
				if committed {
					c.Status(http.StatusOK)
					_, err := c.Writer.WriteString(": connected\n\n")
					require.NoError(t, err)
				}
				core, logs := observer.New(zap.InfoLevel)
				base := textSession{
					source: map[string]wire.ProtocolID{"chat": wire.ProtocolOpenAIChatCompletions, "messages": wire.ProtocolAnthropicMessages, "responses": wire.ProtocolOpenAIResponses}[protocol],
					c:      c, reqLog: zap.New(core), streamStarted: &committed,
					provider: &gatewayprovider.ExecutionProvider{Record: providercore.Record{ID: 31}},
				}
				cancel()
				// Unbound execution callbacks fail if cancellation reaches provider
				// feedback or output, so successful return proves those side effects were bypassed.
				require.NotPanics(t, func() {
					err := fmt.Errorf("stream read error: %w", context.Canceled)
					base.OtherFailure(err)
				})
				wantStatus := gatewayhttp.StatusClientClosedRequest
				if committed {
					wantStatus = http.StatusOK
				}
				assert.Equal(t, wantStatus, c.Writer.Status())
				assert.NotContains(t, recorder.Body.String(), "error")
				require.Len(t, logs.All(), 1)
				assert.Equal(t, zap.InfoLevel, logs.All()[0].Level)
				assert.Contains(t, logs.All()[0].Message, "client_disconnected")
			})
		}
	}
}
