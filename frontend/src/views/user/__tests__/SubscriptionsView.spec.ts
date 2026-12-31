import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createRouter, createMemoryHistory } from 'vue-router'
import type { PublicSettings } from '@/api/settings.types'
import { useAppStore } from '@/stores/app'
import en from '@/i18n/locales/en'
import SubscriptionsView from '../SubscriptionsView.vue'

// SubscriptionsView.spec.ts checks the combined catalog, plan chains and self-service revocation
// through the production page. Real stores and routing surround mocked subscription
// requests, while a controllable confirmation shell verifies eligibility, required
// confirmation, and duplicate-submit prevention.

// Subscription request mocks independently control list retrieval, active-store refresh, and
// the self-revocation mutation used by confirmation scenarios.
const mockGetMySubscriptions = vi.fn()
const mockGetActiveSubscriptions = vi.fn()
const mockRevokeOwnSubscription = vi.fn()

// The wallet and checkout can return overlapping identifiers and resolve in either order.
const { getCreditPacks, getPlans } = vi.hoisted(() => ({
  getCreditPacks: vi.fn(),
  getPlans: vi.fn(),
}))
vi.mock('@/api/creditPacks', () => ({ getCreditPacks }))
vi.mock('@/api/payment', () => ({ paymentAPI: { getPlans } }))
vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ user: { balance: 100 }, refreshUser: vi.fn() }),
}))

vi.mock('@/api/subscriptions', () => ({
  default: {
    getMySubscriptions: (...args: unknown[]) => mockGetMySubscriptions(...args),
    getActiveSubscriptions: (...args: unknown[]) => mockGetActiveSubscriptions(...args),
    revokeOwnSubscription: (...args: unknown[]) => mockRevokeOwnSubscription(...args),
  },
}))

// createTestI18n installs English labels for the subscription and confirmation
// fixtures. The runtime compiles these messages, so assertions check the rendered
// labels while API requests remain mocked by the suite.
function createTestI18n() {
  return createI18n({
    legacy: false,
    locale: 'en',
    messages: {
      en: {
        creditPacks: en.creditPacks,
        payment: {
          ...en.payment,
          renewNow: 'Renew now',
        },
        common: {
          refresh: 'Refresh',
          loading: 'Loading',
          today: 'Today',
          tomorrow: 'Tomorrow',
          cancel: 'Cancel',
          confirm: 'Confirm',
          processing: 'Processing...',
        },
        userSubscriptions: {
          noActiveSubscriptions: 'No active subscriptions',
          queuedPacks: 'Queued {count}',
          startsAt: 'Starts At',
          expires: 'Expires',
          currentPackEnds: 'Current pack ends {date}',
          daily: 'Daily',
          weekly: 'Weekly',
          monthly: 'Monthly',
          resetIn: 'Reset in {time}',
          quotaEndsIn: 'Ends in {time}',
          unlimited: 'Unlimited',
          unlimitedDesc: 'Unlimited usage',
          pendingOnly: 'Pending only',
          failedToLoad: 'Failed to load subscriptions',
          daysRemaining: '{days} days remaining',
          windowNotActive: 'Window not active',
          revoke: 'Revoke plan',
          revokeTitle: 'Revoke the current plan?',
          revokeConfirmWithReplacement: 'Queued pack will start immediately.',
          revokeConfirmWithoutReplacement: 'No queued pack will replace this plan.',
          revokeSuccessWithReplacement: 'Plan revoked and {count} API key(s) rebound.',
          revokeSuccess: 'Plan revoked successfully.',
          revokeFailed: 'Failed to revoke plan.',
          groupAccess: 'Accessible groups',
          allGroups: 'All groups',
          restrictedGroups: 'Restricted groups',
          status: {
            active: 'Active',
            pending: 'Pending',
            expired: 'Expired',
          },
        },
      },
    },
  })
}

// mountView creates isolated stores, locale, and an initialized memory router before
// mounting the production subscription page. The confirmation stub preserves visibility,
// busy state, and emitted confirm or cancel actions.
async function mountView(paymentEnabled = false) {
  const pinia = createPinia()
  setActivePinia(pinia)
  useAppStore().cachedPublicSettings = { payment_enabled: paymentEnabled } as PublicSettings
  const i18n = createTestI18n()
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', component: { template: '<div />' } },
      { path: '/subscribe', component: { template: '<div />' } },
    ],
  })
  await router.push('/')
  await router.isReady()

  return mount(SubscriptionsView, {
    global: {
      plugins: [pinia, i18n, router],
      stubs: {
        AppLayout: { template: '<div><slot name="page-heading-actions"/><slot /></div>' },
        Icon: { template: '<span />' },
        ConfirmDialog: {
          props: ['show', 'title', 'message', 'confirmText', 'cancelText', 'danger', 'loading'],
          emits: ['confirm', 'cancel'],
          template: `
            <div v-if="show" data-testid="revoke-dialog">
              <p data-testid="revoke-dialog-message">{{ message }}</p>
              <button data-testid="revoke-dialog-confirm" :disabled="loading" @click="$emit('confirm')">{{ confirmText }}</button>
              <button data-testid="revoke-dialog-cancel" :disabled="loading" @click="$emit('cancel')">{{ cancelText }}</button>
            </div>
          `,
        },
      },
    },
  })
}

describe('SubscriptionsView', () => {
  beforeEach(() => {
    mockGetMySubscriptions.mockReset().mockResolvedValue([])
    getCreditPacks.mockReset().mockResolvedValue({ plans: [], packs: [] })
    getPlans.mockReset().mockResolvedValue({ data: [] })
    mockGetActiveSubscriptions.mockReset().mockResolvedValue([])
    mockRevokeOwnSubscription.mockReset()
  })

  // Both catalogs have an offer and a holding with the same ID. One grid per task
  // keeps all four cards visible, while online selection goes to the matching checkout.
  it('combines owned and available plans without type tabs', async () => {
    const plan = {
      id: 7,
      name: 'Monthly',
      features: [],
      price: 20,
      validity_days: 30,
      validity_unit: 'day',
    }
    const pack = {
      ...plan,
      name: 'Starter',
      group_names: [],
      total: 30,
      daily_limit: 0,
      monthly_limit: 0,
      purchase_limit: 0,
      issuance_limit: 0,
      issued: 1,
      purchased: 1,
    }
    mockGetMySubscriptions.mockResolvedValue([
      {
        id: 7,
        plan_id: 7,
        plan,
        status: 'active',
        starts_at: '2026-12-01T00:00:00Z',
        expires_at: '2027-12-01T00:00:00Z',
      },
    ])
    getPlans.mockResolvedValue({ data: [plan] })
    getCreditPacks.mockResolvedValue({
      plans: [pack],
      packs: [
        {
          ...pack,
          available: 30,
          used: 0,
          daily_used: 0,
          monthly_used: 0,
          expires_at: '2027-12-01T00:00:00Z',
        },
      ],
    })
    const wrapper = await mountView(true)
    await flushPromises()
    expect(wrapper.find('[role=tablist]').exists()).toBe(false)
    expect(wrapper.findAll('h2').map((title) => title.text())).toEqual([
      'Purchased plans',
      'Available plans',
    ])
    const sections = wrapper.findAll('section')
    expect(sections).toHaveLength(2)
    for (const section of sections) {
      expect(section.get('.grid').classes()).toEqual(
        expect.arrayContaining(['grid-cols-1', 'sm:grid-cols-2', 'xl:grid-cols-3']),
      )
      const cards = section.findAll('article')
      expect(cards).toHaveLength(2)
      expect(cards[0].element.parentElement).toBe(cards[1].element.parentElement)
      expect(cards[0].text()).toContain('Monthly')
      expect(cards[1].text()).toContain('Starter')
    }
    expect(sections[1].text()).toContain('Buy with balance')
    await sections[1].get('article button').trigger('click')
    await flushPromises()
    expect(wrapper.vm.$router.currentRoute.value.fullPath).toBe('/subscribe?plan=7')
    wrapper.unmount()
  })

  // The site disables payments before an offer request completes. Its response must
  // not bring back online offers or interfere with the account's wallet catalog.
  it('discards late offers after payments are disabled', async () => {
    const pending = Promise.withResolvers<{ data: { id: number; name: string }[] }>()
    getPlans.mockReturnValue(pending.promise)
    const wrapper = await mountView(true)
    const signal = getPlans.mock.calls[0][0] as AbortSignal
    useAppStore().cachedPublicSettings = { payment_enabled: false } as PublicSettings
    await flushPromises()
    expect(signal.aborted).toBe(true)
    pending.resolve({ data: [{ id: 12, name: 'Stale offer' }] })
    await flushPromises()
    expect(wrapper.text()).not.toContain('Stale offer')
    expect(wrapper.text()).toContain('No plans are on sale right now.')
    expect(getCreditPacks).toHaveBeenCalledOnce()
    wrapper.unmount()
  })

  // A site with payments disabled still offers wallet purchases. Users should not see
  // a checkout request, a type selector or an empty message for the other catalog.
  it('allows balance offers even when online payment is disabled', async () => {
    getCreditPacks.mockResolvedValue({
      plans: [
        {
          id: 1,
          name: 'Starter',
          price: 5,
          total: 10,
          validity_days: 30,
          group_names: [],
          issued: 0,
          purchased: 0,
          daily_limit: 0,
          monthly_limit: 0,
        },
      ],
      packs: [],
    })
    const wrapper = await mountView()
    await flushPromises()
    expect(getPlans).not.toHaveBeenCalled()
    expect(wrapper.get('article button').text()).toBe('Buy with balance')
    expect(wrapper.find('[role=tab]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('No active subscriptions')
    wrapper.unmount()
  })

  // Active and pending records share one plan while another plan has its own active record.
  // The test protects one card per plan and the queued-pack indication.
  it('groups same-plan active and pending subscriptions into one chain card', async () => {
    mockGetMySubscriptions.mockResolvedValue([
      {
        id: 1,
        user_id: 7,
        plan_id: 101,
        starts_at: '2026-04-01T00:00:00Z',
        expires_at: '2026-05-01T00:00:00Z',
        status: 'active',
        daily_limit_usd: 10,
        weekly_limit_usd: null,
        monthly_limit_usd: null,
        daily_usage_usd: 3,
        weekly_usage_usd: 0,
        monthly_usage_usd: 0,
        daily_window_start: '2026-04-20T00:00:00Z',
        weekly_window_start: null,
        monthly_window_start: null,
        created_at: '2026-04-01T00:00:00Z',
        updated_at: '2026-04-01T00:00:00Z',
        plan: {
          id: 101,
          name: 'Plan Alpha',
          description: 'Alpha description',
          price: 10,
          features: [],
          validity_days: 30,
          validity_unit: 'day',
          daily_limit_usd: 10,
          weekly_limit_usd: null,
          monthly_limit_usd: null,
          for_sale: true,
          sort_order: 0,
        },
      },
      {
        id: 2,
        user_id: 7,
        plan_id: 101,
        starts_at: '2026-05-01T00:00:00Z',
        expires_at: '2026-05-31T00:00:00Z',
        status: 'pending',
        daily_limit_usd: 10,
        weekly_limit_usd: null,
        monthly_limit_usd: null,
        daily_usage_usd: 0,
        weekly_usage_usd: 0,
        monthly_usage_usd: 0,
        daily_window_start: null,
        weekly_window_start: null,
        monthly_window_start: null,
        created_at: '2026-04-10T00:00:00Z',
        updated_at: '2026-04-10T00:00:00Z',
        plan: {
          id: 101,
          name: 'Plan Alpha',
          description: 'Alpha description',
          price: 10,
          features: [],
          validity_days: 30,
          validity_unit: 'day',
          daily_limit_usd: 10,
          weekly_limit_usd: null,
          monthly_limit_usd: null,
          for_sale: true,
          sort_order: 0,
        },
      },
      {
        id: 3,
        user_id: 7,
        plan_id: 202,
        starts_at: '2026-04-15T00:00:00Z',
        expires_at: '2026-04-25T00:00:00Z',
        status: 'active',
        daily_limit_usd: null,
        weekly_limit_usd: 40,
        monthly_limit_usd: null,
        daily_usage_usd: 0,
        weekly_usage_usd: 8,
        monthly_usage_usd: 0,
        daily_window_start: null,
        weekly_window_start: '2026-04-18T00:00:00Z',
        monthly_window_start: null,
        created_at: '2026-04-15T00:00:00Z',
        updated_at: '2026-04-15T00:00:00Z',
        plan: {
          id: 202,
          name: 'Plan Beta',
          description: 'Beta description',
          price: 20,
          features: [],
          validity_days: 10,
          validity_unit: 'day',
          daily_limit_usd: null,
          weekly_limit_usd: 40,
          monthly_limit_usd: null,
          for_sale: true,
          sort_order: 0,
        },
      },
    ])

    const wrapper = await mountView()
    await flushPromises()

    const text = wrapper.text()
    expect(mockGetMySubscriptions).toHaveBeenCalledTimes(1)
    expect(text.match(/Plan Alpha/g)?.length).toBe(1)
    expect(text.match(/Plan Beta/g)?.length).toBe(1)
    expect(text).toMatch(/Queued 1|userSubscriptions\.queuedPacks/)
  })

  // The list controls eligibility even when both values round to the same display amount.
  it('uses the server decision at the 90 percent boundary', async () => {
    const now = Date.now()
    const subscription = {
      id: 9,
      user_id: 7,
      plan_id: 101,
      starts_at: new Date(now - 60 * 60 * 1000).toISOString(),
      expires_at: new Date(now + 24 * 60 * 60 * 1000).toISOString(),
      status: 'active',
      daily_limit_usd: 1,
      daily_usage_usd: 1,
      weekly_limit_usd: 10,
      weekly_usage_usd: 10,
      monthly_limit_usd: 100,
      monthly_usage_usd: 90,
      can_self_revoke: false,
      daily_window_start: new Date(now - 30 * 60 * 1000).toISOString(),
      weekly_window_start: new Date(now - 30 * 60 * 1000).toISOString(),
      monthly_window_start: new Date(now - 30 * 60 * 1000).toISOString(),
      created_at: new Date(now - 60 * 60 * 1000).toISOString(),
      updated_at: new Date(now - 60 * 60 * 1000).toISOString(),
      plan: {
        id: 101,
        name: 'Plan Alpha',
        description: '',
        price: 10,
        features: [],
        validity_days: 30,
        validity_unit: 'day',
        daily_limit_usd: 1,
        weekly_limit_usd: 10,
        monthly_limit_usd: 100,
        for_sale: true,
        sort_order: 0,
      },
    }
    mockGetMySubscriptions.mockResolvedValue([subscription])

    const wrapper = await mountView()
    await flushPromises()
    expect(wrapper.find('[data-testid="revoke-subscription"]').exists()).toBe(false)

    await wrapper.unmount()
    mockGetMySubscriptions.mockResolvedValue([
      { ...subscription, monthly_usage_usd: 90.0000000001, can_self_revoke: true },
      { ...subscription, id: 10, status: 'pending' },
    ])
    const eligibleWrapper = await mountView()
    await flushPromises()
    expect(eligibleWrapper.text()).toContain('>90%')
    await eligibleWrapper.get('[data-testid="revoke-subscription"]').trigger('click')
    expect(eligibleWrapper.get('[data-testid="revoke-dialog-message"]').text()).toContain(
      'Queued pack will start immediately.',
    )
    await eligibleWrapper.get('[data-testid="revoke-dialog-cancel"]').trigger('click')
    expect(mockRevokeOwnSubscription).not.toHaveBeenCalled()
  })

  // A revocation request remains pending after user confirmation. The test protects the
  // selected subscription identity, busy confirmation controls, and omission of duplicate
  // mutation requests.
  it('requires confirmation and prevents duplicate revoke submissions', async () => {
    const now = Date.now()
    mockGetMySubscriptions.mockResolvedValue([
      {
        id: 12,
        user_id: 7,
        plan_id: 303,
        starts_at: new Date(now - 60 * 60 * 1000).toISOString(),
        expires_at: new Date(now + 24 * 60 * 60 * 1000).toISOString(),
        status: 'active',
        daily_limit_usd: null,
        daily_usage_usd: 0,
        weekly_limit_usd: null,
        weekly_usage_usd: 0,
        monthly_limit_usd: 50,
        monthly_usage_usd: 50,
        can_self_revoke: true,
        daily_window_start: null,
        weekly_window_start: null,
        monthly_window_start: new Date(now - 30 * 60 * 1000).toISOString(),
        created_at: new Date(now - 60 * 60 * 1000).toISOString(),
        updated_at: new Date(now - 60 * 60 * 1000).toISOString(),
        plan: {
          id: 303,
          name: 'Plan Gamma',
          description: '',
          price: 10,
          features: [],
          validity_days: 30,
          validity_unit: 'day',
          daily_limit_usd: null,
          weekly_limit_usd: null,
          monthly_limit_usd: 50,
          for_sale: true,
          sort_order: 0,
        },
      },
    ])
    let resolveRevoke!: (value: {
      revoked_subscription_id: number /* Revoked subscription record identity. */
      replacement_subscription_id:
        | number
        | null /* Replacement record identity; null indicates that the server activated no queued subscription after revocation. */
      rebound_api_key_count: number /* Number of rebound API keys. */
    }) => void
    mockRevokeOwnSubscription.mockReturnValue(
      new Promise((resolve) => {
        resolveRevoke = resolve
      }),
    )

    const wrapper = await mountView()
    await flushPromises()
    await wrapper.get('[data-testid="revoke-subscription"]').trigger('click')
    const dialog = wrapper.get('[data-testid="revoke-dialog"]')
    expect(dialog.text()).toContain('No queued pack will replace this plan.')

    await wrapper.get('[data-testid="revoke-dialog-confirm"]').trigger('click')
    await wrapper.vm.$nextTick()
    expect(mockRevokeOwnSubscription).toHaveBeenCalledTimes(1)
    expect(mockRevokeOwnSubscription).toHaveBeenCalledWith(12)
    expect(
      wrapper.get('[data-testid="revoke-dialog-confirm"]').attributes('disabled'),
    ).toBeDefined()

    await wrapper.get('[data-testid="revoke-dialog-confirm"]').trigger('click')
    expect(mockRevokeOwnSubscription).toHaveBeenCalledTimes(1)
    resolveRevoke({
      revoked_subscription_id: 12,
      replacement_subscription_id: null,
      rebound_api_key_count: 0,
    })
    await flushPromises()
  })
})
