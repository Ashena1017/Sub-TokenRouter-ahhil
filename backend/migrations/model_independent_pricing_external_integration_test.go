//go:build integration

package migrations_test

import (
	"database/sql"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/migrations"
)

func TestModelIndependentPricingUpgrade(t *testing.T) {
	dsn := os.Getenv("TOKENROUTER_PRICING_TEST_DSN")
	if dsn == "" {
		t.Skip("requires an isolated pricing test database")
	}
	require.Contains(t, strings.ToLower(dsn), "independent_pricing_test")
	database, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	previous := fstest.MapFS{}
	release := fstest.MapFS{}
	entries, err := migrations.FS.ReadDir(".")
	require.NoError(t, err)
	for _, entry := range entries {
		if entry.Name() >= "335_" {
			continue
		}
		contents, readErr := migrations.FS.ReadFile(entry.Name())
		require.NoError(t, readErr)
		release[entry.Name()] = &fstest.MapFile{Data: contents}
		if entry.Name() < "300_" {
			previous[entry.Name()] = release[entry.Name()]
		}
	}
	require.NoError(t, postgres.ApplyMigrations(t.Context(), database, previous))
	_, err = database.Exec(`INSERT INTO pricing_configs(id, name) VALUES (90001, 'independent pricing test');
INSERT INTO pricing_config_model_pricing(id, pricing_config_id, models, billing_mode, per_request_price)
VALUES (90001, 90001, '["custom-image"]', 'per_request', 0.065);`)
	require.NoError(t, err)
	require.Len(t, release, 370)
	require.NoError(t, postgres.ApplyMigrations(t.Context(), database, release))
	_, err = database.Exec(`INSERT INTO groups(id, name, identity_discount_exempt, allowed_protocols)
VALUES (90001, 'upgrade group', TRUE, '["openai_responses", "image_batches", "openai_live"]');
INSERT INTO identity_group_rates(identity_code, group_id, rate_multiplier) VALUES ('ahhilai', 90001, 0.625);
INSERT INTO settings(key, value) VALUES ('admin_api_key', 'retired-fixture') ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value;
INSERT INTO pricing_config_model_pricing(id, pricing_config_id, models, billing_mode, per_request_price, independent_pricing)
VALUES (90002, 90001, '["custom-paid-image"]', 'per_request', 0.125, TRUE);`)
	require.NoError(t, err)
	require.NoError(t, postgres.ApplyMigrations(t.Context(), database, migrations.FS))
	require.NoError(t, postgres.ApplyMigrations(t.Context(), database, migrations.FS))
	var retained bool
	require.NoError(t, database.QueryRow(`SELECT g.identity_discount_exempt AND g.openai_persistent_enabled
    AND g.allowed_protocols = '["openai_responses"]'::jsonb AND r.rate_multiplier = 0.625
    AND p.independent_pricing AND p.per_request_price = 0.125
    AND NOT EXISTS (SELECT 1 FROM settings WHERE key = 'admin_api_key')
    AND to_regclass('public.batch_image_jobs') IS NULL AND to_regclass('public.ops_alert_silences') IS NOT NULL
FROM groups g JOIN identity_group_rates r ON r.group_id = g.id
CROSS JOIN pricing_config_model_pricing p WHERE g.id = 90001 AND p.id = 90002`).Scan(&retained))
	require.True(t, retained)
	var independent bool
	var price float64
	require.NoError(t, database.QueryRow(`SELECT independent_pricing, per_request_price FROM pricing_config_model_pricing WHERE id=90001`).Scan(&independent, &price))
	require.False(t, independent)
	require.InDelta(t, 0.065, price, 1e-12)
	_, err = database.Exec(`UPDATE pricing_config_model_pricing SET independent_pricing=TRUE WHERE id=90001`)
	require.NoError(t, err)
	require.NoError(t, database.QueryRow(`SELECT independent_pricing FROM pricing_config_model_pricing WHERE id=90001`).Scan(&independent))
	require.True(t, independent)
	_, err = database.Exec(`UPDATE pricing_config_model_pricing SET billing_mode='token' WHERE id=90001`)
	require.Error(t, err)
	_, err = database.Exec(`UPDATE pricing_config_model_pricing SET independent_pricing=FALSE, billing_mode='token' WHERE id=90001`)
	require.NoError(t, err)
}
