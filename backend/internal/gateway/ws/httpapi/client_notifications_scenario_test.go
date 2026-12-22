package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/session/testkit"
	gatewayws "github.com/TokenFlux/TokenRouter/internal/gateway/ws"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// client_notifications_scenario_test.go drives real downstream WebSockets
// through pooled, dedicated, and HTTP bridge execution. Scripted local
// upstreams capture both initial notifications and subsequent response.create
// frames; no external provider or model invocation is used.

// TestClientNotifications_ConsecutiveTransportTurns verifies client context
// events before upstream serialization in every WS execution mode.
// Standalone events each start a session without tool-call history, and a second
// frame omits model while continuing the first response. Ordinary paired tool
// history and complete notification metadata remain available in mixed turns.
func TestClientNotifications_ConsecutiveTransportTurns(t *testing.T) {
	// Distinct document updates make the bridge append new context when it
	// reconstructs history, since a repeated prefix represents already submitted input.
	latexDocument := strings.Replace(wsNotificationEvent, "goal_objective", "latex_document", 1)
	updatedLatexDocument := strings.NewReplacer(
		"fco_00000000000000000000000000000000", "fco_00000000000000000000000000000001",
		"Receipt GOAL-fixture", "Updated document",
	).Replace(latexDocument)
	for _, notices := range []struct {
		name   string // notification sequence scenario
		first  string // complete initial event record
		second string // complete continuation event record
		mixed  bool   // initial frame includes ordinary paired tool history
	}{
		{
			name:   "automation and goal",
			first:  strings.ReplaceAll(strings.ReplaceAll(wsNotificationEvent, `"agent"`, `"codex_app"`), `"goal_objective"`, `"automation_update"`),
			second: wsNotificationEvent,
			mixed:  true,
		},
		{
			name:   "opened page then selection",
			first:  strings.Replace(wsNotificationEvent, "goal_objective", "codex_apps_open_page", 1),
			second: strings.Replace(wsNotificationEvent, "goal_objective", "codex_apps_selected_page_part_1_of_1", 1),
		},
		{
			name:   "selection then opened page",
			first:  strings.Replace(wsNotificationEvent, "goal_objective", "codex_apps_selected_page_part_1_of_1", 1),
			second: strings.Replace(wsNotificationEvent, "goal_objective", "codex_apps_open_page", 1),
		},
		{
			name:   "browser tabs then IDE context",
			first:  strings.Replace(wsNotificationEvent, "goal_objective", "browser_tabs", 1),
			second: strings.Replace(wsNotificationEvent, "goal_objective", "ide_context", 1),
		},
		{
			name:   "IDE context then browser tabs with tool history",
			first:  strings.Replace(wsNotificationEvent, "goal_objective", "ide_context", 1),
			second: strings.Replace(wsNotificationEvent, "goal_objective", "browser_tabs", 1),
			mixed:  true,
		},
		{
			name:   "LaTeX document on consecutive turns",
			first:  latexDocument,
			second: updatedLatexDocument,
		},
		{
			name:   "LaTeX document with tool history",
			first:  latexDocument,
			second: updatedLatexDocument,
			mixed:  true,
		},
	} {
		for _, scenario := range []string{"pooled", "per_session", "http_bridge", "pooled_oauth", "per_session_oauth"} {
			t.Run(notices.name+"/"+scenario, func(t *testing.T) {
				mode := strings.TrimSuffix(scenario, "_oauth")
				options := passthroughLifecycleConfig()
				options.WS.ReadTimeoutSeconds = 3
				options.WS.IngressInterTurnIdleTimeoutSeconds = 3
				options.Output.OpenAIFirstOutputTimeoutSeconds = 3
				options.Pool.MaxConnsPerProvider = 1
				options.Pool.MaxIdlePerProvider = 1
				options.Pool.QueueLimitPerConn = 8
				provider := passthroughLifecycleProvider()
				provider.Record.Extra = map[string]any{"responses_websockets_v2_enabled": true}
				if strings.HasSuffix(scenario, "_oauth") {
					provider.Record.Type = capability.ProviderTypeOAuth
					provider.Record.Credentials = map[string]any{"access_token": "oauth-token"}
				}
				completion := []string{
					`{"type":"response.completed","response":{"id":"resp_notification_1","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`,
					`{"type":"response.completed","response":{"id":"resp_notification_2","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`,
				}
				upstreamHTTP := &auxiliaryHTTPRecorder{}
				upstreamWS := &openAIWSCaptureConn{events: [][]byte{[]byte(completion[0]), []byte(completion[1])}}
				dedicated := newStagedPassthroughConn()
				inputs := wsFixtureInputs{options: options, transport: upstreamHTTP, cache: &testkit.StickyCache{}, corrector: openai.NewCodexToolCorrector()}
				switch mode {
				case "pooled":
					pool := newOpenAIWSConnPool(options)
					pool.SetClientDialerForTest(&openAIWSCaptureDialer{conn: upstreamWS})
					inputs.pool = pool
				case "per_session":
					provider.Record.Extra = map[string]any{"responses_ws_connection_mode": "per_session"}
					inputs.dialer = &stagedPassthroughDialer{conn: dedicated}
				case "http_bridge":
					provider.Record.Extra = map[string]any{"openai_apikey_responses_websockets_v2_mode": "http_bridge"}
					for _, event := range completion {
						upstreamHTTP.responses = append(upstreamHTTP.responses, &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
							Body:       io.NopCloser(strings.NewReader("data: " + event + "\n\ndata: [DONE]\n\n")),
						})
					}
				}
				svc := newWSFixture(inputs)
				svc.CodexClientNotifications = true
				controlCtx, cancelControl := context.WithCancel(context.Background())
				defer cancelControl()
				server, serverErr := startPassthroughLifecycleServerWithHooks(t, controlCtx, svc, provider, func(c *gin.Context) *gatewayws.OpenAIIngressHooks {
					authctx.SetAuthenticatedPrincipal(c, identity.Principal{UserID: 8, CredentialKind: "api_key"})
					return nil
				})
				defer server.Close()
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
				cancel()
				require.NoError(t, err)
				defer func() { _ = client.CloseNow() }()

				firstInput := notices.first
				firstNoticeIndex := 0
				if notices.mixed {
					firstInput = `{"role":"user","content":"Continue the task"},` + notices.first + `,{"type":"function_call","id":"fc_real","call_id":"call_real","name":"fixture_tool","arguments":"{}"},{"type":"function_call_output","call_id":"call_real","output":"tool-result"}`
					firstNoticeIndex = 1
				}
				frames := []string{
					`{"type":"response.create","model":"gpt-5.1","input":[` + firstInput + `]}`,
					`{"type":"response.create","previous_response_id":"resp_notification_1","input":[` + notices.second + `]}`,
				}
				var captured [][]byte
				for turn, frame := range frames {
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					err = client.Write(ctx, coderws.MessageText, []byte(frame))
					cancel()
					require.NoError(t, err)
					if mode == "per_session" {
						captured = append(captured, requirePassthroughUpstreamWrite(t, dedicated, 3*time.Second))
						dedicated.Send(completion[turn])
					}
					event, readErr := readPassthroughLifecycleFrame(t, client, 3*time.Second)
					require.NoError(t, readErr)
					require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String())
				}
				_ = client.Close(coderws.StatusNormalClosure, "done")
				select {
				case err := <-serverErr:
					if err != nil {
						require.Contains(t, err.Error(), "StatusNormalClosure")
					}
				case <-time.After(3 * time.Second):
					t.Fatal("notification scenario session did not exit")
				}

				// Inspect shared captures after the handler exits to avoid racing the
				// scripted transport's request-recording writes.
				switch mode {
				case "pooled":
					for _, request := range upstreamWS.writes {
						body, marshalErr := json.Marshal(request)
						require.NoError(t, marshalErr)
						captured = append(captured, body)
					}
				case "http_bridge":
					captured = upstreamHTTP.bodies
				}
				require.Len(t, captured, 2)
				firstCapturedInput := gjson.GetBytes(captured[0], "input").Array()
				if notices.mixed {
					require.Len(t, firstCapturedInput, 4)
					require.Equal(t, "call_real", firstCapturedInput[3].Get("call_id").String())
					require.Equal(t, "tool-result", firstCapturedInput[3].Get("output").String())
				} else {
					require.Len(t, firstCapturedInput, 1)
				}
				require.Equal(t, "assistant", firstCapturedInput[firstNoticeIndex].Get("role").String())
				require.Contains(t, firstCapturedInput[firstNoticeIndex].Get("content").String(), notices.first)
				secondInput := gjson.GetBytes(captured[1], "input").Array()
				require.NotEmpty(t, secondInput)
				lastItem := secondInput[len(secondInput)-1]
				require.Equal(t, "assistant", lastItem.Get("role").String())
				require.Contains(t, lastItem.Get("content").String(), notices.second)
				if mode == "http_bridge" {
					// The existing HTTP bridge reconstructs full history and removes
					// the WS continuation anchor before issuing its stateless request.
					require.Len(t, secondInput, len(firstCapturedInput)+1)
					require.False(t, gjson.GetBytes(captured[1], "previous_response_id").Exists())
				} else {
					require.Equal(t, "resp_notification_1", gjson.GetBytes(captured[1], "previous_response_id").String())
				}
				require.Equal(t, "gpt-5.1", gjson.GetBytes(captured[1], "model").String())
			})
		}
	}
}

// TestClientNotifications_LegacyRuntimeLimit refreshes a dedicated session
// with an old message limit. The next expanded turn must reach the upstream.
func TestClientNotifications_LegacyRuntimeLimit(t *testing.T) {
	options := passthroughLifecycleConfig()
	upstream := newStagedPassthroughConn()
	svc := newPassthroughLifecycleService(options, upstream)
	svc.CodexClientNotifications = true
	parameters := gatewayws.DefaultParameters()
	parameters.ReadTimeoutSeconds = 3
	parameters.WriteTimeoutSeconds = 3
	svc.Runtime = gatewayws.NewRuntime(parameters, nil, nil)
	controlCtx, cancelControl := context.WithCancel(context.Background())
	defer cancelControl()
	server, serverErr := startPassthroughLifecycleServerWithHooks(t, controlCtx, svc, passthroughLifecycleProvider(), func(c *gin.Context) *gatewayws.OpenAIIngressHooks {
		authctx.SetAuthenticatedPrincipal(c, identity.Principal{UserID: 8, CredentialKind: "api_key"})
		return nil
	})
	defer server.Close()
	client := dialPassthroughLifecycleClient(t, server)
	defer func() { _ = client.CloseNow() }()
	requirePassthroughUpstreamWrite(t, upstream, 15*time.Second)
	upstream.Send(`{"type":"response.completed","response":{"id":"resp_limit_1","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`)
	_, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
	require.NoError(t, err)
	frame := []byte(`{"type":"response.create","previous_response_id":"resp_limit_1","input":[` + wsNotificationEvent + `]}`)
	converted, err := svc.NormalizeClientNotifications(notificationWSContext(&identity.Principal{UserID: 8, CredentialKind: "api_key"}), frame)
	require.NoError(t, err)
	require.Greater(t, len(converted), len(frame))
	require.NoError(t, svc.Runtime.Publish(fmt.Sprintf(`{"client_read_limit_bytes":%d}`, len(converted)-1)))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	err = client.Write(ctx, coderws.MessageText, frame)
	cancel()
	require.NoError(t, err)
	forwarded := requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
	require.Contains(t, gjson.GetBytes(forwarded, "input.0.content").String(), "Receipt GOAL-fixture")
	upstream.Send(`{"type":"response.completed","response":{"id":"resp_limit_2","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`)
	_, err = readPassthroughLifecycleFrame(t, client, 3*time.Second)
	require.NoError(t, err)
	require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
	select {
	case err := <-serverErr:
		if err != nil {
			require.Contains(t, err.Error(), "StatusNormalClosure")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("dedicated session did not close")
	}
}
