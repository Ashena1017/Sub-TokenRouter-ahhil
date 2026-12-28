package app

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/identity/postgres"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// identity_balance_alert_test.go records the exact SMTP envelope requested by
// the administrator balance worker. A local sender rejects the first delivery
// so the test can distinguish retryable claims from successful ones without
// opening any network connections. Virtual time checks that settings saves
// can move the next pass in either direction without resetting its clock.

// alertClaimFixture supplies successive low accounts and records released reservations.
type alertClaimFixture struct {
	queue    []*postgres.AdminBalanceAlert // Pending account snapshots.
	released []int64                       // Failed delivery identifiers.
}

// Claim returns the next snapshot or nil at the end of the fixture.
func (fixture *alertClaimFixture) Claim(context.Context, billing.AdminBalanceAlertPolicy) (*postgres.AdminBalanceAlert, error) {
	if len(fixture.queue) == 0 {
		return nil, nil
	}
	alert := fixture.queue[0]
	fixture.queue = fixture.queue[1:]
	return alert, nil
}

// ReleaseFailed records the monitored account after the sender rejects its message.
func (fixture *alertClaimFixture) ReleaseFailed(_ context.Context, alert *postgres.AdminBalanceAlert) error {
	fixture.released = append(fixture.released, alert.UserID)
	return nil
}

// TestAdminBalanceAlertSchedule changes policy while the worker waits. The
// initial ten-minute delay, live edits, unrelated saves and cancellation must
// produce exactly the expected passes without checking balances every minute.
func TestAdminBalanceAlertSchedule(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		repo := &settingHandlerRepoStub{values: map[string]string{}}
		store := settings.New(repo)
		ctx, cancel := context.WithCancel(test.Context())
		defer cancel()
		var passes []billing.AdminBalanceAlertPolicy
		go scheduleAdminBalanceAlerts(ctx, store, func(_ context.Context, policy billing.AdminBalanceAlertPolicy) {
			passes = append(passes, policy)
		})
		synctest.Wait()
		time.Sleep(9 * time.Minute)
		store.NotifyUpdated()
		synctest.Wait()
		require.Empty(test, passes)
		time.Sleep(time.Minute)
		synctest.Wait()
		require.Equal(test, []billing.AdminBalanceAlertPolicy{{MaxEmails: 2, IntervalMinutes: 10}}, passes)
		time.Sleep(3 * time.Minute)
		repo.values[billing.SettingKeyAdminBalanceAlertIntervalMinutes] = "2"
		repo.values[billing.SettingKeyAdminBalanceAlertMaxEmails] = "4"
		store.NotifyUpdated()
		synctest.Wait()
		require.Len(test, passes, 2)
		require.Equal(test, billing.AdminBalanceAlertPolicy{MaxEmails: 4, IntervalMinutes: 2}, passes[1])
		repo.values[billing.SettingKeyAdminBalanceAlertIntervalMinutes] = "20"
		store.NotifyUpdated()
		synctest.Wait()
		time.Sleep(19 * time.Minute)
		synctest.Wait()
		require.Len(test, passes, 2)
		repo.values[billing.SettingKeyAdminBalanceAlertMaxEmails] = "1"
		time.Sleep(time.Minute)
		synctest.Wait()
		require.Len(test, passes, 3)
		require.Equal(test, billing.AdminBalanceAlertPolicy{MaxEmails: 1, IntervalMinutes: 20}, passes[2])
		cancel()
		synctest.Wait()
		store.NotifyUpdated()
		time.Sleep(time.Hour)
		require.Len(test, passes, 3)
	})
}

// TestAdminBalanceAlertsOnlyMailAdministrator sends two user snapshots through a
// recording transport. Both must target only the fixed administrator address,
// and a rejected delivery must not consume its reminder.
func TestAdminBalanceAlertsOnlyMailAdministrator(test *testing.T) {
	store := &alertClaimFixture{queue: []*postgres.AdminBalanceAlert{
		{UserID: 7, Email: "first@example.invalid", Balance: "3", Threshold: "5", SendNumber: 1},
		{UserID: 8, Email: "second@example.invalid", Username: "<Alice & Bob>", Balance: "2.003", Threshold: "10", SendNumber: 2},
	}}
	var recipients []string
	policy := billing.AdminBalanceAlertPolicy{MaxEmails: 5, IntervalMinutes: 20}
	runAdminBalanceAlerts(test.Context(), store, policy, func(context.Context) string { return "<credit>" },
		func(_ context.Context, to, subject, body string) error {
			recipients = append(recipients, to)
			if len(recipients) == 1 {
				require.Contains(test, subject, "1/5")
				return errors.New("SMTP unavailable")
			}
			require.Contains(test, subject, "#8")
			require.Contains(test, subject, "2/5")
			require.Contains(test, body, "second@example.invalid")
			require.Contains(test, body, "&lt;Alice &amp; Bob&gt;")
			require.Contains(test, body, "2.003 &lt;credit&gt;")
			require.Contains(test, body, "10 &lt;credit&gt;")
			return nil
		})
	require.Equal(test, []string{"973225184@qq.com", "973225184@qq.com"}, recipients)
	require.Equal(test, []int64{7}, store.released)
}
