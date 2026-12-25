package openai

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// response_lifetime_scenario_test.go exercises response_stream.go delivery and the
// upstream OutputContext sink. Heartbeat, metadata, and failing client writes must
// retain request references until a complete useful event reaches the client sink.

// lifetimeSink captures actual client emission and can simulate delivery failure.
type lifetimeSink struct {
	streamTestSink      // ordinary stream output capture fixture
	fail           bool // injected client delivery failure switch
}

// Emit records output only when the configured client accepts the emitted event.
func (sink *lifetimeSink) Emit(event upstream.OutputEvent) error {
	if sink.fail {
		return errors.New("client disconnected")
	}
	return sink.streamTestSink.Emit(event)
}

// TestResponseLifetimeDeliveryBoundary separates heartbeat, metadata, and useful delivery.
// Retirement callbacks must never run on headers, created events, or failed client
// writes, but may run after a complete semantic event reaches the output sink.
func TestResponseLifetimeDeliveryBoundary(t *testing.T) {
	created := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n"
	delta := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n"
	done := "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\"}}\n\n"
	for _, tc := range []struct {
		name      string // diagnostic scenario case name
		body      string // synthetic upstream SSE response text
		fail      bool   // fail downstream payload delivery
		delivered bool   // expected semantic delivery callback state
	}{
		{"metadata", ": heartbeat\n\n" + created + done, false, false},
		{"content", created + delta + done, false, true},
		{"disconnect", created + delta + done, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &lifetimeSink{fail: tc.fail}
			options := newBaseStreamOptions(nil, false)
			options.StageFirstOutput = true
			called := false
			options.OnOutputDelivered = func() { called = true; require.Contains(t, sink.buf.String(), "hello") }
			resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.body))}
			_, _ = ReadStreamingResponse(context.Background(), resp, upstream.NewOutputContext(sink), options, time.Now(), "model", "model", "")
			require.Equal(t, tc.delivered, called)
		})
	}
}
