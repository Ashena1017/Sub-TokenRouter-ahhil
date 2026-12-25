package completion

import (
	"strings"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
)

// TestResponseModelCompletionSnapshot captures outbound and raw response model
// data before mutating the source result. It checks that the response declaration
// in the copied completion input retains its submitted value.
func TestResponseModelCompletionSnapshot(t *testing.T) {
	conv := telemetry.NewProtocolConversion(
		telemetry.ConversionModeIRConverted,
		"anthropic_messages",
		"gemini_generate_content",
		"gemini",
		"gemini",
		map[string]int{"cache_mark_dropped": 2},
	)
	source := &Input{Result: &Result{
		UpstreamModel:         "sent",
		UpstreamResponseModel: "first",
		ProtocolConversion:    conv,
	}}
	captured := Snapshot(source)
	source.Result.UpstreamResponseModel = "next-turn"
	source.Result.ProtocolConversion.LossCounts["cache_mark_dropped"] = 99
	require.Equal(t, "first", captured.Result.UpstreamResponseModel)
	require.NotNil(t, captured.Result.ProtocolConversion)
	require.Equal(t, 2, captured.Result.ProtocolConversion.LossCounts["cache_mark_dropped"])
}

// TestSnapshotDetachesBodyBackedScalars captures short fields sharing a large string allocation.
// Completion must keep their exact values in independent storage so a queued billing
// task does not retain the entire request through a model or reasoning substring.
func TestSnapshotDetachesBodyBackedScalars(t *testing.T) {
	large := strings.Repeat("m", 1<<20)
	model := large[:12]
	effort := large[12:16]
	in := &Input{Result: &Result{Model: model, UpstreamModel: model, ReasoningEffort: &effort}, RequestedReasoningEffort: &effort}
	out := Snapshot(in)
	require.Equal(t, model, out.Result.Model)
	require.NotEqual(t, uintptr(unsafe.Pointer(unsafe.StringData(model))), uintptr(unsafe.Pointer(unsafe.StringData(out.Result.Model))))
	require.NotEqual(t, uintptr(unsafe.Pointer(unsafe.StringData(effort))), uintptr(unsafe.Pointer(unsafe.StringData(*out.RequestedReasoningEffort))))
}
