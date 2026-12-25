package requeststate

import (
	"context"
	"runtime"
	"strings"
	"unsafe"
	"weak"
)

// openai_memo.go reuses scalar request observations within the existing body
// validation memo. Cache identity includes the exact immutable slice and its
// length. A changed body receives a new view even when it belongs to the same
// request, keeping provider-specific rewrites separate from client input.
//
// The memo holds one weak body identity and independent small strings. It
// therefore does not retain a replaced large request through a scalar field
// or collect one body per retry. Returned views borrow the current input and
// own their patch queues; callers keep those bytes immutable and synchronize
// their own view mutations. The memo mutex protects publication and counters,
// while parsing executes outside that mutex.

// NewOpenAIRequestViewWithContext reuses detached scalar metadata for an exact
// immutable body. Missing memos use ordinary parsing; cached views receive the
// supplied body and an empty patch queue before being returned to the caller.
func NewOpenAIRequestViewWithContext(ctx context.Context, body []byte) OpenAIRequestView {
	memo := bodyValidationMemoFromContext(ctx)
	if !jsonReuseEnabled || memo == nil || len(body) == 0 {
		return NewOpenAIRequestView(body)
	}
	pointer := unsafe.SliceData(body)
	memo.mu.Lock()
	if memo.viewEntry.len == len(body) && memo.viewEntry.data.Value() == pointer {
		view := memo.view
		memo.mu.Unlock()
		view.body = body
		runtime.KeepAlive(body)
		return view
	}
	memo.mu.Unlock()
	view := NewOpenAIRequestView(body)
	if len(view.Model)+len(view.PromptCacheKey)+len(view.PreviousResponseID)+len(view.ServiceTier)+len(view.ReasoningEffort) > 512 {
		return view
	}
	metadata := view
	metadata.body = nil
	metadata.Model = strings.Clone(view.Model)
	metadata.PromptCacheKey = strings.Clone(view.PromptCacheKey)
	metadata.PreviousResponseID = strings.Clone(view.PreviousResponseID)
	metadata.ServiceTier = strings.Clone(view.ServiceTier)
	metadata.ReasoningEffort = strings.Clone(view.ReasoningEffort)
	memo.mu.Lock()
	memo.view = metadata
	memo.viewEntry = bodyValidationEntry{data: weak.Make(pointer), len: len(body)}
	memo.viewRuns++
	memo.viewBytes += int64(len(body))
	memo.mu.Unlock()
	runtime.KeepAlive(body)
	metadata.body = body
	return metadata
}

// ValidateOpenAIReasoningEffortWithContext reuses the narrow ultra rejection
// check for an immutable body. The check does not depend on provider or model;
// capability, authorization and full JSON validation remain with their callers.
func ValidateOpenAIReasoningEffortWithContext(ctx context.Context, body []byte, model string) error {
	memo := bodyValidationMemoFromContext(ctx)
	if !jsonReuseEnabled || memo == nil || len(body) == 0 {
		return ValidateOpenAIReasoningEffort(body, model)
	}
	pointer := unsafe.SliceData(body)
	memo.mu.Lock()
	entry := memo.reasoningEntry
	if entry.len == len(body) && entry.data.Value() == pointer {
		memo.mu.Unlock()
		runtime.KeepAlive(body)
		return entry.err
	}
	memo.mu.Unlock()
	err := ValidateOpenAIReasoningEffort(body, model)
	memo.mu.Lock()
	memo.reasoningEntry = bodyValidationEntry{data: weak.Make(pointer), len: len(body), err: err}
	memo.mu.Unlock()
	runtime.KeepAlive(body)
	return err
}

// OpenAIRequestViewWork reports scans and submitted bytes for local benchmarks.
// The counters contain no request data and remain scoped to the existing memo;
// byte counts describe scan input sizes, not instrumented byte-by-byte visits.
func OpenAIRequestViewWork(ctx context.Context) (int, int64) {
	memo := bodyValidationMemoFromContext(ctx)
	if memo == nil {
		return 0, 0
	}
	memo.mu.Lock()
	defer memo.mu.Unlock()
	return memo.viewRuns, memo.viewBytes
}
