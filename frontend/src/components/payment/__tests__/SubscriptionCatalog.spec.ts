import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import creditPacks from '@/i18n/locales/zh/creditPacks'
import SubscriptionCatalog from '../SubscriptionCatalog.vue'

// SubscriptionCatalog.spec.ts exercises the buyer's sale offers, balance confirmations
// and retry identity. The production adapter runs against a stubbed transport so the
// tests can inspect the request fields and the account refresh after each attempt.

enableAutoUnmount(afterEach)

const { get, post, refreshUser, showError, showSuccess } = vi.hoisted(() => ({
  get: vi.fn(),
  post: vi.fn(),
  refreshUser: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
}))

vi.mock('@/api/client', () => ({ apiClient: { get, post } }))
vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ user: { id: 7, balance: 10 }, refreshUser }),
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess, showError }) }))

const plan = {
  id: 42,
  revision: 2,
  name: '轻量包',
  price: 5,
  total: 12,
  daily_limit: 1,
  weekly_limit: 5,
  monthly_limit: 8,
  purchase_limit: 2,
  purchased: 1,
  issuance_limit: 10,
  issued: 9,
  validity_days: 30,
  enabled: true,
  group_ids: [11],
  group_names: ['测试分组'],
}

function mountPanel() {
  const i18n = createI18n({
    legacy: false,
    locale: 'zh',
    messages: {
      zh: {
        creditPacks,
        common: {
          refresh: '刷新',
          loading: '加载中',
          cancel: '取消',
          confirm: '确定',
          processing: '处理中',
        },
      },
    },
  })
  return mount(SubscriptionCatalog, {
    global: {
      plugins: [i18n],
      stubs: {
        Icon: true,
        BaseDialog: {
          props: ['show'],
          template: '<div v-if="show" role="dialog"><slot /><slot name="footer" /></div>',
        },
      },
    },
  })
}

describe('SubscriptionCatalog', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    localStorage.setItem('auth_user', JSON.stringify({ id: 7 }))
    get.mockResolvedValue({ data: { plans: [plan], packs: [] } })
  })

  afterEach(() => localStorage.removeItem('auth_user'))

  // A revoked manual grant stays in the recipient's history. Its source and
  // revocation must replace the paid price and ordinary expiry messages.
  it('identifies a revoked administrator grant without displaying a purchase price', async () => {
    get.mockResolvedValue({
      data: {
        plans: [],
        packs: [
          {
            ...plan,
            granted: true,
            price: 0,
            expires_at: '2020-03-01T00:00:00Z',
            revoked_at: '2020-02-01T00:00:00Z',
            used: 3,
            daily_used: 0,
            weekly_used: 0,
            monthly_used: 0,
            available: 0,
          },
        ],
      },
    })
    const panel = mountPanel()
    await flushPromises()
    const grant = panel.get('article').text()
    expect(grant).toContain('管理员分配')
    expect(grant).toContain('已撤销')
    expect(grant).not.toContain('购买价格')
    expect(grant).not.toContain('已到期')
  })

  it('shows stock and distinguishes sold out, personal limits and insufficient balance', async () => {
    get.mockResolvedValue({
      data: {
        plans: [
          { ...plan, issued: 10 },
          { ...plan, id: 43, purchased: 2 },
          { ...plan, id: 44, price: 11 },
          { ...plan, id: 45, purchase_limit: 0, issuance_limit: 0 },
        ],
        packs: [],
      },
    })
    const panel = mountPanel()
    await flushPromises()
    const buttons = panel.findAll('article button')
    expect(buttons.map((button) => button.text())).toEqual([
      '已售罄',
      '已达个人限购次数',
      '账户余额不足',
      '余额购买',
    ])
    expect(buttons.map((button) => button.element.hasAttribute('disabled'))).toEqual([
      true,
      true,
      true,
      false,
    ])
    expect(panel.text()).toContain('剩余 0 份')
    expect(panel.text()).toContain('已购 1 / 不限')
    expect(post).not.toHaveBeenCalled()
  })

  it('confirms the terms and reuses the same purchase ID after an ambiguous failure', async () => {
    post.mockRejectedValueOnce(new Error('timeout')).mockResolvedValue({ data: { id: 71 } })
    const panel = mountPanel()
    await flushPromises()
    expect(panel.text()).toContain('剩余 1 份')
    await panel.get('article button').trigger('click')
    expect(panel.get('[role=dialog]').text()).toContain('测试分组')
    expect(panel.get('[role=dialog]').text()).toContain('周限额（7 天）: $5.00')
    expect(panel.get('[role=dialog]').text()).toContain('每满 7 天刷新')
    expect(post).not.toHaveBeenCalled()
    await panel.get('[role=dialog] .btn-primary').trigger('click')
    await flushPromises()
    expect(showError).toHaveBeenCalledOnce()
    await panel.get('article button').trigger('click')
    get.mockResolvedValue({
      data: {
        plans: [{ ...plan, issued: 10, purchased: 2 }],
        packs: [
          {
            ...plan,
            id: 71,
            available: 1,
            used: 0,
            daily_used: 0,
            weekly_used: 0,
            monthly_used: 0,
            expires_at: '2028-01-01T00:00:00Z',
          },
        ],
      },
    })
    await panel.get('[role=dialog] .btn-primary').trigger('click')
    await flushPromises()
    expect(post).toHaveBeenCalledTimes(2)
    expect(post.mock.calls[0]).toEqual([
      '/subscriptions/credit-packs/purchase',
      {
        plan_id: 42,
        revision: 2,
        purchase_id: expect.stringMatching(/^[a-zA-Z0-9._:-]{8,128}$/),
      },
    ])
    expect(post.mock.calls[1]).toEqual(post.mock.calls[0])
    expect(showSuccess).toHaveBeenCalledOnce()
    expect(refreshUser).toHaveBeenCalledTimes(3)
    expect(panel.text()).toContain('#71')
    expect(panel.get('article button').text()).toBe('已售罄')
  })
})
