import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { nextTick } from 'vue'
import { useAppStore } from '@/stores/app'
import type { PublicSettings } from '@/api/settings.types'
import UserDashboardQuickActions from '../UserDashboardQuickActions.vue'

// UserDashboardQuickActions.spec.ts mounts dashboard shortcuts with controlled feature
// availability. It checks visible destinations and navigation while the app store supplies
// deterministic public payment settings for each scenario, including changes after mount.

// Router spies capture shortcut navigation while the app store controls the recharge description.
const routerPush = vi.fn()

vi.mock('vue-router', () => ({
  useRouter: () => ({ push: routerPush }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

describe('UserDashboardQuickActions', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    vi.clearAllMocks()
  })

  // Online payment becomes available after mount. Both shortcuts keep their destinations
  // while recharge starts advertising online payment alongside code redemption.
  it('保留充值兑换和我的订阅入口，支付开关只改变充值说明', async () => {
    const appStore = useAppStore()
    const wrapper = mount(UserDashboardQuickActions)

    await wrapper.get('[data-testid="purchase-quick-action"]').trigger('click')
    expect(routerPush).toHaveBeenCalledWith('/purchase')
    expect(wrapper.text()).toContain('redeem.description')
    await wrapper.get('[data-testid="subscriptions-quick-action"]').trigger('click')
    expect(routerPush).toHaveBeenLastCalledWith('/subscriptions')

    appStore.cachedPublicSettings = {
      payment_enabled: true,
    } as PublicSettings
    await nextTick()

    expect(wrapper.text()).toContain('purchase.description')
    expect(wrapper.text()).not.toContain('nav.buySubscription')
    await wrapper.get('[data-testid="subscriptions-quick-action"]').trigger('click')
    expect(routerPush).toHaveBeenLastCalledWith('/subscriptions')
    wrapper.unmount()
  })
})
