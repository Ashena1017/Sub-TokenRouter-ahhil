package textattempt

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// forward.go manages a single exchange and separates HTTP commitment from actual output.
// A selected provider owns capacity until its synchronous executor returns. Local
// admission can refuse a physical request before transport runs, while later failures
// retain the existing commitment checks that decide whether provider switching is safe.
// Provider feedback, observed usage, and client response state remain separate inputs
// to the conversation outcome, including responses interrupted after partial delivery.
//
// The attempt observer is attached to the request context during execution and retired
// afterward. Execution can add protocol and pricing evidence to descendant contexts;
// keeping those descendants preserves completion accounting while clearing callbacks
// releases the live dispatch closure. Capacity is released before recovery selection,
// and copied failure evidence cannot change when the next provider starts.

// Forward retires provider capacity before recovery, feedback and capture.
// Call after selection and preparation on the request's execution goroutine. Admission
// rejection releases the selected capacity before returning an existing failover
// classification, and ordinary forwarding releases it after the executor returns.
//
// Health completion uses the original error before local dispatch refusals are mapped
// to client busy responses. Request context descendants remain available to usage
// capture, while callback retirement prevents future transport lookups from retaining
// this session. HTTP heartbeat commitment alone does not establish useful output;
// the conversation coordinator still decides replay eligibility from the returned state.
func (b *textSession) Forward() conversation.Outcome {
	b.result = nil
	b.nativeClientDisconnect = false
	b.cyberPolicyHandled = false
	if b.forwardBody == nil {
		b.forwardBody = b.body
	}
	if !b.routingStart.IsZero() {
		gatewayhttp.SetOpsLatencyMs(b.c, gatewayhttp.OpsRoutingLatencyMsKey, time.Since(b.routingStart).Milliseconds())
	}
	started := time.Now()
	b.writerSizeBeforeForward = gatewayhttp.HeartbeatAdjustedWrittenSize(b.c)
	ctx := b.Context()
	if b.repairs != nil {
		ctx = b.repairs.Bind(ctx, b.provider.Record.ID)
	}
	observedContext, slowAttempt, admissionErr := b.observeSlowAttempt(ctx)
	if admissionErr != nil {
		b.Release()
		failure := slowDispatchError(admissionErr)
		if retry, ok := errors.AsType[*failover.UpstreamFailoverError](failure); ok {
			return conversation.Outcome{Err: failure, Failure: &failover.AttemptFailure{Cause: retry, Policy: retry.RetryFailure()}}
		}
		return conversation.Outcome{Err: failure, Stop: true}
	}
	ctx = observedContext
	b.c.Request = b.c.Request.WithContext(ctx)
	// Retire the live gate while preserving execution-added protocol and pricing
	// context values needed by completion; restoring the old request would discard them.
	defer timing.ClearUpstreamObserver(observedContext)
	out := func() conversation.Outcome {
		defer b.Release()
		if b.source == protocol.ProtocolGeminiGenerateContent {
			return b.forwardGemini(ctx)
		}
		return b.forwardConversation(ctx)
	}()
	slowAttempt.Finish(slowUpstreamFailure(ctx, out.Err), ctx.Err() != nil || errors.Is(out.Err, scheduler.ErrSlowProtectionBusy) || errors.Is(out.Err, scheduler.ErrNoAvailableProviders))
	out.Err = slowDispatchError(out.Err)
	if prepErr, local := errors.AsType[*gatewayhttp.TextPreparationError](out.Err); local {
		// Preserve a rejection already written by pricing or a capability gate.
		// The HTTP adapter alone presents unhandled preparation errors.
		if !gatewayhttp.IsResponseCommitted(b.c) && !gatewayhttp.TerminalSSEDelivered(b.c) && !gatewayhttp.HasOpsClientBusinessLimited(b.c) && (!b.c.Writer.Written() || gatewayhttp.CommittedSSE(b.c)) {
			b.writeError(http.StatusInternalServerError, "api_error", "", prepErr.ClientMessage())
		}
		out.Stop = true
	}
	if out.Stop {
		return out
	}
	elapsed := time.Since(started).Milliseconds()
	if upstreamMS, _ := attemptsupport.GetContextInt64(b.c, gatewayhttp.OpsUpstreamLatencyMsKey); upstreamMS > 0 && elapsed > upstreamMS {
		elapsed -= upstreamMS
	}
	gatewayhttp.SetOpsLatencyMs(b.c, gatewayhttp.OpsResponseLatencyMsKey, elapsed)
	outputChanged := gatewayhttp.HeartbeatAdjustedWrittenSize(b.c) != b.writerSizeBeforeForward
	out.Attempt.HTTPCommitted = b.c.Writer.Written()
	out.Attempt.RetryCommitted = outputChanged || gatewayhttp.IsResponseCommitted(b.c)
	if retry, ok := errors.AsType[*failover.UpstreamFailoverError](out.Err); ok {
		snapshot := *retry
		snapshot.Platform = b.provider.Record.Platform
		snapshot.ResponseHeaders = http.Header(retry.ResponseHeaders).Clone()
		snapshot.ResponseBody = bytes.Clone(retry.ResponseBody)
		out.Failure = &failover.AttemptFailure{Cause: &snapshot, Policy: snapshot.RetryFailure()}
		out.FirstOutputRecovery = retry.SafeToFailoverAfterWrite
	}
	return out
}

// forwardConversation applies client constraints before dispatch. Only
// Responses can carry passthrough-dependent encrypted reasoning.
func (b *textSession) forwardConversation(ctx context.Context) conversation.Outcome {
	if b.acquireImage != nil {
		attemptProvider := b.provider
		if resolved, err := gatewaycapture.ProviderForProtocolAttempt(ctx, attemptProvider); err == nil && resolved != nil {
			attemptProvider = resolved
		}
		if attemptProvider != nil && attemptProvider.Route.Operation().IsImage() && !b.acquireImage() {
			return conversation.Outcome{Stop: true, Err: errors.New("image generation concurrency limit exceeded")}
		}
	}
	f := b.bindings.Forward
	in := gatewayhttp.TextExchange{Source: b.source, Body: b.forwardBody, CacheKey: b.promptCacheKey, ClientModel: b.reqModel, Stream: b.reqStream}
	switch b.source {
	case protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIChatCompletions:
		var tls egress.TLSFingerprintRouterMatchResult
		if f.MatchOpenAITLSFingerprintRouterForRequest != nil {
			tls = f.MatchOpenAITLSFingerprintRouterForRequest(b.c, b.provider)
		}
		if f.EnforceOpenAIClientPolicyForRequest != nil {
			if err := f.EnforceOpenAIClientPolicyForRequest(ctx, b.c, b.provider, b.forwardBody, tls); err != nil {
				return conversation.Outcome{Stop: true, Err: err}
			}
		}
		in.TLS = []egress.TLSFingerprintRouterMatchResult{tls}
		if b.source == protocol.ProtocolAnthropicMessages {
			in.MappedModel = b.forwardModel
			gatewayhttp.BindNativeMessageStreamState(b.c, b.streamStarted)
		}
	case protocol.ProtocolOpenAIResponses:
		in.Body = deriveOpenAIForwardAttemptBody(b.reqLog, b.forwardBody, b.provider, &b.passthroughFailoverState)
	}
	result, err := f.Exchange(ctx, b.c, b.provider, in)
	if b.source == protocol.ProtocolAnthropicMessages && gatewayhttp.NativeMessageIntercepted(b.c) {
		return conversation.Outcome{Stop: true}
	}
	return b.observeResult(result, err)
}

// observeResult captures usage independently from the HTTP commit point.
func (b *textSession) observeResult(result *gatewayexecution.Observation, err error) conversation.Outcome {
	b.result = result
	if _, rejected := errors.AsType[*gatewayhttp.TextPreparationError](err); rejected {
		return conversation.Outcome{Stop: true, Err: err}
	}
	if gatewayhttp.GetOpsCyberPolicy(b.c) != nil {
		input := b.body
		if b.sessionHashBody != nil {
			input = b.sessionHashBody
		}
		b.cyberPolicyHandled = b.support().RecordCyberPolicyIfMarked(b.c, b.apiKey, b.provider, b.subscription, b.reqModel, err != nil, input, gatewayhttp.ClientRequestedUsageFields(b.c, b.groupMapping, b.reqModel, ""), b.payloadHash(), b.nativeCompactionV2)
	}
	attempt := observedAttempt(result, err)
	return conversation.Outcome{Attempt: attempt, Err: err, HasResult: result != nil, Images: attempt.ObservedImages > 0, NativePartial: err != nil && result != nil && result.Accounting == protocol.InputDisjoint && attempt.Served}
}
