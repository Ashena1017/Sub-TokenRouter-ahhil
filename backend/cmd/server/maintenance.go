package main

import (
	"context"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/app/bootstrap"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/migrations"
)

// maintenance.go exposes bounded database preparation for the independent
// updater. Inspection reads configuration and the migration ledger before the
// serving process stops, while preparation repeats that inspection before
// applying the explicitly allowed short transactions.

// runManagedDatabase inspects migration compatibility and optionally prepares schema.
// The command has a shared twenty-second budget and owns its database pool.
// Configuration loading is read only and application workers are never started.
func runManagedDatabase(prepare bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cfg, err := config.LoadReadOnlyForBootstrap()
	if err != nil {
		return err
	}
	client, db, err := bootstrap.OpenDatabaseReadOnlyInit(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	if err := postgres.CheckManagedMigrations(ctx, db, migrations.FS); err != nil {
		return err
	}
	if prepare {
		return bootstrap.ApplyMigrations(ctx, db)
	}
	return nil
}
