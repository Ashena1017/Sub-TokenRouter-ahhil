import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import zh from '@/i18n/locales/zh'
import SubscriptionsView from '../SubscriptionsView.vue'

// SubscriptionsView.spec.ts gives two kinds of subscriptions identical numeric
// IDs. The real pack adapter submits to a recording transport. Table and dialog
// stubs expose their slots so tests can select plans and confirm maintenance
// through the controls that administrators see.

enableAutoUnmount(afterEach)

// The regular subscription adapter and pack transport keep separate call histories.
const { get, post, getPlans, assign, revoke, showError } = vi.hoisted(() => ({
  get: vi.fn(),
  post: vi.fn(),
  getPlans: vi.fn(),
  assign: vi.fn(),
  revoke: vi.fn(),
  showError: vi.fn(),
}))
vi.mock('@/api/client', () => ({ apiClient: { get, post } }))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    payment: { getPlans },
    subscriptions: { assign, revoke },
    usage: { searchUsers: async () => [{ id: 77, email: 'buyer@example.test' }] },
  },
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess: vi.fn() }) }))

// Both catalogs reuse plan 9, and both histories contain grant 23 for the same user.
const pack = {
  id: 9,
  name: '轻量包',
  revision: 4,
  validity_days: 7,
  daily_limit: 2,
  weekly_limit: 6,
  monthly_limit: 8,
  total: 10,
  issued: 2,
  issuance_limit: 3,
  group_names: ['测试组'],
  enabled: true,
}
const grant = {
  id: 23,
  plan_id: 9,
  user_id: 77,
  email: 'buyer@example.test',
  status: 'active',
  starts_at: '2026-01-01T00:00:00Z',
  expires_at: '2032-01-01T00:00:00Z',
}
const records = [
  { ...grant, kind: 'subscription', plan_name: '常规月卡' },
  {
    ...grant,
    kind: 'credit_pack',
    plan_name: '轻量包',
    assigned_by: 11,
    total: 10,
    used: 4,
    available: 1,
    daily_limit_usd: 2,
    daily_usage_usd: 1,
    weekly_limit_usd: 6,
    weekly_usage_usd: 3,
    monthly_limit_usd: 8,
    monthly_usage_usd: 4,
  },
]

// mountPage exposes the table's real row keys and scoped cells to the tests.
// Dialog shells render the same confirmation contents without animated portals.
function mountPage() {
  return mount(SubscriptionsView, {
    global: {
      plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh } })],
      stubs: {
        Icon: true,
        UserAvatar: true,
        Pagination: true,
        RouterLink: true,
        teleport: true,
        AppLayout: { template: '<main><slot /></main>' },
        TablePageLayout: { template: '<div><slot name="filters"/><slot name="table"/></div>' },
        DataTable: {
          props: ['data', 'rowKey'],
          template: `<section><article v-for="row in data" :key="rowKey(row)" :data-row="rowKey(row)">
            <slot name="cell-group" :row="row"/><slot name="cell-usage" :row="row"/>
            <slot name="cell-actions" :row="row"/></article></section>`,
        },
        FilterDropdown: { template: '<div><slot/></div>' },
        FilterField: { template: '<div><slot/></div>' },
        FilterOptions: true,
        MotionTransition: { template: '<div><slot /></div>' },
        BaseDialog: {
          props: ['show'],
          template: '<div v-if="show" role="dialog"><slot/><slot name="footer"/></div>',
        },
        Select: {
          props: ['options', 'modelValue'],
          template: `<select :value="modelValue" @change="$emit('update:modelValue', $event.target.value); $emit('change', $event.target.value)">
            <option v-for="option in options" :value="option.value" :disabled="option.disabled">{{option.label}}</option></select>`,
        },
      },
    },
  })
}

// openAssignment selects a recipient through the debounced search. It advances
// only the delay used by the input and waits for the suggestions before selection.
async function openAssignment() {
  const page = mountPage()
  await flushPromises()
  await page.get('button.btn-primary').trigger('click')
  await flushPromises()
  const search = page.get('[data-assign-user-search] input')
  await search.trigger('focus')
  await search.setValue('buyer')
  await vi.advanceTimersByTimeAsync(310)
  await page.get('[data-assign-user-search] .dropdown-item').trigger('click')
  return page
}

describe('administrator subscription records', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    localStorage.setItem('auth_user', JSON.stringify({ id: 11 }))
    getPlans.mockResolvedValue({ data: [{ id: 9, name: '常规月卡' }] })
    get.mockImplementation(async (url: string) => ({
      data: url.endsWith('/records')
        ? { items: records, total: 2, pages: 1 }
        : [pack, { ...pack, id: 10, issued: 3 }],
    }))
  })
  afterEach(() => {
    vi.useRealTimers()
    localStorage.removeItem('auth_user')
  })

  // The two catalogs reuse a plan ID. The assignment form must submit the
  // displayed pack revision and preserve its retry key after a transport timeout.
  it('picks the right plan and retries one free grant', async () => {
    const page = await openAssignment()
    expect(page.get('[data-row="subscription:23"]').text()).toContain('常规月卡')
    const issued = page.get('[data-row="credit_pack:23"]').text()
    expect(issued).toContain('管理员 #11 分配')
    expect(issued).toContain('总剩余')
    expect(issued).toContain('本周已用 $3.00 / $6.00')
    expect(issued).toContain('当前可用')
    expect(page.get('option[value="credit_pack:10"]').attributes('disabled')).toBeDefined()
    await page.get('select').setValue('credit_pack:9')
    expect(page.text()).toContain('不占个人限购次数')
    expect(page.text()).toContain('周限额（7 天）: $6.00')
    expect(page.get<HTMLInputElement>('[type="number"]').element.value).toBe('7')
    post.mockRejectedValueOnce(new Error('timeout')).mockResolvedValue({ data: { id: 24 } })
    await page.get('#assign-subscription-form').trigger('submit')
    await flushPromises()
    await page.get('#assign-subscription-form').trigger('submit')
    await flushPromises()
    expect(post).toHaveBeenCalledTimes(2)
    expect(post).toHaveBeenCalledWith(
      '/admin/subscriptions/credit-packs/assign',
      { user_id: 77, plan_id: 9, revision: 4, validity_days: 7 },
      { headers: { 'Idempotency-Key': expect.any(String) } },
    )
    expect(post.mock.calls[0][2]).toEqual(post.mock.calls[1][2])
    expect(assign).not.toHaveBeenCalled()
  })

  it('clears the previous recipient before the next search finishes', async () => {
    const page = await openAssignment()
    await page.get('select').setValue('credit_pack:9')
    await page.get('[data-assign-user-search] input').setValue('other')
    await page.get('#assign-subscription-form').trigger('submit')
    expect(showError).toHaveBeenCalledWith('请选择用户')
    expect(post).not.toHaveBeenCalled()
    expect(assign).not.toHaveBeenCalled()
  })

  it('can grant a pack when the regular plan catalog is unavailable', async () => {
    getPlans.mockRejectedValue(new Error('catalog unavailable'))
    const page = await openAssignment()
    expect(page.find('option[value="subscription:9"]').exists()).toBe(false)
    await page.get('select').setValue('credit_pack:9')
    post.mockResolvedValue({ data: { id: 24 } })
    await page.get('#assign-subscription-form').trigger('submit')
    await flushPromises()
    expect(post).toHaveBeenCalledWith(
      '/admin/subscriptions/credit-packs/assign',
      { user_id: 77, plan_id: 9, revision: 4, validity_days: 7 },
      expect.any(Object),
    )
    expect(assign).not.toHaveBeenCalled()
  })

  // Selecting a regular plan after a pack must drop the pack revision.
  // The existing regular assignment endpoint receives the selected user and duration.
  it('keeps regular subscription assignment separate', async () => {
    const page = await openAssignment()
    await page.get('select').setValue('credit_pack:9')
    await page.get('select').setValue('subscription:9')
    await page.get('#assign-subscription-form').trigger('submit')
    await flushPromises()
    expect(assign).toHaveBeenCalledWith({ user_id: 77, plan_id: 9, validity_days: 30 })
    expect(post).not.toHaveBeenCalled()
  })

  // Toolbar actions are independent of the table selection. Cancelling an immediate
  // reset sends nothing, and a fresh confirmation starts with lifetime credit protected.
  it('separates immediate site-wide resets from optional cards', async () => {
    const page = mountPage()
    await flushPromises()
    const toolbar = page.findAll('button')
    const reset = toolbar.find((button) => button.text() === '一键重置配额')!
    await reset.trigger('click')
    expect(page.get('[role="dialog"]').text()).toContain('不受筛选和分页限制')
    await page.get('[role="dialog"] input').setValue(true)
    await page.get('[role="dialog"] .btn-secondary').trigger('click')
    expect(post).not.toHaveBeenCalled()
    await reset.trigger('click')
    expect(page.get<HTMLInputElement>('[role="dialog"] input').element.checked).toBe(false)
    post
      .mockRejectedValueOnce(new Error('timeout'))
      .mockResolvedValueOnce({ data: { subscriptions: 2, credit_packs: 3 } })
    await page.get('[role="dialog"] .btn-danger').trigger('click')
    await flushPromises()
    expect(showError).toHaveBeenCalled()
    await page.get('[role="dialog"] .btn-danger').trigger('click')
    await flushPromises()
    expect(post).toHaveBeenLastCalledWith(
      '/admin/subscriptions/reset-all-quotas',
      { confirm: true, reset_total: false },
      expect.objectContaining({ headers: { 'Idempotency-Key': expect.any(String) } }),
    )
    expect(post.mock.calls[0][2]).toEqual(post.mock.calls[1][2])
    await toolbar.find((button) => button.text() === '全站发卡')!.trigger('click')
    expect(page.get('[role="dialog"]').text()).toContain('每份生效套餐各发一张')
    expect(page.get('[role="dialog"]').text()).toContain('每张卡仅重置绑定的那份套餐')
    post.mockResolvedValueOnce({ data: { issued: 2 } })
    await page.get('[role="dialog"] input[type=checkbox]').setValue(true)
    await page.get('[role="dialog"] .btn-danger').trigger('click')
    await flushPromises()
    expect(post).toHaveBeenLastCalledWith(
      '/admin/subscriptions/reset-cards',
      { confirm: true, kind: 'all', card_type: 'full', reset_total: true },
      expect.any(Object),
    )
  })

  // Both rows share a numeric ID. Issuing a card between adjustment and
  // immediate reset always sends the selected row's own catalog and grant ID.
  it('issues cards for specific grants in either catalog', async () => {
    const page = mountPage()
    await flushPromises()
    post.mockResolvedValue({ data: { issued: 1 } })
    for (const kind of ['credit_pack', 'subscription']) {
      const buttons = page.get(`[data-row="${kind}:23"]`).findAll('button')
      expect(buttons.slice(0, 3).map((button) => button.text())).toEqual([
        '调整',
        '发重置卡',
        '重置配额',
      ])
      await buttons[1].trigger('click')
      const dialog = page.get('[role="dialog"]')
      expect(dialog.text()).toContain('buyer@example.test')
      expect(dialog.text()).toContain('#23')
      expect(dialog.find('[type=checkbox]').exists()).toBe(kind === 'credit_pack')
      expect(dialog.get<HTMLInputElement>('[value=weekly]').element.disabled).toBe(
        kind === 'subscription',
      )
      if (kind === 'credit_pack') await dialog.get('[type=checkbox]').setValue(true)
      await dialog.get('.btn-primary').trigger('click')
      await flushPromises()
      expect(post).toHaveBeenLastCalledWith(
        '/admin/subscriptions/reset-cards',
        {
          kind,
          confirm: true,
          grant_id: 23,
          card_type: 'full',
          reset_total: kind === 'credit_pack',
        },
        expect.any(Object),
      )
    }
  })

  // Switching card types must clear lifetime permission for either scope.
  // Opening the next issue starts with a full card and no extra permission.
  it('issues weekly cards for a specific pack and for eligible grants site-wide', async () => {
    const page = mountPage()
    await flushPromises()
    post.mockResolvedValue({ data: { issued: 1 } })
    const targeted = page.get('[data-row="credit_pack:23"]').findAll('button')[1]
    const siteWide = page.findAll('button').find((button) => button.text() === '全站发卡')!
    for (const action of [targeted, siteWide]) {
      await action.trigger('click')
      const dialog = page.get('[role="dialog"]')
      expect(dialog.get<HTMLInputElement>('[value=full]').element.checked).toBe(true)
      await dialog.get('[type=checkbox]').setValue(true)
      await dialog.get('[value=weekly]').setValue()
      expect(dialog.text()).toContain('只清零周用量')
      expect(dialog.find('[type=checkbox]').exists()).toBe(false)
      await dialog.get('[value=full]').setValue()
      expect(dialog.get<HTMLInputElement>('[type=checkbox]').element.checked).toBe(false)
      await dialog.get('[value=weekly]').setValue()
      if (action === siteWide)
        expect(dialog.text()).toContain('每份设有周限额的生效套餐各发一张周限重置卡')
      await dialog.get(action === siteWide ? '.btn-danger' : '.btn-primary').trigger('click')
      await flushPromises()
      expect(post).toHaveBeenLastCalledWith(
        '/admin/subscriptions/reset-cards',
        {
          ...(action === siteWide ? { kind: 'all' } : { kind: 'credit_pack', grant_id: 23 }),
          confirm: true,
          card_type: 'weekly',
          reset_total: false,
        },
        expect.any(Object),
      )
    }
  })

  // Reusing a grant ID across rows must not redirect a pack command to
  // regular subscriptions. Restoring lifetime credit requires a separate confirmation.
  it('targets a pack by its issued ID and resets lifetime usage only on request', async () => {
    const page = mountPage()
    await flushPromises()
    const buttons = page.get('[data-row="credit_pack:23"]').findAll('button')
    for (const full of [true, false]) {
      await buttons[2].trigger('click')
      const checkbox = page.get<HTMLInputElement>('[role="dialog"] input[type=checkbox]')
      expect(checkbox.element.checked).toBe(false)
      if (full) await checkbox.setValue(true)
      await page.get('[role="dialog"] button.btn-primary').trigger('click')
      await flushPromises()
      expect(post).toHaveBeenLastCalledWith(
        '/admin/subscriptions/credit-packs/23/manage',
        { action: 'reset', reset_total: full },
        expect.any(Object),
      )
    }
    await buttons[3].trigger('click')
    await page.get('[role="dialog"] button.btn-danger').trigger('click')
    await flushPromises()
    expect(post).toHaveBeenLastCalledWith(
      '/admin/subscriptions/credit-packs/23/manage',
      { action: 'revoke' },
      expect.any(Object),
    )
    expect(revoke).not.toHaveBeenCalled()
  })
})
