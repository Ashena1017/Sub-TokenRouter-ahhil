package postgres

import (
	"crypto/sha256"
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

// migrations_managed_test.go checks the read-only online migration admission policy.
// Synthetic embedded files and ledger rows isolate retired steps, unknown
// changes, and checksum mismatch without needing a live database or SQL writes.

// TestManagedMigrationAdmission accepts only known applied history and bounded additions.
// Retired pending files stay absent from the ledger. Unknown pending or applied
// changes and edited historical checksums must block an online switch.
func TestManagedMigrationAdmission(t *testing.T) {
	for _, scenario := range []struct {
		name     string // admission scenario label
		pending  string // additional unapplied filename
		applied  string // additional applied filename
		checksum string // historical checksum override
		want     string // expected rejection text
	}{
		{name: "bounded replacement"},
		{name: "unknown pending", pending: "369_large_rewrite.sql", want: "requires separate maintenance"},
		{name: "newer database", applied: "369_future.sql", want: "cannot read database migration"},
		{name: "changed history", checksum: "changed", want: "checksum differs"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			files := fstest.MapFS{
				"001_initial.sql":                       {Data: []byte("SELECT 1;")},
				"365_credit_pack_usage_revenue.sql":     {Data: []byte("SELECT 'long repair';")},
				"366_provider_multiplier_precision.sql": {Data: []byte("SELECT 'rewrite';")},
				"367_usage_balance_revenue.sql":         {Data: []byte("SELECT 'full history';")},
				"368_deferred_usage_revenue.sql":        {Data: []byte("SELECT 'bounded';")},
			}
			if scenario.pending != "" {
				files[scenario.pending] = &fstest.MapFile{Data: []byte("SELECT 'unknown';")}
			}
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			checksum := fmt.Sprintf("%x", sha256.Sum256(files["001_initial.sql"].Data))
			if scenario.checksum != "" {
				checksum = scenario.checksum
			}
			rows := sqlmock.NewRows([]string{"filename", "checksum"}).AddRow("001_initial.sql", checksum)
			if scenario.applied != "" {
				rows.AddRow(scenario.applied, "unknown")
			}
			mock.ExpectQuery("SELECT filename, checksum FROM schema_migrations").WillReturnRows(rows)
			err = CheckManagedMigrations(t.Context(), db, files)
			if scenario.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, scenario.want)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
