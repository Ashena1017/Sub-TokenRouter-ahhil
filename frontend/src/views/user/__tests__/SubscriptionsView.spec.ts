import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createRouter, createMemoryHistory } from 'vue-router'
import type { PublicSettings } from '@/api/settings.types'
import { useAppStore } from '@/stores/app'
import { formatDateTime } from '@/utils/format'
import en from '@/i18n/locales/en'
import SubscriptionsView from '../SubscriptionsView.vue'

// SubscriptionsView.spec.ts checks the combined catalog, reset cards and self-service revocation
// through the production page. Real stores and routing surround mocked subscription
// requests, while a controllable confirmation shell verifies eligibility, required
// confirmation, and duplicate-submit prevention.

// Subscription request mocks independently control list retrieval, active-store refresh, and
// the self-revocation mutation used by confirmation scenarios.
const mockGetMySubscriptions = vi.fn()
const mockGetActiveSubscriptions = vi.fn()
const mockRevokeOwnSubscription = vi.fn()

// The wallet and checkout can return overlapping identifiers and resolve in either order.
const { getCreditPacks, getPlans, useResetCard } = vi.hoisted(() => ({
  getCreditPacks: vi.fn(),
  getPlans: vi.fn(),
  useResetCard: vi.fn(),
}))
vi.mock('@/api/creditPacks', () => ({ getCreditPacks, useResetCard }))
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

// The purchased allowance shares its record number with a regular subscription.
// Its counters retain more precision than the amounts on the page.
const holding = {
  id: 7,
  plan_id: 32,
  name: 'Starter',
  group_names: [],
  price: 5,
  total: 30,
  daily_limit: 5,
  weekly_limit: 12,
  monthly_limit: 20,
  used: 7.12345678,
  daily_used: 1.0000789,
  weekly_used: 4.123456,
  weekly_reset_at: '2097-01-08T12:18:37Z',
  monthly_used: 6.7654321,
  available: 3.9999211,
  starts_at: '2020-01-01T00:00:00Z',
  expires_at: '2099-01-01T00:00:00Z',
}
const regular = {
  id: 7,
  plan_id: 42,
  plan: { name: 'Monthly' },
  starts_at: holding.starts_at,
  expires_at: holding.expires_at,
  status: 'active',
  daily_usage_usd: 0.002346,
  daily_limit_usd: 10,
}
const targetedCard = {
  id: 105,
  card_type: 'full',
  kind: 'credit_pack',
  grant_id: holding.id,
  plan_name: holding.name,
  reset_total: false,
  expires_at: '2098-02-28T16:25:39Z',
}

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
              <slot />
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
    useResetCard.mockReset()
  })

  // A card can be saved for later. Confirming it submits just the selected
  // card number and reloads both subscription grants and the remaining cards.
  it('spends a reset card only after the owner confirms it', async () => {
    mockGetMySubscriptions.mockResolvedValue([regular])
    getCreditPacks.mockResolvedValueOnce({
      plans: [],
      packs: [holding, { ...holding, id: 8 }],
      reset_cards: [targetedCard],
    })
    useResetCard.mockResolvedValueOnce({ subscriptions: 0, credit_packs: 1 })
    const page = await mountView()
    await flushPromises()
    expect(page.findAll('h2').map((heading) => heading.text())).toEqual([
      'Purchased plans',
      'Available plans',
    ])
    const [subscription, pack, otherPack] = page.findAll('article')
    expect(subscription.text()).not.toContain('Use reset card')
    expect(otherPack.text()).not.toContain('Use reset card')
    expect(otherPack.find('time').exists()).toBe(false)
    expect(pack.get('time').text()).toBe(
      `Full plan reset card · Expires ${formatDateTime(targetedCard.expires_at)}`,
    )
    expect(pack.get('time').attributes('datetime')).toBe(targetedCard.expires_at)
    const button = pack.get('header button')
    expect(button.text()).toBe('Use reset card')
    expect(button.element.nextElementSibling?.textContent).toContain('Available now $3.9999')
    await button.trigger('click')
    expect(page.get('[data-testid="revoke-dialog-message"]').text()).toContain('Starter #7')
    expect(page.get('[data-testid="revoke-dialog"]').text()).toContain('Expires')
    expect(page.find('input[type="radio"]').exists()).toBe(false)
    await page.get('[data-testid="revoke-dialog-cancel"]').trigger('click')
    expect(useResetCard).not.toHaveBeenCalled()
    await button.trigger('click')
    await page.get('[data-testid="revoke-dialog-confirm"]').trigger('click')
    await flushPromises()
    expect(useResetCard).toHaveBeenCalledWith(105)
    expect(useResetCard).toHaveBeenCalledTimes(1)
    expect(mockGetMySubscriptions).toHaveBeenCalledTimes(2)
    expect(page.text()).not.toContain('Use reset card')
  })

  // Several grants receive independent cards in one issue. Redeeming the
  // earliest card for one pack leaves the other grants' cards available.
  it('keeps cards separate for each grant and spends the selected pack card', async () => {
    const capped = { ...holding, daily_used: 5, available: 0 }
    const earlier = {
      ...targetedCard,
      id: 106,
      reset_total: true,
      expires_at: '2097-01-01T00:00:00Z',
    }
    const otherCard = { ...targetedCard, id: 107, grant_id: 8 }
    const regularCard = { ...targetedCard, id: 108, kind: 'subscription', plan_name: 'Monthly' }
    mockGetMySubscriptions.mockResolvedValue([regular])
    getCreditPacks
      .mockResolvedValueOnce({
        plans: [],
        packs: [capped, { ...holding, id: 8 }],
        reset_cards: [earlier, targetedCard, otherCard, regularCard],
      })
      .mockResolvedValue({
        plans: [],
        packs: [holding, { ...holding, id: 8 }],
        reset_cards: [targetedCard, otherCard, regularCard],
      })
    useResetCard.mockResolvedValue({ subscriptions: 0, credit_packs: 1 })
    const page = await mountView()
    await flushPromises()
    const [subscription, pack, otherPack] = page.findAll('article')
    expect(subscription.get('header button').text()).toBe('Use reset card')
    expect(pack.text()).toContain('Period limit reached')
    expect(pack.findAll('time').map((entry) => entry.attributes('datetime'))).toEqual([
      earlier.expires_at,
      targetedCard.expires_at,
    ])
    await pack.get('header button').trigger('click')
    const choices = page.findAll<HTMLInputElement>('input[type="radio"]')
    expect(choices).toHaveLength(2)
    expect(choices[0].element.checked).toBe(true)
    const message = page.get('[data-testid="revoke-dialog-message"]')
    expect(message.text()).toContain('Starter #7')
    expect(message.text()).toContain('restore the full credit amount')
    expect(message.text()).not.toContain('Monthly')
    expect(useResetCard).not.toHaveBeenCalled()
    await page.get('[data-testid="revoke-dialog-confirm"]').trigger('click')
    await flushPromises()
    expect(useResetCard).toHaveBeenCalledWith(earlier.id)
    expect(subscription.find('header button').exists()).toBe(true)
    expect(otherPack.find('header button').exists()).toBe(true)
    expect(pack.get('header button').text()).toBe('Use reset card')
  })

  // Separate weekly cards share a deadline across two catalogs. Each is shown
  // on its own grant, while uncapped grants and expired cards stay out.
  it('lists weekly deadlines on eligible plans before confirmation and explains the selected scope', async () => {
    const weekly = {
      ...targetedCard,
      id: 106,
      card_type: 'weekly',
      expires_at: '2097-01-10T04:05:23Z',
    }
    mockGetMySubscriptions.mockResolvedValue([{ ...regular, weekly_limit_usd: 8 }])
    getCreditPacks.mockResolvedValue({
      plans: [],
      packs: [holding, { ...holding, id: 8, weekly_limit: 0, weekly_reset_at: undefined }],
      reset_cards: [
        weekly,
        targetedCard,
        { ...weekly, id: 107, expires_at: holding.starts_at },
        { ...weekly, id: 108, kind: 'subscription', plan_name: 'Monthly' },
      ],
    })
    const page = await mountView()
    await flushPromises()
    const [subscription, pack, uncapped] = page.findAll('article')
    const deadline = `Weekly reset card · Expires ${formatDateTime(weekly.expires_at)}`
    expect(subscription.get('time').text()).toBe(deadline)
    expect(pack.findAll('time').map((entry) => entry.text())).toEqual([
      deadline,
      `Full plan reset card · Expires ${formatDateTime(targetedCard.expires_at)}`,
    ])
    expect(uncapped.find('time').exists()).toBe(false)
    expect(uncapped.find('header button').exists()).toBe(false)
    await subscription.get('header button').trigger('click')
    const dialog = page.get('[data-testid="revoke-dialog"]')
    expect(dialog.text()).toContain('Weekly reset card')
    expect(dialog.text()).toContain('Monthly #7')
    expect(dialog.text()).toContain('Daily, monthly and lifetime usage stay unchanged')
    expect(dialog.text()).toContain(formatDateTime(weekly.expires_at))
    expect(useResetCard).not.toHaveBeenCalled()
  })

  // A stale response may still include an old shared card. Neither grant
  // offers it, so a cached identifier cannot initiate a broad reset.
  it('hides historical shared cards from every grant', async () => {
    mockGetMySubscriptions.mockResolvedValue([regular])
    getCreditPacks.mockResolvedValue({
      plans: [],
      packs: [holding],
      reset_cards: [{ ...targetedCard, kind: 'all', grant_id: 0 }],
    })
    const page = await mountView()
    await flushPromises()
    expect(page.findAll('article header button')).toHaveLength(0)
    expect(useResetCard).not.toHaveBeenCalled()
  })

  // A regular grant has the same ID as a credit pack. Its reset button follows
  // the active record and must not appear on a queued renewal or the pack.
  it('matches a regular card by active subscription record', async () => {
    mockGetMySubscriptions.mockResolvedValue([
      regular,
      { ...regular, id: 8, plan_id: 43, status: 'pending' },
    ])
    getCreditPacks.mockResolvedValue({
      plans: [],
      packs: [holding],
      reset_cards: [{ ...targetedCard, kind: 'subscription', plan_name: 'Monthly' }],
    })
    const page = await mountView()
    await flushPromises()
    expect(page.findAll('article header button')).toHaveLength(1)
    await page.get('article header button').trigger('click')
    expect(page.get('[data-testid="revoke-dialog-message"]').text()).toContain('Monthly #7')
  })

  // A targeted card can restore a depleted grant while it is active. Revoked,
  // future and expired grants have no usable quota windows and hide the action.
  it('keeps exhausted grants eligible but hides reset actions outside their lifetime', async () => {
    getCreditPacks.mockResolvedValue({
      plans: [],
      packs: [
        { ...holding, used: holding.total, available: 0 },
        { ...holding, id: 8, revoked_at: holding.starts_at, available: 0 },
        { ...holding, id: 9, expires_at: '2021-01-01T00:00:00Z', available: 0 },
        { ...holding, id: 10, starts_at: '2098-01-01T00:00:00Z', available: 0 },
      ],
      reset_cards: [{ ...targetedCard, reset_total: true }],
    })
    const page = await mountView()
    await flushPromises()
    expect(page.findAll('article header button')).toHaveLength(1)
    expect(page.get('article').text()).toContain('Used up')
    expect(page.get('article').get('button').text()).toBe('Use reset card')
  })

  // Lifetime credit and the current period cover different consumption. Both
  // grant types cap counters at four decimals, while sale prices keep their precision.
  it('shows lifetime usage separately from remaining and period credit', async () => {
    mockGetMySubscriptions.mockResolvedValue([regular])
    getCreditPacks.mockResolvedValue({
      plans: [{ ...holding, price: 5.12345678, validity_days: 30, issued: 1, purchased: 1 }],
      packs: [holding],
    })
    const page = await mountView()
    await flushPromises()
    const [subscription, pack, offer] = page.findAll('article')
    expect(subscription.text()).toContain('Lifetime quotaUnlimited')
    expect(subscription.text()).toContain('$0.0023')
    expect(pack.text()).toContain('Lifetime quotaUsed $7.1235 / $30.00')
    expect(pack.text()).toContain('Remaining credit$22.8765')
    expect(pack.text()).toContain('$1.0001 / $5.00')
    expect(pack.text()).toContain('$4.1235 / $12.00')
    expect(pack.text()).toContain(`Weekly quota resets ${formatDateTime(holding.weekly_reset_at)}`)
    expect(pack.text()).toContain('$6.7654 / $20.00')
    expect(pack.text()).not.toMatch(/\$\d+\.\d{5}/)
    expect(offer.text()).toContain('$5.12345678')
    expect(page.find('article header button').exists()).toBe(false)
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
      weekly_limit: 0,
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
          weekly_used: 0,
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
          weekly_limit: 0,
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
