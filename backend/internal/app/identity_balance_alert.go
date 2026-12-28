package app

import (
	"context"
	"database/sql"
	"fmt"
	"html"
	"log/slog"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/app/lifecycle"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/postgres"
	"github.com/TokenFlux/TokenRouter/internal/notification"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// identity_balance_alert.go connects private administrator thresholds to the
// system email settings and the application's SMTP transport. The monitored
// email is identification in the body only. Personal notification preferences,
// extra verified mailboxes and user unsubscribe links never participate in
// addressing this administrative message.
//
// Each pass claims one account at a time, so a slow SMTP connection does not
// reserve a batch of other users. The store counts each send before delivery.
// A failed attempt returns its slot without shortening the retry delay,
// and shutdown cancels the pass before the shared resources are released.

// adminAlertClaims separates durable reservations from administrator configuration requests.
type adminAlertClaims interface {
	// Claim reserves one eligible account or returns nil when none is due.
	Claim(context.Context, billing.AdminBalanceAlertPolicy) (*postgres.AdminBalanceAlert, error)
	// ReleaseFailed returns the current reservation after a transport error.
	ReleaseFailed(context.Context, *postgres.AdminBalanceAlert) error
}

// provideAdminBalanceAlerts shares one store between the administrator routes
// and the recurring sender. Shutdown cancels outstanding SQL and SMTP work
// and waits for the worker to unsubscribe before releasing shared services.
// @project-doc docs/domains/notification_delivery.md#admin_balance_alerts
func provideAdminBalanceAlerts(database *sql.DB, mail *notification.Mailer, settingsStore *settings.Store, manager *lifecycle.Manager) identity.AdminBalanceAlertSettings {
	store := postgres.NewAdminBalanceAlertStore(database)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	unit := func(ctx context.Context) string { return billing.ReadBalanceUnitName(ctx, settingsStore) }
	manager.Register(lifecycle.Hook{
		Name: "AdminUserBalanceAlerts", StartOrder: 980, StopOrder: shutdownStageProducers,
		Start: func(context.Context) error {
			go func() {
				defer close(done)
				scheduleAdminBalanceAlerts(ctx, settingsStore, func(pass context.Context, policy billing.AdminBalanceAlertPolicy) {
					runAdminBalanceAlerts(pass, store, policy, unit, mail.SendEmail)
				})
			}()
			return nil
		},
		Stop: func(shutdown context.Context) error {
			cancel()
			select {
			case <-done:
				return nil
			case <-shutdown.Done():
				return shutdown.Err()
			}
		},
	})
	return store
}

// scheduleAdminBalanceAlerts waits one configured interval after startup and
// each completed pass. It reloads both settings before checking any balances.
// A local settings notification wakes the worker to recalculate the deadline
// from the same starting time, so unrelated saves cannot postpone delivery.
// A buffered wakeup also covers changes during a pass without overlapping work.
// Failed settings reads retry separately and never authorize a balance check
// with a stale or missing email limit.
func scheduleAdminBalanceAlerts(ctx context.Context, store *settings.Store, run func(context.Context, billing.AdminBalanceAlertPolicy)) {
	changed := make(chan struct{}, 1)
	unsubscribe := store.Subscribe(func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	defer unsubscribe()
	lastCheck := time.Now()
	keys := []string{billing.SettingKeyAdminBalanceAlertMaxEmails, billing.SettingKeyAdminBalanceAlertIntervalMinutes}
	for ctx.Err() == nil {
		readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		values, err := store.GetMultiple(readCtx, keys)
		cancel()
		delay := time.Minute
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("admin balance alert settings unavailable", "error", err)
		} else {
			policy := billing.ParseAdminBalanceAlertPolicy(values)
			interval := time.Duration(policy.IntervalMinutes) * time.Minute
			delay = interval - time.Since(lastCheck)
			if delay <= 0 {
				pass, stop := context.WithTimeout(ctx, 45*time.Second)
				run(pass, policy)
				stop()
				lastCheck = time.Now()
				delay = interval
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-time.After(delay):
		}
	}
}

// runAdminBalanceAlerts sends a bounded pass to the fixed administrator inbox.
// It reads the display unit only when a message is due. Each attempt receives
// its own timeout inside the pass, leaving later accounts eligible after a
// transport failure. The user-supplied name and address are escaped as HTML.
//
// A successful send retains its reservation. Recording a failure has a separate
// bounded budget so a pass timeout cannot prevent the refund. If the database
// is unavailable, the slot stays consumed to avoid exceeding the email limit.
func runAdminBalanceAlerts(ctx context.Context, store adminAlertClaims, policy billing.AdminBalanceAlertPolicy, unit func(context.Context) string, send func(context.Context, string, string, string) error) {
	for range 20 {
		if ctx.Err() != nil {
			return
		}
		alert, err := store.Claim(ctx, policy)
		if err != nil {
			slog.Warn("admin balance alert lookup failed", "error", err)
			return
		}
		if alert == nil {
			return
		}
		subject := fmt.Sprintf("TokenRouter 余额预警：用户 #%d 余额低于预警值（%d/%d）", alert.UserID, alert.SendNumber, policy.MaxEmails)
		body := fmt.Sprintf(`<p>以下用户的可用余额已低于管理员设置的预警值。</p>
<p>用户 ID：%d<br>用户名：%s<br>用户邮箱：%s</p>
<p>当前余额：<strong>%s %s</strong><br>预警值：%s %[5]s</p>`,
			alert.UserID, html.EscapeString(alert.Username), html.EscapeString(alert.Email),
			alert.Balance, html.EscapeString(unit(ctx)), alert.Threshold)
		attempt, cancel := context.WithTimeout(ctx, 15*time.Second)
		err = send(attempt, identity.AdminBalanceAlertRecipient, subject, body)
		cancel()
		if err != nil {
			slog.Warn("admin balance alert delivery failed", "user_id", alert.UserID, "error", err)
			releaseCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			releaseErr := store.ReleaseFailed(releaseCtx, alert)
			stop()
			if releaseErr != nil {
				slog.Error("admin balance alert reservation release failed", "user_id", alert.UserID, "error", releaseErr)
				return
			}
		}
	}
}
