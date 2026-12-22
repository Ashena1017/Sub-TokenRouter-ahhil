//go:build integration

package postgres

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
)

// TestIdentityDiscountChangeInvalidatesBoundKeys switches one group to original
// pricing. Both direct and composite keys need fresh authentication snapshots,
// while the key assigned to an unrelated group stays cached.
func TestIdentityDiscountChangeInvalidatesBoundKeys(t *testing.T) {
	ctx := t.Context()
	db := postgrescontainer.New(t)
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, tx.Rollback()) }()

	var ownerID, groupID, otherID, compositeID int64
	require.NoError(t, tx.QueryRowContext(ctx, `INSERT INTO users(email, password_hash)
		VALUES ('owner@example.test', 'test') RETURNING id`).Scan(&ownerID))
	require.NoError(t, tx.QueryRowContext(ctx, `INSERT INTO groups(name, identity_discount_exempt)
		VALUES ('pricing', false) RETURNING id`).Scan(&groupID))
	require.NoError(t, tx.QueryRowContext(ctx, `INSERT INTO groups(name) VALUES ('other') RETURNING id`).Scan(&otherID))
	_, err = tx.ExecContext(ctx, `INSERT INTO api_keys(user_id, key, name, group_id)
		VALUES ($1, 'fixture-direct', 'direct', $2), ($1, 'fixture-unrelated', 'unrelated', $3)`, ownerID, groupID, otherID)
	require.NoError(t, err)
	require.NoError(t, tx.QueryRowContext(ctx, `INSERT INTO api_keys(user_id, key, name, is_composite)
		VALUES ($1, 'fixture-composite', 'composite', true) RETURNING id`, ownerID).Scan(&compositeID))
	_, err = tx.ExecContext(ctx, `INSERT INTO api_key_composite_groups(api_key_id, group_id, prefix, normalized_prefix)
		VALUES ($1, $2, 'pricing', 'pricing')`, compositeID, groupID)
	require.NoError(t, err)

	var checkpoint int64
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM auth_cache_invalidation_outbox`).Scan(&checkpoint))
	_, err = tx.ExecContext(ctx, `UPDATE groups SET identity_discount_exempt = true WHERE id = $1`, groupID)
	require.NoError(t, err)
	rows, err := tx.QueryContext(ctx, `SELECT keys.name FROM auth_cache_invalidation_outbox AS events
		LEFT JOIN api_keys AS keys ON events.cache_key = encode(sha256(convert_to(keys.key, 'UTF8')), 'hex')
		WHERE events.id > $1`, checkpoint)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	var names []string
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		names = append(names, name)
	}
	require.NoError(t, rows.Err())
	require.ElementsMatch(t, []string{"direct", "composite"}, names)
}
