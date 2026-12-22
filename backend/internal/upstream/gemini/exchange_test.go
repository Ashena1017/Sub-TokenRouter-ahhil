package gemini

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// A signature fix can change the body once. A second rejection is terminal.
func TestExchangeSignatureRepairOnce(t *testing.T) {
	options := exchangeTestOptions()
	options.Platform = "gemini"
	options.ProviderID = 42
	options.ProviderName = "gemini-fixture"

	var notices []ExchangeNotice
	options.Observe = func(n ExchangeNotice) { notices = append(notices, n) }

	calls := 0
	repairs := 0
	options.RepairToolReplay = func() bool {
		repairs++
		return true
	}
	options.Do = func(*http.Request) (*http.Response, error) {
		calls++
		if calls <= 2 {
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"X-Goog-Request-Id": {"sig-req-1"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Invalid thought_signature"}}`)),
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{}`)),
		}, nil
	}

	res, err := exchange(context.Background(), options)
	require.NoError(t, err)
	require.NotNil(t, res.Response)
	defer func() {
		require.NoError(t, res.Response.Body.Close())
	}()

	require.Equal(t, 2, calls)
	require.Equal(t, 1, repairs)
	require.Equal(t, http.StatusBadRequest, res.Response.StatusCode)
	bodyBytes, readErr := io.ReadAll(res.Response.Body)
	require.NoError(t, readErr)
	require.Contains(t, string(bodyBytes), "Invalid thought_signature")
	require.Len(t, notices, 1)
	require.Equal(t, "signature_error", notices[0].Kind)
	require.Equal(t, "sig-req-1", notices[0].UpstreamRequestID)
}

// TestExchangeConverted_ExternalPolicyStopsBeforeSignatureRepair models an
// upstream provider whose CheckPolicy matches an HTTP 400 response. The
// exchange must stop immediately and return the policy-rebuilt response without
// invoking RepairToolReplay.
func TestExchangeConverted_ExternalPolicyStopsBeforeSignatureRepair(t *testing.T) {
	options := exchangeTestOptions()
	repaired := false
	options.RepairToolReplay = func() bool {
		repaired = true
		return true
	}
	options.CheckPolicy = func(_ context.Context, resp *http.Response) (bool, *http.Response) {
		_ = resp.Body.Close()
		rebuilt := &http.Response{
			StatusCode: resp.StatusCode,
			Header:     http.Header{"X-Policy": {"matched"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rebuilt"}}`)),
		}
		return true, rebuilt
	}
	options.Do = func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"thought_signature invalid"}}`)),
		}, nil
	}

	res, err := exchange(context.Background(), options)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, res.Response.Body.Close())
	}()
	require.False(t, repaired)
	require.Equal(t, "matched", res.Response.Header.Get("X-Policy"))
}

// A failure returns directly to the shared budget, including transport
// timeouts that leave the downstream context alive.
func TestExchangeNoOrdinaryReplay(t *testing.T) {
	for _, status := range []int{0, 403, 429, 500, 502, 503, 504, 529} {
		options := exchangeTestOptions()
		calls := 0
		options.Do = func(*http.Request) (*http.Response, error) {
			calls++
			if status == 0 {
				return nil, context.DeadlineExceeded
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("upstream"))}, nil
		}
		result, err := exchange(t.Context(), options)
		require.Equal(t, 1, calls)
		if status == 0 {
			require.Error(t, err)
			continue
		}
		require.NoError(t, err)
		require.Equal(t, status, result.Response.StatusCode)
		require.NoError(t, result.Response.Body.Close())
	}
}

// TestExchangeCancellation cancels the caller during preparation and dispatch.
// A canceled exchange releases any body it still owns and stops before
// reporting a provider failure or handing a response to the caller.
func TestExchangeCancellation(t *testing.T) {
	t.Run("already canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		options := exchangeTestOptions()
		options.Build = func(context.Context) (*http.Request, string, error) {
			t.Fatal("canceled request reached Build")
			return nil, "", nil
		}
		_, err := exchange(ctx, options)
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("canceled during build", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var closes atomic.Int32
		options := exchangeTestOptions()
		options.Build = func(ctx context.Context) (*http.Request, string, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://fixture.invalid/", nil)
			require.NoError(t, err)
			req.Body = &executeBody{ReadCloser: io.NopCloser(strings.NewReader("fixture")), closes: &closes}
			cancel()
			return req, "", nil
		}
		options.Do = func(*http.Request) (*http.Response, error) {
			t.Fatal("canceled build reached Do")
			return nil, nil
		}
		_, err := exchange(ctx, options)
		require.ErrorIs(t, err, context.Canceled)
		require.EqualValues(t, 1, closes.Load())
	})
	t.Run("response arrives with cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var closes atomic.Int32
		options := exchangeTestOptions()
		options.Do = func(*http.Request) (*http.Response, error) {
			cancel()
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: &executeBody{ReadCloser: io.NopCloser(strings.NewReader("fixture")), closes: &closes}}, nil
		}
		_, err := exchange(ctx, options)
		require.ErrorIs(t, err, context.Canceled)
		require.EqualValues(t, 1, closes.Load())
	})
	for _, cancelParent := range []bool{false, true} {
		t.Run(fmt.Sprintf("transport cancellation parent=%t", cancelParent), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			options := exchangeTestOptions()
			calls := 0
			options.Do = func(*http.Request) (*http.Response, error) {
				calls++
				if cancelParent {
					cancel()
				}
				return nil, fmt.Errorf("transport: %w", context.Canceled)
			}
			options.Observe = func(ExchangeNotice) { t.Error("cancellation was recorded as an upstream failure") }
			_, err := exchange(ctx, options)
			require.ErrorIs(t, err, context.Canceled)
			require.Equal(t, 1, calls)
		})
	}
	t.Run("parent deadline during transport", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			options := exchangeTestOptions()
			calls := 0
			options.Do = func(*http.Request) (*http.Response, error) {
				calls++
				// The simulated transport blocks on the request deadline so the exchange
				// receives the same timeout identity as a context-aware HTTP client.
				<-ctx.Done()
				return nil, fmt.Errorf("transport: %w", ctx.Err())
			}
			_, err := exchange(ctx, options)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.Equal(t, 1, calls)
		})
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	options := exchangeTestOptions()
	options.Do = func(*http.Request) (*http.Response, error) {
		cancel()
		return nil, io.ErrUnexpectedEOF
	}
	_, err := exchange(ctx, options)
	require.ErrorIs(t, err, context.Canceled)
}
