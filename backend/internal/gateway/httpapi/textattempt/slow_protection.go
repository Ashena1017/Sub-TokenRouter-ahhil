package textattempt

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// slow_protection.go binds a selected text attempt to live health observation and
// physical dispatch budgets. The transport gate runs for internal HTTP repairs as
// well as provider switches. Scalar upstream arrival observations remain independent
// of downstream commitment and billing, which retain their existing owners.
// The request owns its retry budget across provider switches, while each selected
// provider receives an independent observation handle and current scheduling check.
//
// Dispatch checks execute after queued admission and before physical HTTP work,
// including repairs initiated inside protocol adapters. A local refusal is returned
// without reporting an upstream failure. The caller retains execution-added context
// values for completion and clears only the live observer slot when forwarding ends;
// removing the entire descendant context would also remove protocol billing evidence.

// observeSlowAttempt installs current-eligibility checks and optional health observation.
// The caller finishes the returned handle after synchronous forwarding returns and
// retires its observer slot so completion retains protocol evidence without retaining
// the dispatch gate or reusing callbacks belonging to an earlier provider attempt.
// The gate checks both caller cancellation and the provider's current scheduling
// snapshot for each physical dispatch, including internal repairs. The shared request
// budget then applies any calibrated retry limits. Count-token requests still receive
// the scheduling check but do not contribute generation latency observations.
func (b *textSession) observeSlowAttempt(ctx context.Context) (context.Context, *scheduler.SlowAttempt, error) {
	ports := b.bindings.Selection
	var attempt *scheduler.SlowAttempt
	if ports.CheckDispatchScheduling != nil {
		if err := ports.CheckDispatchScheduling(ctx, b.provider); err != nil {
			return ctx, nil, err
		}
	}
	if ports.SlowProtection != nil && !b.isCountTokens() {
		view := requeststate.NewOpenAIRequestViewWithContext(ctx, b.forwardBody)
		cohort := scheduler.NewSlowCohort(b.provider.Record.ID, b.forwardModel, view.ReasoningEffort, len(b.forwardBody))
		var err error
		attempt, err = ports.SlowProtection.Begin(cohort, b.selection != nil && b.selection.AdvancedScheduler)
		if err != nil {
			return ctx, nil, err
		}
	}
	var observe func(string, time.Time)
	if attempt != nil {
		observe = attempt.Observe
	}
	ctx = timing.WithUpstreamObserver(ctx, timing.UpstreamObserver{
		BeforeDispatch: func(call context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if ports.CheckDispatchScheduling != nil {
				if err := ports.CheckDispatchScheduling(call, b.provider); err != nil {
					return err
				}
			}
			return attempt.Dispatch(call, &b.slowBudget)
		},
		Observe: observe,
	})
	return ctx, attempt, nil
}

// slowDispatchError maps local dispatch refusal to an existing retryable busy failure.
// No upstream request was sent by the rejected attempt. Existing commitment and
// cancellation checks still decide whether another provider may safely be attempted.
func slowDispatchError(err error) error {
	if !errors.Is(err, scheduler.ErrSlowProtectionBusy) && !errors.Is(err, scheduler.ErrNoAvailableProviders) {
		return err
	}
	return &failover.UpstreamFailoverError{StatusCode: http.StatusServiceUnavailable, Reason: "slow_protection_busy", ClientStatusCode: http.StatusServiceUnavailable, ClientMessage: "Upstream capacity is temporarily unavailable; retry later"}
}

// slowUpstreamFailure excludes policy rejection and caller cancellation from health scoring.
// Only upstream server failures and timeout evidence contribute failure observations;
// model validation and ordinary client errors retain their existing feedback handling.
func slowUpstreamFailure(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil || errors.Is(err, scheduler.ErrSlowProtectionBusy) || errors.Is(err, scheduler.ErrNoAvailableProviders) {
		return false
	}
	if failure, ok := errors.AsType[*failover.UpstreamFailoverError](err); ok {
		return failure.StatusCode >= 500 && failure.Reason != "slow_protection_busy"
	}
	var timeout interface{ Timeout() bool }
	return errors.As(err, &timeout) && timeout.Timeout()
}
