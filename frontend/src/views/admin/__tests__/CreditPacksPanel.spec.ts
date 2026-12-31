import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import creditPacks from '@/i18n/locales/zh/creditPacks'
import CreditPacksPanel from '../CreditPacksPanel.vue'

// CreditPacksPanel.spec.ts verifies the administrator's issuance controls and
// the editable fields sent by the API adapter for new and existing plans. The
// tests distinguish an unlimited weekly allowance from a fractional ceiling.

enableAutoUnmount(afterEach)

const { get, post, put, showSuccess } = vi.hoisted(() => ({
  get: vi.fn(),
  post: vi.fn(),
  put: vi.fn(),
  showSuccess: vi.fn(),
}))
vi.mock('@/api/client', () => ({ apiClient: { get, post, put } }))
vi.mock('@/api/admin/groups', () => ({ getOptions: async () => [{ id: 11, name: '分组 A' }] }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess }) }))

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
  purchased: 0,
  issuance_limit: 10,
  issued: 9,
  validity_days: 30,
  enabled: true,
  group_ids: [11],
  group_names: ['分组 A'],
}

function mountPanel() {
  const i18n = createI18n({
    legacy: false,
    locale: 'zh',
    messages: {
      zh: {
        creditPacks,
        common: { refresh: '刷新', loading: '加载中', cancel: '取消', edit: '编辑', save: '保存' },
      },
    },
  })
  return mount(CreditPacksPanel, {
    global: {
      plugins: [i18n],
      stubs: {
        Icon: true,
        BaseDialog: {
          props: ['show'],
          template: '<div v-if="show"><slot /><slot name="footer" /></div>',
        },
      },
    },
  })
}

describe('Admin credit packs', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    get.mockResolvedValue({ data: [plan] })
  })

  // The plan already has nine issued grants. The editor rejects a smaller issuance
  // cap but permits clearing both the stock and weekly limits.
  it('blocks a cap below issued stock but permits unlimited issuance', async () => {
    const panel = mountPanel()
    await flushPromises()
    expect(panel.text()).toContain('已发行 9 / 10')
    expect(panel.text()).toContain('剩余 1 份')
    await panel.get('article button').trigger('click')
    expect(panel.get<HTMLInputElement>('[name=weekly_limit]').element.value).toBe('5')
    await panel.get('[name=weekly_limit]').setValue('0')
    await panel.get('[name=issuance_limit]').setValue('8')
    expect(panel.get('[role=alert]').text()).toContain('发行总数不能低于已发行数量')
    expect(panel.get('[type=submit]').attributes('disabled')).toBeDefined()
    await panel.get('form').trigger('submit')
    expect(put).not.toHaveBeenCalled()
    await panel.get('[name=issuance_limit]').setValue('0')
    await panel.get('[type=checkbox]').setValue(false)
    expect(plan.group_ids).toEqual([11])
    await panel.get('form').trigger('submit')
    await flushPromises()
    expect(put).toHaveBeenCalledWith(
      '/admin/subscriptions/credit-packs/42',
      expect.objectContaining({ issuance_limit: 0, revision: 2, group_ids: [], weekly_limit: 0 }),
    )
    expect(put.mock.calls[0][1]).not.toHaveProperty('issued')
    expect(showSuccess).toHaveBeenCalledOnce()
  })

  // A new plan specifies a fractional weekly limit. The saved terms must also
  // include the chosen stock, personal limit and group.
  it('publishes the chosen stock, personal limit and group for a new plan', async () => {
    const panel = mountPanel()
    await flushPromises()
    await panel.get('.btn-primary').trigger('click')
    for (const [key, value] of Object.entries({
      name: '限量包',
      price: 6,
      total: 10,
      weekly_limit: 4.5,
      issuance_limit: 20,
      purchase_limit: 3,
    })) {
      await panel.get(`[name=${key}]`).setValue(String(value))
    }
    await panel.get('[type=checkbox]').setValue(true)
    await panel.get('[role=switch]').trigger('click')
    await panel.get('form').trigger('submit')
    await flushPromises()
    expect(post).toHaveBeenCalledWith(
      '/admin/subscriptions/credit-packs',
      expect.objectContaining({
        name: '限量包',
        price: 6,
        total: 10,
        weekly_limit: 4.5,
        issuance_limit: 20,
        purchase_limit: 3,
        group_ids: [11],
        enabled: true,
      }),
    )
  })
})
