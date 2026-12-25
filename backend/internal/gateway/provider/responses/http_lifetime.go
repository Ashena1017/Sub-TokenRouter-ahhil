package responses

import "strings"

// http_lifetime.go detaches scalar request metadata for long-lived response callbacks.
// Retry owners retain immutable bodies separately, while output, pricing, and error
// callbacks need only these copied fields. Removing a slice alone is insufficient
// when a short model string still references the same large JSON allocation.

// WithoutBodies returns independent scalar metadata with both request-body fields removed.
// Use only for consumers that never inspect retry or lineage bytes. Body owners
// keep their original input until the transport and transparent retry lifetimes end.
func (input HTTPInput) WithoutBodies() HTTPInput {
	input.Body, input.LineageEntryBody = nil, nil
	input.ProviderName = strings.Clone(input.ProviderName)
	input.Platform = strings.Clone(input.Platform)
	input.RequestedModel = strings.Clone(input.RequestedModel)
	input.OriginalModel = strings.Clone(input.OriginalModel)
	input.BillingModel = strings.Clone(input.BillingModel)
	input.UpstreamModel = strings.Clone(input.UpstreamModel)
	input.ReasoningEffortValue = strings.Clone(input.ReasoningEffortValue)
	input.ImageBillingModel = strings.Clone(input.ImageBillingModel)
	input.ImageSizeTier = strings.Clone(input.ImageSizeTier)
	input.ImageInputSize = strings.Clone(input.ImageInputSize)
	input.DefaultInstructions = strings.Clone(input.DefaultInstructions)
	if input.ReasoningEffort != nil {
		value := strings.Clone(*input.ReasoningEffort)
		input.ReasoningEffort = &value
	}
	return input
}
