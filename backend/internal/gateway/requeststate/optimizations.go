package requeststate

import (
	"os"
	"strings"
)

// optimizations.go supplies independent startup rollback switches for request
// parsing, patch construction, and early reference retirement. These switches select
// existing fallback paths without changing authorization, routing, request validation,
// transport timeout, or settlement policy; they never modify a running deployment.

// Independent process settings keep rollback granular; absent values enable verified
// paths while false, zero, or off explicitly select their original implementations.
var (
	jsonReuseEnabled     = optimizationEnabled("TOKENROUTER_JSON_REUSE")
	mergedPatchesEnabled = optimizationEnabled("TOKENROUTER_MERGED_PATCHES")
	earlyReleaseEnabled  = optimizationEnabled("TOKENROUTER_EARLY_RELEASE")
)

// optimizationEnabled reads one startup setting using the documented disable spellings.
func optimizationEnabled(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "false", "0", "off":
		return false
	}
	return true
}

// EarlyReleaseEnabled reports the startup policy for safe request-reference retirement.
func EarlyReleaseEnabled() bool { return earlyReleaseEnabled }
