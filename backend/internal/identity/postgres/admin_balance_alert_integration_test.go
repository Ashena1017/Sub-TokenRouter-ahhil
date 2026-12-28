//go:build integration

package postgres

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
	"github.com/TokenFlux/TokenRouter/migrations"
)

// admin_balance_alert_integration_test.go exercises administrator alert claims
// against a migrated PostgreSQL fixture. Real wallet writes test recovery between
// polls, and independent claimers check that only one worker can reserve each
// notification. Updating either setting must retain the current episode's history.

// TestAdminBalanceAlertLifecycle exercises configuration, concurrent delivery and
// recovery. Repeated saves, stale failures and personal notification
// preferences must not change which administrator attempt is eligible.
func TestAdminBalanceAlertLifecycle(test *testing.T) {
	ctx := test.Context()
	database := postgrescontainer.New(test)
	require.NoError(test, postgres.ApplyMigrations(ctx, database, migrations.FS))
	store := NewAdminBalanceAlertStore(database)
	policy := billing.ParseAdminBalanceAlertPolicy(nil)
	var userID int64
	require.NoError(test, database.QueryRowContext(ctx, `
		INSERT INTO users(email, username, password_hash, balance, balance_notify_enabled, balance_notify_threshold)
		VALUES ('wallet@example.invalid', 'Alice', 'hash', 10, false, 77) RETURNING id`).Scan(&userID))
	execute := func(query string, args ...any) {
		test.Helper()
		_, err := database.ExecContext(ctx, query, args...)
		require.NoError(test, err)
	}
	setBalance := func(balance float64) {
		test.Helper()
		execute(`UPDATE users SET balance = $2 WHERE id = $1`, userID, balance)
	}
	advanceInterval := func() {
		test.Helper()
		execute(`UPDATE admin_user_balance_alerts SET last_attempt_at = NOW() - INTERVAL '10 minutes' WHERE user_id = $1`, userID)
	}
	claim := func() *AdminBalanceAlert {
		test.Helper()
		result, err := store.Claim(ctx, policy)
		require.NoError(test, err)
		return result
	}
	threshold, err := store.GetUserBalanceAlert(ctx, userID)
	require.NoError(test, err)
	require.Zero(test, threshold)
	require.Nil(test, claim())
	require.NoError(test, store.SetUserBalanceAlert(ctx, userID, 10))
	require.Nil(test, claim(), "equality is not low")
	setBalance(9.99999999)
	var results [4]*AdminBalanceAlert
	var failures [4]error
	var workers sync.WaitGroup
	for index := range results {
		workers.Go(func() { results[index], failures[index] = store.Claim(ctx, policy) })
	}
	workers.Wait()
	var first *AdminBalanceAlert
	for index, result := range results {
		require.NoError(test, failures[index])
		if result != nil {
			require.Nil(test, first, "only one sender may reserve the first message")
			first = result
		}
	}
	require.NotNil(test, first)
	require.Equal(test, userID, first.UserID)
	require.Equal(test, "Alice", first.Username)
	require.Equal(test, "wallet@example.invalid", first.Email)
	require.Equal(test, "9.99999999", first.Balance)
	require.Equal(test, "10", first.Threshold)
	require.Equal(test, 1, first.SendNumber)
	require.NoError(test, store.SetUserBalanceAlert(ctx, userID, 10))
	require.Nil(test, claim(), "do not send both messages in the same pass")
	execute(`UPDATE admin_user_balance_alerts SET last_attempt_at = NOW() - INTERVAL '9 minutes' WHERE user_id = $1`, userID)
	require.Nil(test, claim(), "the default interval is ten minutes")
	store = NewAdminBalanceAlertStore(database)
	setBalance(2)
	setBalance(8)
	advanceInterval()
	policy.IntervalMinutes = 30
	require.Nil(test, claim(), "a longer interval postpones pending reminders")
	policy.IntervalMinutes = 10
	policy.MaxEmails = 1
	require.Nil(test, claim(), "lowering the limit immediately stops this episode")
	policy.MaxEmails = 2
	second := claim()
	require.NotNil(test, second)
	require.Equal(test, 2, second.SendNumber, "partial refill and restart do not reset the count")
	require.NoError(test, store.ReleaseFailed(ctx, second))
	require.NoError(test, store.ReleaseFailed(ctx, second))
	require.Nil(test, claim(), "failed mail must wait for the next interval")
	advanceInterval()
	retry := claim()
	require.NotNil(test, retry)
	require.Equal(test, 2, retry.SendNumber, "failed mail does not consume the second slot")
	require.NoError(test, store.ReleaseFailed(ctx, second))
	advanceInterval()
	require.Nil(test, claim(), "a stale failure must not allow a third email")
	store = NewAdminBalanceAlertStore(database)
	require.NoError(test, store.SetUserBalanceAlert(ctx, userID, 10))
	require.NoError(test, store.SetUserBalanceAlert(ctx, userID, 9))
	advanceInterval()
	require.Nil(test, claim(), "editing a still-low threshold must not allow a third email")
	policy.MaxEmails = 3
	third := claim()
	require.NotNil(test, third)
	require.Equal(test, 3, third.SendNumber, "raising the limit grants only the additional slot")
	advanceInterval()
	require.Nil(test, claim())
	policy.MaxEmails = 2
	setBalance(9)
	require.Nil(test, claim(), "recovery cancels any pending reminder")
	setBalance(8)
	rearmed := claim()
	require.NotNil(test, rearmed)
	require.Equal(test, 1, rearmed.SendNumber)
	setBalance(10)
	setBalance(8)
	afterRecovery := claim()
	require.NotNil(test, afterRecovery, "recovery between polls must rearm the alert")
	require.Equal(test, 1, afterRecovery.SendNumber)
	require.NoError(test, store.ReleaseFailed(ctx, rearmed))
	advanceInterval()
	finalReminder := claim()
	require.NotNil(test, finalReminder)
	require.Equal(test, 2, finalReminder.SendNumber)
	advanceInterval()
	require.Nil(test, claim())
	require.NoError(test, store.SetUserBalanceAlert(ctx, userID, 0))
	require.Nil(test, claim())
	require.NoError(test, store.SetUserBalanceAlert(ctx, userID, 11.5))
	threshold, err = store.GetUserBalanceAlert(ctx, userID)
	require.NoError(test, err)
	require.Equal(test, 11.5, threshold)
	require.NotNil(test, claim(), "enabling above the current balance should alert")
	var personalEnabled bool
	var personalThreshold float64
	require.NoError(test, database.QueryRowContext(ctx, `SELECT balance_notify_enabled, balance_notify_threshold
		FROM users WHERE id = $1`, userID).Scan(&personalEnabled, &personalThreshold))
	require.False(test, personalEnabled)
	require.Equal(test, 77.0, personalThreshold)
	require.NoError(test, store.SetUserBalanceAlert(ctx, userID, 12))
	execute(`UPDATE users SET deleted_at = NOW() WHERE id = $1`, userID)
	require.Nil(test, claim())
	_, err = store.GetUserBalanceAlert(ctx, userID)
	require.ErrorIs(test, err, billing.ErrUserNotFound)
	require.ErrorIs(test, store.SetUserBalanceAlert(ctx, userID, 5), billing.ErrUserNotFound)
}
