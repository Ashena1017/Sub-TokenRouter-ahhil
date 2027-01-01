package provider_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// record_external_test.go exercises decoded provider billing multipliers.
// External consumers cover absent, zero, negative, and fractional inputs through
// the public billing accessor. The returned value determines provider-side costs
// and follows the configured four-place precision.

// TestProvider_BillingRateMultiplier_DefaultsToOneWhenNil decodes a record
// whose JSON omits the multiplier field. The pointer stays nil, and
// BillingRateMultiplier returns one for this older-record representation.
func TestProvider_BillingRateMultiplier_DefaultsToOneWhenNil(t *testing.T) {
	var a provider.Record
	require.NoError(t, json.Unmarshal([]byte(`{"id":1,"name":"acc","status":"active"}`), &a))
	require.Nil(t, a.RateMultiplier)
	require.Equal(t, 1.0, a.BillingRateMultiplier())
}

// TestProvider_BillingRateMultiplier_AllowsZero supplies a pointer containing a
// configured zero multiplier. BillingRateMultiplier returns zero, keeping an
// explicit zero-cost provider distinct from a missing multiplier.
func TestProvider_BillingRateMultiplier_AllowsZero(t *testing.T) {
	v := 0.0
	a := provider.Record{RateMultiplier: &v}
	require.Equal(t, 0.0, a.BillingRateMultiplier())
}

// TestProvider_BillingRateMultiplier_NegativeFallsBackToOne supplies a pointer
// containing a negative multiplier. The billing accessor returns one so this
// invalid configuration cannot produce negative provider-side costs.
func TestProvider_BillingRateMultiplier_NegativeFallsBackToOne(t *testing.T) {
	v := -1.0
	a := provider.Record{RateMultiplier: &v}
	require.Equal(t, 1.0, a.BillingRateMultiplier())
}

// TestProvider_BillingRateMultiplier_FourDecimals reads rates through the public
// record decoder. Billing retains four decimal places, rounds excess precision,
// and keeps the smallest supported positive rate distinct from zero.
func TestProvider_BillingRateMultiplier_FourDecimals(t *testing.T) {
	for _, test := range []struct {
		input string  // serialized provider rate
		want  float64 // effective billing rate
	}{
		{"0.1234", 0.1234},
		{"0.0001", 0.0001},
		{"1.2345", 1.2345},
		{"0.12344", 0.1234},
		{"0.12345", 0.1235},
		{"0.00004", 0},
		{"0", 0},
	} {
		t.Run(test.input, func(t *testing.T) {
			var record provider.Record
			require.NoError(t, json.Unmarshal([]byte(`{"RateMultiplier":`+test.input+`}`), &record))
			require.Equal(t, test.want, record.BillingRateMultiplier())
		})
	}
}
