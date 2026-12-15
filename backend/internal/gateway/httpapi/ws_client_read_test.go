package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"

	gatewayws "github.com/TokenFlux/TokenRouter/internal/gateway/ws"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

type firstMessageOutcome struct {
	typ     int
	payload []byte
	stats   gatewayws.FirstMessageReadStats
	err     error
}

// firstMessagePair runs the actual first-message controller over a real socket.
func firstMessagePair(t *testing.T, ctx context.Context, timeout time.Duration, limit int64) (*coderws.Conn, <-chan firstMessageOutcome) {
	t.Helper()
	done := make(chan firstMessageOutcome, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			done <- firstMessageOutcome{err: err}
			return
		}
		defer func() { _ = conn.CloseNow() }()
		conn.SetReadLimit(limit)
		typ, payload, stats, err := gatewayws.ReadClientFirstMessage(ctx, WSClientFrames{Conn: conn}, timeout)
		done <- firstMessageOutcome{typ: typ, payload: payload, stats: stats, err: err}
	}))
	t.Cleanup(server.Close)
	dialCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.CloseNow() })
	return client, done
}

func awaitFirstMessage(t *testing.T, done <-chan firstMessageOutcome) firstMessageOutcome {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-time.After(3 * time.Second):
		t.Fatal("first-message reader did not return after transport closure")
		return firstMessageOutcome{}
	}
}

// A late first fragment must receive a full transfer budget. Previously the
// single timer closed this socket while the second fragment was still in flight.
func TestReadClientFirstMessage_LateFragmentedMessageGetsFullTransferBudget(t *testing.T) {
	const timeout = 600 * time.Millisecond
	client, done := firstMessagePair(t, context.Background(), timeout, 256*1024)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	payload := []byte(`{"type":"response.create","input":"` + strings.Repeat("x", 128*1024) + `"}`)
	time.Sleep(400 * time.Millisecond)
	writer, err := client.Writer(ctx, coderws.MessageText)
	require.NoError(t, err)
	_, err = writer.Write(payload[:len(payload)/2])
	require.NoError(t, err)
	// The large first write flushes a nonfinal data frame. The final frame arrives
	// after the old connection-wide deadline, within the new read-phase budget.
	time.Sleep(400 * time.Millisecond)
	_, err = writer.Write(payload[len(payload)/2:])
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	result := awaitFirstMessage(t, done)
	require.NoError(t, result.err)
	require.Equal(t, int(coderws.MessageText), result.typ)
	require.Equal(t, payload, result.payload)
	require.True(t, result.stats.MessageStarted)
	require.Equal(t, int64(len(payload)), result.stats.ReceivedBytes)
	require.Greater(t, result.stats.WaitDuration+result.stats.ReadDuration, timeout)
}

func TestReadClientFirstMessage_IdlePreconnectionClosesNormally(t *testing.T) {
	client, done := firstMessagePair(t, context.Background(), 40*time.Millisecond, 1024)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, _, err := client.Read(ctx)
	require.Equal(t, coderws.StatusNormalClosure, coderws.CloseStatus(err))
	result := awaitFirstMessage(t, done)
	require.ErrorIs(t, result.err, context.DeadlineExceeded)
	var closed *gatewayws.ClientCloseError
	require.ErrorAs(t, result.err, &closed)
	require.Equal(t, 1000, closed.Status)
	require.False(t, result.stats.MessageStarted)
	require.Zero(t, result.stats.ReceivedBytes)
}

func TestReadClientFirstMessage_IncompletePayloadTimesOutWithProgress(t *testing.T) {
	client, done := firstMessagePair(t, context.Background(), 100*time.Millisecond, 256*1024)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	writer, err := client.Writer(ctx, coderws.MessageBinary)
	require.NoError(t, err)
	_, err = writer.Write([]byte(strings.Repeat("x", 64*1024)))
	require.NoError(t, err)
	_, _, err = client.Read(ctx)
	require.Equal(t, coderws.StatusPolicyViolation, coderws.CloseStatus(err))
	result := awaitFirstMessage(t, done)
	require.ErrorIs(t, result.err, context.DeadlineExceeded)
	var closed *gatewayws.ClientCloseError
	require.ErrorAs(t, result.err, &closed)
	require.Equal(t, "first response.create message read timeout", closed.Reason)
	require.True(t, result.stats.MessageStarted)
	require.Positive(t, result.stats.ReceivedBytes)
	require.GreaterOrEqual(t, result.stats.ReadDuration, 100*time.Millisecond)
	require.Nil(t, result.payload, "incomplete JSON must never reach provider selection")
}

func TestReadClientFirstMessage_ControlClosureStillJoinsRead(t *testing.T) {
	for _, cause := range []error{context.Canceled, scheduler.ErrOpenAIWSIngressLeaseLost} {
		t.Run(cause.Error(), func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(context.Canceled)
			client, done := firstMessagePair(t, ctx, time.Second, 1024)
			cancel(cause)
			readCtx, cancelRead := context.WithTimeout(context.Background(), time.Second)
			defer cancelRead()
			_, _, err := client.Read(readCtx)
			wantStatus := coderws.StatusGoingAway
			if errors.Is(cause, scheduler.ErrOpenAIWSIngressLeaseLost) {
				wantStatus = coderws.StatusTryAgainLater
			}
			require.Equal(t, wantStatus, coderws.CloseStatus(err))
			result := awaitFirstMessage(t, done)
			require.ErrorIs(t, result.err, cause)
			require.False(t, result.stats.MessageStarted)
		})
	}
}

// TestReadClientFirstMessage_PreservesMessageLimit sends a frame one byte beyond
// the configured message limit. It verifies the client close status and server
// size error so the first-message controller cannot silently relax that limit.
func TestReadClientFirstMessage_PreservesMessageLimit(t *testing.T) {
	// Keep the test limit below the client's 4 KiB write buffer.
	const messageLimit = 1024
	client, done := firstMessagePair(t, context.Background(), time.Second, messageLimit)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	// A one-byte excess fits one socket write. Larger payloads allow the server's
	// rejection to close the socket during the client's remaining writes.
	require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(strings.Repeat("x", messageLimit+1))))
	_, _, err := client.Read(ctx)
	require.Equal(t, coderws.StatusMessageTooBig, coderws.CloseStatus(err))
	result := awaitFirstMessage(t, done)
	require.ErrorIs(t, result.err, coderws.ErrMessageTooBig)
	require.True(t, result.stats.MessageStarted)
}

// TestReadOpenAIWSClientMessage_ControlCloseFrames drives idle expiry,
// missing-first-message expiry and ingress lease loss through a real WebSocket
// pair. It protects the received close status and reason and requires the
// server reader to return matching control details.
func TestReadOpenAIWSClientMessage_ControlCloseFrames(t *testing.T) {
	tests := []struct {
		name          string             // close scenario label
		timeout       time.Duration      // idle read budget
		timeoutStatus coderws.StatusCode // timeout close code
		timeoutReason string             // timeout close text
		cancelCause   error              // injected control cancellation
		wantStatus    coderws.StatusCode // expected client close code
		wantReason    string             // expected client close text
	}{
		{
			name:          "inter-turn idle sends normal close",
			timeout:       25 * time.Millisecond,
			timeoutStatus: coderws.StatusNormalClosure,
			timeoutReason: "websocket idle timeout",
			wantStatus:    coderws.StatusNormalClosure,
			wantReason:    "websocket idle timeout",
		},
		{
			name:          "first message timeout sends policy close",
			timeout:       25 * time.Millisecond,
			timeoutStatus: coderws.StatusPolicyViolation,
			timeoutReason: "missing first response.create message",
			wantStatus:    coderws.StatusPolicyViolation,
			wantReason:    "missing first response.create message",
		},
		{
			name:        "lease loss sends retry close",
			cancelCause: scheduler.ErrOpenAIWSIngressLeaseLost,
			wantStatus:  coderws.StatusTryAgainLater,
			wantReason:  "websocket ingress capacity lease lost; please reconnect",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			controlCtx, cancelControl := context.WithCancelCause(context.Background())
			defer cancelControl(context.Canceled)
			serverResult := make(chan error, 1)
			readStarted := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					serverResult <- err
					return
				}
				defer func() { _ = conn.CloseNow() }()
				// Signal after acceptance so lease cancellation tests target the reader
				// control phase and the client can observe its selected close handshake.
				close(readStarted)
				_, _, err = ReadOpenAIWSClientMessage(
					controlCtx,
					conn,
					tt.timeout,
					tt.timeoutStatus,
					tt.timeoutReason,
				)
				serverResult <- err
			}))
			defer server.Close()

			dialCtx, cancelDial := context.WithTimeout(context.Background(), time.Second)
			clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			cancelDial()
			require.NoError(t, err)
			defer func() { _ = clientConn.CloseNow() }()
			<-readStarted
			if tt.cancelCause != nil {
				cancelControl(tt.cancelCause)
			}

			readCtx, cancelRead := context.WithTimeout(context.Background(), time.Second)
			_, _, err = clientConn.Read(readCtx)
			cancelRead()
			var clientClose coderws.CloseError
			require.ErrorAs(t, err, &clientClose)
			require.Equal(t, tt.wantStatus, clientClose.Code)
			require.Equal(t, tt.wantReason, clientClose.Reason)

			// Bound the server join observation so a delivered client close cannot hide
			// a reader that remains blocked after transport shutdown.
			select {
			case serverErr := <-serverResult:
				var closeErr *OpenAIWSClientCloseError
				require.ErrorAs(t, serverErr, &closeErr)
				require.Equal(t, tt.wantStatus, closeErr.StatusCode())
				require.Equal(t, tt.wantReason, closeErr.Reason())
			case <-time.After(time.Second):
				t.Fatal("server read goroutine did not exit after close handshake")
			}
		})
	}
}

// TestReadOpenAIWSClientMessage_ParentCancellationStillJoinsRead cancels a
// parent context after a real server reader starts. The client receives a
// going-away close and the server read returns before the join deadline.
func TestReadOpenAIWSClientMessage_ParentCancellationStillJoinsRead(t *testing.T) {
	controlCtx, cancelControl := context.WithCancelCause(context.Background())
	serverResult := make(chan error, 1)
	readStarted := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			serverResult <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		// Signal transport readiness before parent cancellation so the client
		// can receive the control close while the background reader remains active.
		close(readStarted)
		_, _, err = ReadOpenAIWSClientMessage(controlCtx, conn, 0, 0, "")
		serverResult <- err
	}))
	defer server.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()
	<-readStarted
	cancelControl(errors.New("server shutting down"))
	readCtx, cancelRead := context.WithTimeout(context.Background(), time.Second)
	_, _, err = clientConn.Read(readCtx)
	cancelRead()
	var clientClose coderws.CloseError
	require.ErrorAs(t, err, &clientClose)
	require.Equal(t, coderws.StatusGoingAway, clientClose.Code)
	require.Equal(t, "websocket request canceled", clientClose.Reason)

	// Wait for server completion after receiving closure; the test fails if parent
	// cancellation leaves the gateway reader running.
	select {
	case <-serverResult:
	case <-time.After(time.Second):
		t.Fatal("server read goroutine leaked after parent cancellation")
	}
}
