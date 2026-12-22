package httpapi

import (
	"bytes"
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayws "github.com/TokenFlux/TokenRouter/internal/gateway/ws"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// responses_ws_first_message_scenario_test.go exercises first-frame handling in
// responses_ws_handler.go through a real WebSocket connection. Fragmented frames
// and missing messages distinguish the opening deadline from ingress validation
// without invoking provider selection or upstream generation.

// firstMessageBackend stops the fixture immediately after validated ingress.
// These tests never invoke an upstream, provider selection, or billing.
type firstMessageBackend struct{}

func (firstMessageBackend) Access(*gin.Context) (*gatewayws.EntryKey, bool) {
	return &gatewayws.EntryKey{ID: 1, UserID: 1}, true
}
func (firstMessageBackend) Transport(*gin.Context) {}
func (firstMessageBackend) Error(c *gin.Context, status int, kind, message string) {
	c.JSON(status, gin.H{"error": gin.H{"type": kind, "message": message}})
}
func (firstMessageBackend) Dependencies(*gin.Context, *zap.Logger) bool { return true }
func (firstMessageBackend) SummarizeRead(error) (string, string)        { return "-", "-" }
func (firstMessageBackend) Entry(*gin.Context, ResponsesWSCall) gatewayws.EntryPorts {
	panic("fixture must stop before upstream entry")
}

// TestResponsesWSFirstMessage_LateFragmentReachesValidation sends the opening message
// in fragments that cross the initial waiting deadline. A frame already being
// read must reach validation under its payload deadline without premature closure.
func TestResponsesWSFirstMessage_LateFragmentReachesValidation(t *testing.T) {
	checkFirstMessage(t, 128<<10, 600*time.Millisecond, 400*time.Millisecond)
}

// TestResponsesWSFirstMessage_LargePayload sends an actual WebSocket message
// beyond the old read limit and checks byte-for-byte delivery to admission.
func TestResponsesWSFirstMessage_LargePayload(t *testing.T) {
	checkFirstMessage(t, 64<<20, 30*time.Second, 0)
}

// checkFirstMessage splits a real message across writes and stops at validation
// so no upstream connection or provider credentials are involved.
func checkFirstMessage(t *testing.T, inputBytes int, timeout, delay time.Duration) {
	t.Helper()
	core, _ := observer.New(zap.DebugLevel)
	received := make(chan []byte, 1)
	handler := NewResponsesWSHandler(ResponsesWSOptions{
		FirstMessageTimeout: timeout,
		NormalizeClientNotifications: func(_ *gin.Context, payload []byte) ([]byte, error) {
			received <- payload
			return nil, gatewayhttp.NewOpenAIWSClientCloseError(coderws.StatusNormalClosure, "fixture payload accepted", nil)
		},
	}, firstMessageBackend{}, gatewayhttp.NewConcurrencyHelper(scheduler.NewConcurrencyService(nil), "", 0))
	router := gin.New()
	router.GET("/v1/responses", func(c *gin.Context) {
		c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 1})
		c.Request = c.Request.WithContext(logging.IntoContext(c.Request.Context(), zap.New(core)))
		handler.ResponsesWebSocket(c)
	})
	server := httptest.NewServer(router)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), timeout+3*time.Second)
	defer cancel()
	client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", nil)
	require.NoError(t, err)
	defer func() { _ = client.CloseNow() }()
	payload := []byte(`{"type":"response.create","model":"test-model","input":"` + strings.Repeat("x", inputBytes) + `"}`)
	time.Sleep(delay)
	writer, err := client.Writer(ctx, coderws.MessageText)
	require.NoError(t, err)
	_, err = writer.Write(payload[:len(payload)/2])
	require.NoError(t, err)
	time.Sleep(delay)
	_, err = writer.Write(payload[len(payload)/2:])
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	_, _, err = client.Read(ctx)
	require.Equal(t, coderws.StatusNormalClosure, coderws.CloseStatus(err))
	select {
	case got := <-received:
		require.True(t, bytes.Equal(payload, got))
	case <-ctx.Done():
		t.Fatal("valid fragmented first message never reached ingress validation")
	}
}
