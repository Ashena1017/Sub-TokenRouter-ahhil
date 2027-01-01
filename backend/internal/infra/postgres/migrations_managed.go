package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
	"strings"
)

// migrations_managed.go classifies database changes accepted by the online
// updater. Released SQL remains available to identify databases that already
// applied it, while retired files yield to a bounded forward replacement.
// An installed database can enter managed maintenance only when every pending
// change appears in the short-transaction allowlist maintained with this file.
//
// Inspection is read only and runs before the old process stops. The updater
// repeats it before preparation to detect intervening schema changes. Unknown
// applied files reject an older executable, even when its version string
// matches the running release, so rollback eligibility follows the database
// ledger and the candidate's capabilities rather than a release tag alone.

// retiredMigration identifies released SQL replaced by bounded schema and job work.
func retiredMigration(name string) bool {
	switch name {
	case "365_credit_pack_usage_revenue.sql", "366_provider_multiplier_precision.sql", "367_usage_balance_revenue.sql":
		return true
	default:
		return false
	}
}

// CheckManagedMigrations inspects the installed ledger against the candidate's
// embedded files. Call before stopping service and again before applying SQL;
// an error requires operator maintenance and leaves all schema data untouched.
//
// Known applied files retain their historical checksum compatibility rules.
// Pending retired files are intentionally absent from the ledger, whereas an
// unknown applied filename prevents an older build from claiming compatibility.
// Only the explicitly bounded replacement can run through the online path;
// fresh installations retain the separate full initialization path.
func CheckManagedMigrations(ctx context.Context, db *sql.DB, files fs.FS) error {
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return err
	}
	known := make(map[string]string)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		raw, err := fs.ReadFile(files, entry.Name())
		if err != nil {
			return err
		}
		sum := sha256.Sum256([]byte(strings.TrimSpace(string(raw))))
		known[entry.Name()] = hex.EncodeToString(sum[:])
	}
	rows, err := db.QueryContext(ctx, "SELECT filename, checksum FROM schema_migrations")
	if err != nil {
		return fmt.Errorf("online update requires an installed database: %w", err)
	}
	defer func() { _ = rows.Close() }()
	applied := make(map[string]bool)
	for rows.Next() {
		var name, checksum string
		if err := rows.Scan(&name, &checksum); err != nil {
			return err
		}
		expected, ok := known[name]
		if !ok {
			return fmt.Errorf("candidate cannot read database migration %s", name)
		}
		if expected != checksum {
			rule, compatible := migrationChecksumCompatibilityRules[name]
			if !compatible {
				return fmt.Errorf("migration checksum differs: %s", name)
			}
			if _, ok := rule.acceptedChecksums[expected]; !ok {
				return fmt.Errorf("candidate checksum differs: %s", name)
			}
			if _, ok := rule.acceptedChecksums[checksum]; !ok {
				return fmt.Errorf("database checksum differs: %s", name)
			}
		}
		applied[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for name := range known {
		if applied[name] || retiredMigration(name) {
			continue
		}
		if name != "368_deferred_usage_revenue.sql" {
			return fmt.Errorf("migration %s requires separate maintenance", name)
		}
	}
	return nil
}
