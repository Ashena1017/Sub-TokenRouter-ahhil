package requeststate

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// request_optimizations_scenario_test.go compares scalar reads in openai_view.go
// and openai_memo.go, validation in reasoning_effort.go, and grouped edits in
// openai_patches.go with their reference paths. Synthetic requests exercise body
// replacement, duplicate keys, and repeated reads at five payload sizes.

// TestOpenAIRequestMemoBodyIdentity changes a request body between cache reads.
// Cached scalar metadata and patch queues must stay isolated across immutable body versions.
func TestOpenAIRequestMemoBodyIdentity(t *testing.T) {
	ctx := WithBodyValidationMemo(context.Background())
	body := []byte(`{"model":"first","stream":true,"reasoning":{"effort":"high"}}`)
	first := NewOpenAIRequestViewWithContext(ctx, body)
	first.MarkPatchSet("model", "private")
	again := NewOpenAIRequestViewWithContext(ctx, body)
	require.False(t, again.HasPatches())
	require.Equal(t, "first", again.Model)
	runs, scanned := OpenAIRequestViewWork(ctx)
	require.Equal(t, 1, runs)
	require.Equal(t, int64(len(body)), scanned)
	changed := []byte(`{"model":"other","reasoning":{"effort":"ultra"}}`)
	require.Equal(t, "other", NewOpenAIRequestViewWithContext(ctx, changed).Model)
	require.NoError(t, ValidateOpenAIReasoningEffortWithContext(ctx, body, "first"))
	require.Error(t, ValidateOpenAIReasoningEffortWithContext(ctx, changed, "other"))
	require.NoError(t, ValidateOpenAIReasoningEffortWithContext(ctx, body, "first"))
	ClearBodyValidationMemo(ctx)
	require.Equal(t, "first", NewOpenAIRequestViewWithContext(ctx, body).Model)
}

// TestOptimizationStartupSwitches starts isolated test processes with independent rollback settings.
// Each switch changes only its own optimization, while the child compares rewritten
// JSON and validation results with the reference behavior under the selected settings.
func TestOptimizationStartupSwitches(t *testing.T) {
	if disabled := os.Getenv("TOKENROUTER_SWITCH_TEST"); disabled != "" {
		require.Equal(t, disabled != "TOKENROUTER_JSON_REUSE", jsonReuseEnabled)
		require.Equal(t, disabled != "TOKENROUTER_MERGED_PATCHES", mergedPatchesEnabled)
		require.Equal(t, disabled != "TOKENROUTER_EARLY_RELEASE", EarlyReleaseEnabled())
		body := []byte(`{"model":"source","reasoning":{"effort":"high"}}`)
		view := NewOpenAIRequestViewWithContext(WithBodyValidationMemo(context.Background()), body)
		view.MarkPatchSet("model", "target")
		view.MarkPatchSet("reasoning.effort", "low")
		out, err := view.ApplyPatches()
		require.NoError(t, err)
		require.JSONEq(t, `{"model":"target","reasoning":{"effort":"low"}}`, string(out))
		require.NoError(t, ValidateOpenAIReasoningEffortWithContext(context.Background(), out, "target"))
		return
	}
	executable, err := os.Executable()
	require.NoError(t, err)
	for _, disabled := range []string{"TOKENROUTER_JSON_REUSE", "TOKENROUTER_MERGED_PATCHES", "TOKENROUTER_EARLY_RELEASE"} {
		command := exec.Command(executable, "-test.run=^TestOptimizationStartupSwitches$")
		command.Env = append(os.Environ(), "TOKENROUTER_JSON_REUSE=true", "TOKENROUTER_MERGED_PATCHES=true", "TOKENROUTER_EARLY_RELEASE=true", disabled+"=off", "TOKENROUTER_SWITCH_TEST="+disabled)
		output, err := command.CombinedOutput()
		require.NoError(t, err, "%s: %s", disabled, output)
	}
	// Retained metadata adds scalar storage and at most 512 detached string bytes.
	metadata := unsafe.Sizeof(OpenAIRequestView{}) + 2*unsafe.Sizeof(bodyValidationEntry{}) + 16 + 512
	require.LessOrEqual(t, metadata, uintptr(1024))
	t.Logf("maximum_added_memo_metadata_bytes=%d", metadata)
}

// TestReasoningEffortFirstOccurrence compares the one-pass check with the
// original independent path queries, including absent fields, duplicate object roots and malformed prefixes.
func TestReasoningEffortFirstOccurrence(t *testing.T) {
	for _, raw := range []string{
		`{}`, `null`, `[]`, `{"reasoning":null,"reasoning":{"effort":"ultra"}}`,
		`{"response":{"reasoning":{"effort":"high"},"reasoning_effort":"ultra"}}`,
		`{"session":null,"session":{"reasoning_effort":"ultra"}}`,
		`{"input":"ultra","generation_config":{"thinking_config":{"thinking_level":" ULTRA "}}}`,
		`{"reasoning":{"effort":"ultra"},`,
	} {
		body := []byte(raw)
		require.Equal(t, legacyUltra(body), ValidateOpenAIReasoningEffort(body, "") != nil, raw)
	}
}

// legacyUltra reproduces the original validation queries for differential tests.
func legacyUltra(body []byte) bool {
	for _, path := range []string{"reasoning.effort", "reasoning_effort", "output_config.effort", "generationConfig.thinkingConfig.thinkingLevel", "generation_config.thinking_config.thinking_level", "response.reasoning.effort", "response.reasoning_effort", "session.reasoning.effort", "session.reasoning_effort"} {
		if strings.EqualFold(strings.TrimSpace(gjson.GetBytes(body, path).String()), "ultra") {
			return true
		}
	}
	return false
}

// TestGroupedPatchesDifferential compares output values with sequential edits.
// Nested replacements, root deletions and duplicate object members must retain their ordered patch semantics.
func TestGroupedPatchesDifferential(t *testing.T) {
	for _, raw := range []string{
		` { "model" : "source", "input" : [1,2], "reasoning":{"effort":"high","other":3}, "service_tier":"auto" } `,
		`{}`, `{"model":"source","model":"duplicate","input":[1]}`,
		`{"reasoning":null}`, `{"reasoning":[1,2]}`, `{"service_tier":"auto"}`,
	} {
		body := []byte(raw)
		view := NewOpenAIRequestView(body)
		view.MarkPatchSet("model", "target")
		view.MarkPatchSet("reasoning.effort", "low")
		view.MarkPatchDelete("service_tier")
		view.MarkPatchSet("metadata.test", true)
		actual, actualErr := view.ApplyPatches()
		expected := body
		var err error
		for _, patch := range view.patches {
			if patch.delete {
				expected, err = sjson.DeleteBytes(expected, patch.path)
			} else {
				expected, err = sjson.SetBytes(expected, patch.path, patch.value)
			}
			if err != nil {
				break
			}
		}
		if err != nil {
			require.Error(t, actualErr)
			continue
		}
		require.NoError(t, actualErr)
		require.JSONEq(t, string(expected), string(actual), raw)
		require.Equal(t, raw, string(body))
	}
}

// BenchmarkRequestOptimizations compares validation, patching, and five scalar
// reads of one immutable body. Each view operation starts with a fresh memo.
// The input metrics count whole bodies submitted for parsing, including any
// suffix the parser can skip after finding the requested fields.
func BenchmarkRequestOptimizations(b *testing.B) {
	for _, kib := range []int{512, 2048, 10240, 20480, 51200} {
		// The size label excludes the surrounding JSON fields.
		body := append([]byte(`{"input":"`), bytes.Repeat([]byte("x"), kib*1024)...)
		body = append(body, []byte(`","model":"source","stream":true,"reasoning":{"effort":"high"}}`)...)
		bodyBytes := int64(len(body))
		for _, variant := range []string{"validation_before", "validation_after", "patches_before", "patches_after", "view_before", "view_after"} {
			b.Run(fmt.Sprintf("%dKiB/%s", kib, variant), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(bodyBytes)
				var viewRuns, viewBytes int64
				for range b.N {
					switch variant {
					case "validation_before":
						if legacyUltra(body) {
							b.Fatal("unexpected ultra")
						}
					case "validation_after":
						if err := ValidateOpenAIReasoningEffort(body, "source"); err != nil {
							b.Fatal(err)
						}
					case "patches_before", "patches_after":
						view := NewOpenAIRequestView(body)
						view.MarkPatchSet("model", "target")
						view.MarkPatchSet("reasoning.effort", "low")
						view.MarkPatchSet("service_tier", "auto")
						var err error
						if variant == "patches_after" {
							_, err = view.ApplyPatches()
						} else {
							patched := body
							for _, patch := range view.patches {
								patched, err = sjson.SetBytes(patched, patch.path, patch.value)
							}
						}
						if err != nil {
							b.Fatal(err)
						}
					case "view_before", "view_after":
						ctx := WithBodyValidationMemo(context.Background())
						for range 5 {
							view := OpenAIRequestView{}
							if variant == "view_before" {
								view = NewOpenAIRequestView(body)
								viewRuns++
								viewBytes += bodyBytes
							} else {
								view = NewOpenAIRequestViewWithContext(ctx, body)
							}
							if view.Model != "source" {
								b.Fatal(view.Model)
							}
						}
						if variant == "view_after" {
							// A disabled memo or oversized scalar bypasses accounting.
							// Reject missing samples so a bypass cannot look like a cache hit.
							runs, submitted := OpenAIRequestViewWork(ctx)
							if runs == 0 || submitted != int64(runs)*bodyBytes {
								b.Fatalf("invalid view counters for %d-byte body, got %d parses and %d input bytes", bodyBytes, runs, submitted)
							}
							viewRuns += int64(runs)
							viewBytes += submitted
						}
					}
				}
				if variant == "view_before" || variant == "view_after" {
					b.StopTimer()
					// Each fresh request needs one initial parse. Subtract its input
					// once per operation to isolate the cost of repeated submissions.
					repeated := viewBytes - int64(b.N)*bodyBytes
					b.ReportMetric(float64(viewRuns)/float64(b.N), "view-parses/op")
					b.ReportMetric(float64(viewBytes)/float64(b.N), "view-input-B/op")
					b.ReportMetric(float64(repeated)/float64(b.N), "repeat-input-B/op")
				}
			})
		}
	}
}
