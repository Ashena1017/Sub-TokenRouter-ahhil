import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { adminRoutes } from '@/router/routes/admin'
import { useAppStore } from '@/stores/app'
import AdminPaymentPlansView from '../AdminPaymentPlansView.vue'

// AdminPaymentPlansView.spec.ts checks catalog selection and currency rendering on the
// subscription plans page. A memory router handles bookmarks and tab changes while
// request replacements keep wallet purchases and payment configuration local to the test.

enableAutoUnmount(afterEach)

// Hoisted request replacements are shared with imported module mocks so each test can
// control API outcomes and inspect calls.
const { getPlans, getConfig, listCreditPackPlans } = vi.hoisted(() => ({
  getPlans: vi.fn(),
  getConfig: vi.fn(),
  listCreditPackPlans: vi.fn(),
}))

vi.mock('@/api/admin/creditPacks', () => ({ listCreditPackPlans }))
vi.mock('@/api/admin/groups', () => ({ getOptions: async () => [] }))

vi.mock('@/api/admin/payment', () => {
  const paymentAPI = {
    getPlans,
    getConfig,
  }
  return {
    adminPaymentAPI: paymentAPI,
    default: paymentAPI,
  }
})

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

// DataTableStub renders each price slot with its corresponding plan row so assertions
// observe the page currency formatting.
const DataTableStub = {
  props: ['data'],
  template: `
    <div>
      <div v-for="row in data" :key="row.id">
        <slot name="cell-price" :value="row.price" :row="row" />
      </div>
    </div>
  `,
}

// TablePageLayoutStub renders the table slot used by the plan page and exposes the layout
// component for assertions.
const TablePageLayoutStub = {
  template: '<div class="table-page-layout"><slot name="table" /></div>',
}

async function mountView(path = '/admin/orders/plans', paymentEnabled = true) {
  const pinia = createPinia()
  useAppStore(pinia).$patch({
    publicSettingsLoaded: true,
    cachedPublicSettings: { payment_enabled: paymentEnabled },
  })
  const router = createRouter({ history: createMemoryHistory(), routes: adminRoutes })
  await router.push(path)
  const wrapper = mount(AdminPaymentPlansView, {
    global: {
      plugins: [pinia, router],
      stubs: {
        AppLayout: {
          template:
            '<div><slot name="page-heading-meta"/><slot name="page-heading-actions"/><slot/></div>',
        },
        TablePageLayout: TablePageLayoutStub,
        DataTable: DataTableStub,
        ConfirmDialog: true,
        Icon: true,
        PlanEditDialog: true,
        BaseDialog: true,
      },
    },
  })
  await flushPromises()
  return { wrapper, router }
}

describe('AdminPaymentPlansView', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    listCreditPackPlans.mockResolvedValue([])
    getConfig.mockResolvedValue({ data: {} })
    getPlans.mockResolvedValue({
      data: [
        {
          id: 1,
          name: 'CNY plan',
          group_id: 1,
          price: 499,
          original_price: 599,
          currency: 'CNY',
          validity_days: 30,
          validity_unit: 'day',
          sort_order: 0,
          for_sale: true,
          features: [],
        },
        {
          id: 2,
          name: 'Legacy plan',
          group_id: 1,
          price: 10,
          original_price: 0,
          currency: '',
          validity_days: 30,
          validity_unit: 'day',
          sort_order: 0,
          for_sale: true,
          features: [],
        },
      ],
    })
  })

  // The list includes a CNY plan and a legacy plan with an empty currency. Prices must
  // display their corresponding currency symbols while retaining the shared table layout.
  it('uses the configured currency symbol and keeps legacy prices in USD', async () => {
    const { wrapper } = await mountView()

    expect(wrapper.text()).toContain('¥499.00CNY')
    expect(wrapper.text()).toContain('¥599.00')
    expect(wrapper.text()).toContain('$10.00')
    expect(wrapper.findComponent(TablePageLayoutStub).exists()).toBe(true)
  })

  it('switches both the plan catalog and its creation action from the plans page', async () => {
    const { wrapper, router } = await mountView('/admin/orders/plans?source=menu')
    const tabs = wrapper.findAll('[role=tab]')
    expect(tabs.map((tab) => tab.text())).toEqual(['creditPacks.standard', 'creditPacks.title'])
    expect(listCreditPackPlans).not.toHaveBeenCalled()
    await tabs[1].trigger('click')
    await vi.dynamicImportSettled()
    await flushPromises()
    expect(router.currentRoute.value.query).toEqual({ source: 'menu', tab: 'credit-packs' })
    expect(wrapper.text()).toContain('creditPacks.create')
    expect(wrapper.text()).not.toContain('payment.admin.createPlan')
    expect(listCreditPackPlans).toHaveBeenCalledOnce()
    await tabs[0].trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.query).toEqual({ source: 'menu' })
    expect(wrapper.text()).toContain('payment.admin.createPlan')
    expect(wrapper.text()).not.toContain('creditPacks.create')
  })

  it.each([
    ['/admin/orders/plans?tab=credit-packs', true],
    ['/admin/orders/plans', false],
  ] as const)('opens the wallet catalog at %s with payments enabled: %s', async (path, enabled) => {
    const { wrapper, router } = await mountView(path, enabled)
    await vi.dynamicImportSettled()
    await flushPromises()
    expect(router.currentRoute.value.meta.requiresAdmin).toBe(true)
    expect(router.currentRoute.value.meta.requiresPayment).not.toBe(true)
    expect(wrapper.find('[role=tablist]').exists()).toBe(enabled)
    expect(wrapper.text()).toContain('creditPacks.create')
    expect(getPlans).not.toHaveBeenCalled()
    expect(getConfig).not.toHaveBeenCalled()
  })
})
