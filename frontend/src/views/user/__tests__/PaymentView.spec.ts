import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'
import PaymentView from '../PaymentView.vue'
import { PAYMENT_RECOVERY_STORAGE_KEY } from '@/utils/payment/paymentFlow'
import { formatPaymentAmount } from '@/utils/payment/currency'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import AmountInput from '@/components/payment/AmountInput.vue'
import PaymentStatusPanel from '@/components/payment/PaymentStatusPanel.vue'
import SubscriptionPlanCard from '@/components/payment/SubscriptionPlanCard.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import type { CheckoutInfoResponse, MethodLimit, SubscriptionPlan } from '@/api/payment.types'
import { RouterLink } from 'vue-router'
import type { PublicSettings } from '@/api/settings.types'

/**
 * PaymentView.spec.ts checks balance purchases, plan selection, fee previews, authorization
 * resume, and order launch through the mounted checkout page. API, store, bridge, and router
 * doubles isolate billing and browser navigation while exercising the page-private controllers.
 */

// The transition stub retains payment content for component assertions; browser transition
// behavior is verified separately against the rendered application.
const motionTransitionStub = { inheritAttrs: false, template: '<slot />' }

/**
 * createMemoryStorage returns isolated string storage for purchase recovery tests. Each
 * instance owns its record and exposes spyable browser Storage operations, allowing tests
 * to verify persistence and cleanup ordering.
 */
function createMemoryStorage(): Storage {
  let store: Record<string, string> = {}
  return {
    /** length returns the number of keys currently stored by this fixture. */
    get length() {
      return Object.keys(store).length
    },
    clear: vi.fn(() => {
      store = {}
    }),
    getItem: vi.fn((key: string) => store[key] ?? null),
    key: vi.fn((index: number) => Object.keys(store)[index] ?? null),
    removeItem: vi.fn((key: string) => {
      delete store[key]
    }),
    setItem: vi.fn((key: string, value: string) => {
      store[key] = String(value)
    }),
  }
}

// Some test environments omit browser localStorage, so these recovery tests install isolated
// string storage before mounting checkout and inspecting persistence.
if (!window.localStorage) {
  const storage = createMemoryStorage()
  Object.defineProperty(window, 'localStorage', {
    configurable: true,
    value: storage,
  })
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: storage,
  })
}

// Hoisted route, account, gateway, and feedback doubles are reset per scenario so mounted checkout and its controllers share one deterministic test context.
const routeState = vi.hoisted(() => ({
  path: '/purchase',
  hash: '',
  /** name matches the real route record selected by the fixture path. */
  get name() {
    return this.path === '/subscribe' ? 'PurchaseSubscription' : 'Recharge'
  },
  query: {} as Record<string, unknown>,
}))

const routerReplace = vi.hoisted(() => vi.fn())
const routerPush = vi.hoisted(() => vi.fn())
const routerResolve = vi.hoisted(() => vi.fn(() => ({ href: '/payment/stripe?mock=1' })))
const createOrder = vi.hoisted(() => vi.fn())
const refreshUser = vi.hoisted(() => vi.fn())
const authUserState = vi.hoisted(() => ({
  value: {
    username: 'demo-user',
    email: 'buyer@example.com',
    balance: 0,
  },
}))
const fetchActiveSubscriptions = vi.hoisted(() => vi.fn().mockResolvedValue(undefined))
const activeSubscriptionsState = vi.hoisted(() => ({ value: [] as Array<Record<string, unknown>> }))
const showError = vi.hoisted(() => vi.fn())
const showInfo = vi.hoisted(() => vi.fn())
const showWarning = vi.hoisted(() => vi.fn())
const getCheckoutInfo = vi.hoisted(() => vi.fn())
const getCreditPacks = vi.hoisted(() => vi.fn())
const purchaseCreditPack = vi.hoisted(() => vi.fn())
const showSuccess = vi.hoisted(() => vi.fn())
const bridgeInvoke = vi.hoisted(() => vi.fn())
const translate = vi.hoisted(() => vi.fn((key: string) => key))
const publicSettingsState = vi.hoisted(() => ({
  value: null as Partial<
    Pick<
      PublicSettings,
      'purchase_subscription_enabled' | 'purchase_subscription_url' | 'payment_enabled'
    >
  > | null,
}))

beforeEach(() => {
  routeState.hash = ''
  publicSettingsState.value = null
  getCreditPacks.mockReset().mockResolvedValue({ plans: [], packs: [] })
  purchaseCreditPack.mockReset().mockResolvedValue({ id: 31 })
  showSuccess.mockReset()
})

vi.mock('vue-router', async () => {
  const actual = await vi.importActual<typeof import('vue-router')>('vue-router')
  return {
    ...actual,
    useRoute: () => routeState,
    useRouter: () => ({
      replace: routerReplace,
      push: routerPush,
      resolve: routerResolve,
    }),
  }
})

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: translate,
    }),
  }
})

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    user: authUserState.value,
    refreshUser,
  }),
}))

vi.mock('@/stores/payment', () => ({
  usePaymentStore: () => ({
    createOrder,
  }),
}))

vi.mock('@/stores/subscriptions', () => ({
  useSubscriptionStore: () => ({
    activeSubscriptions: activeSubscriptionsState.value,
    fetchActiveSubscriptions,
  }),
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    get cachedPublicSettings() {
      return publicSettingsState.value
    },
    showError,
    showInfo,
    showWarning,
    showSuccess,
  }),
}))

vi.mock('@/api/creditPacks', () => ({ getCreditPacks, purchaseCreditPack }))

vi.mock('@/api/redeem', () => ({
  redeemAPI: { getHistory: vi.fn().mockResolvedValue({ items: [], total: 0 }) },
}))

vi.mock('@/api/payment', () => ({
  paymentAPI: {
    getCheckoutInfo,
  },
}))

vi.mock('@/utils/device', () => ({
  isMobileDevice: () => true,
}))

/**
 * checkoutInfoFixture creates checkout configuration with an available WeChat method and
 * supplied overrides. Each call returns fresh editable data so method, plan, and settings
 * scenarios remain isolated between mounted tests.
 */
function checkoutInfoFixture(overrides: Partial<CheckoutInfoResponse> = {}) {
  return {
    data: {
      methods: {
        wxpay: {
          daily_limit: 0,
          daily_used: 0,
          daily_remaining: 0,
          single_min: 0,
          single_max: 0,
          fee_fixed: 0,
          fee_rate: 0,
          available: true,
        },
      },
      global_min: 0,
      global_max: 0,
      plans: [],
      balance_disabled: false,
      balance_recharge_multiplier: 1,
      subscription_usd_to_cny_rate: 0,
      recharge_fee_rate: 0,
      method_fees: {},
      help_text: '',
      help_image_url: '',
      stripe_publishable_key: '',
      ...overrides,
    },
  }
}

/**
 * checkoutInfoWithPlansFixture adds one subscription plan to the checkout fixture.
 * Optional checkout, method, and plan overrides target each layer independently while
 * retaining the base WeChat method used for selection.
 */
function checkoutInfoWithPlansFixture(
  options: {
    checkout?: Partial<CheckoutInfoResponse> // checkout configuration field overrides

    method?: Partial<MethodLimit> // checkout method field overrides

    plan?: Partial<SubscriptionPlan> // subscription plan field overrides
  } = {},
) {
  const base = checkoutInfoFixture(options.checkout).data
  const plan: SubscriptionPlan = {
    id: 7,
    group_ids: [3],
    name: 'Starter',
    description: '',
    price: 128,
    original_price: 0,
    validity_days: 30,
    validity_unit: 'day',
    rate_multiplier: 1,
    daily_limit_usd: null,
    weekly_limit_usd: null,
    monthly_limit_usd: null,
    features: [],
    group_platform: 'openai',
    sort_order: 1,
    for_sale: true,
    group_name: 'OpenAI',
    ...options.plan,
  }

  return {
    data: {
      ...base,
      methods: {
        ...base.methods,
        wxpay: {
          ...base.methods.wxpay,
          ...options.method,
        },
      },
      plans: [plan],
    },
  }
}

/**
 * stripeCheckoutInfoFixture builds checkout data with an enabled top-level Stripe method.
 */
function stripeCheckoutInfoFixture() {
  return {
    data: {
      ...checkoutInfoFixture().data,
      methods: {
        stripe: {
          daily_limit: 0,
          daily_used: 0,
          daily_remaining: 0,
          single_min: 0,
          single_max: 0,
          fee_fixed: 0,
          fee_rate: 0,
          available: true,
        },
      },
      stripe_publishable_key: 'pk_test_123',
    },
  }
}

/**
 * stripeCheckoutInfoWithFeeFixture adds fixed and percentage fees to Stripe checkout data.
 */
function stripeCheckoutInfoWithFeeFixture() {
  return {
    data: {
      ...stripeCheckoutInfoFixture().data,
      methods: {
        stripe: {
          daily_limit: 0,
          daily_used: 0,
          daily_remaining: 0,
          single_min: 0,
          single_max: 0,
          fee_fixed: 2.5,
          fee_rate: 2.2,
          available: true,
        },
      },
    },
  }
}

/**
 * stripeCheckoutInfoWithCurrencyFeeFixture sets the currency and fee precision inputs for
 * checkout. Tests choose currency minor units while retaining the shared available Stripe
 * method and billing form fixture.
 */
function stripeCheckoutInfoWithCurrencyFeeFixture(
  currency: string,
  fixedFee: number,
  feeRate: number,
) {
  return {
    data: {
      ...stripeCheckoutInfoFixture().data,
      methods: {
        stripe: {
          daily_limit: 0,
          daily_used: 0,
          daily_remaining: 0,
          single_min: 0,
          single_max: 0,
          fee_fixed: fixedFee,
          fee_rate: feeRate,
          currency,
          available: true,
        },
      },
    },
  }
}

/**
 * jsapiOrderFixture creates a WeChat bridge-ready order reply using the supplied resume
 * token.
 */
function jsapiOrderFixture(resumeToken: string) {
  return {
    order_id: 123,
    amount: 88,
    pay_amount: 88,
    fee_rate: 0,
    expires_at: '2099-01-01T00:10:00.000Z',
    payment_type: 'wxpay',
    out_trade_no: 'sub2_jsapi_123',
    result_type: 'jsapi_ready' as const,
    resume_token: resumeToken,
    jsapi: {
      appId: 'wx123',
      timeStamp: '1712345678',
      nonceStr: 'nonce',
      package: 'prepay_id=wx123',
      signType: 'RSA',
      paySign: 'signed',
    },
  }
}

/**
 * oauthOrderFixture creates a WeChat authorization reply with its purchase return
 * destination.
 */
function oauthOrderFixture() {
  return {
    order_id: 456,
    amount: 128,
    pay_amount: 128,
    fee_rate: 0,
    expires_at: '2099-01-01T00:10:00.000Z',
    payment_type: 'wxpay',
    result_type: 'oauth_required' as const,
    oauth: {
      authorize_url:
        '/api/v1/auth/oauth/wechat/payment/start?payment_type=wxpay&redirect=%2Fpurchase%3Ffrom%3Dwechat',
      appid: 'wx123',
      scope: 'snsapi_base',
      redirect_url: '/auth/wechat/payment/callback',
    },
  }
}

/**
 * mountSubscriptionConfirm mounts checkout with subscription route context and supplied
 * configuration. It waits for initial promises before returning the wrapper so assertions
 * observe the selected plan confirmation state.
 */
async function mountSubscriptionConfirm(
  options: Parameters<typeof checkoutInfoWithPlansFixture>[0] = {},
  query: Record<string, unknown> = { group: '3' },
) {
  vi.useRealTimers()
  routeState.path = '/subscribe'
  routeState.query = query
  routerReplace.mockReset().mockResolvedValue(undefined)
  routerPush.mockReset().mockResolvedValue(undefined)
  routerResolve.mockClear()
  createOrder.mockReset()
  refreshUser.mockReset()
  fetchActiveSubscriptions.mockReset().mockResolvedValue(undefined)
  showError.mockReset()
  showInfo.mockReset()
  showWarning.mockReset()
  getCheckoutInfo.mockReset().mockResolvedValue(checkoutInfoWithPlansFixture(options))
  bridgeInvoke.mockReset()
  window.localStorage.clear()
  ;(
    window as Window & {
      WeixinJSBridge?: {
        invoke: typeof bridgeInvoke // mock WeChat payment invocation
      } // optional browser WeChat bridge
    }
  ).WeixinJSBridge = undefined

  const wrapper = shallowMount(PaymentView, {
    global: {
      stubs: {
        PaymentHelpNote: false,
        MotionTransition: motionTransitionStub,
        AppLayout: {
          template: '<div><slot /></div>',
        },
        Teleport: true,
        Transition: false,
      },
    },
  })
  await flushPromises()
  await flushPromises()
  return wrapper
}

/**
 * mountCheckoutPage opens the requested route with a funded account and regular plans.
 * It waits for the lazy subscription catalog so assertions cover both payment methods after their
 * independent requests finish.
 */
async function mountCheckoutPage(
  path: '/purchase' | '/subscribe',
  planCount = 0,
  checkout: Partial<CheckoutInfoResponse> | Error = {},
) {
  vi.useRealTimers()
  routeState.path = path
  routeState.query = {}
  routerReplace.mockReset().mockResolvedValue(undefined)
  routerPush.mockReset().mockResolvedValue(undefined)
  routerResolve.mockClear()
  createOrder.mockReset()
  refreshUser.mockReset()
  authUserState.value = {
    username: 'demo-user',
    email: 'buyer@example.com',
    balance: 100,
  }
  activeSubscriptionsState.value = []
  fetchActiveSubscriptions.mockReset().mockResolvedValue(undefined)
  showError.mockReset()
  showInfo.mockReset()
  showWarning.mockReset()
  const basePlan = checkoutInfoWithPlansFixture().data.plans[0]
  const plans = Array.from({ length: planCount }, (_, index) => ({
    ...basePlan,
    id: index + 1,
    name: `Plan ${index + 1}`,
  }))
  getCheckoutInfo.mockReset()
  if (checkout instanceof Error) getCheckoutInfo.mockRejectedValue(checkout)
  else getCheckoutInfo.mockResolvedValue(checkoutInfoFixture({ ...checkout, plans }))
  bridgeInvoke.mockReset()
  window.localStorage.clear()
  ;(
    window as Window & {
      WeixinJSBridge?: {
        invoke: typeof bridgeInvoke // mock WeChat payment invocation
      } // optional browser WeChat bridge
    }
  ).WeixinJSBridge = undefined

  const wrapper = shallowMount(PaymentView, {
    global: {
      stubs: {
        SubscriptionCatalog: false,
        CreditPackPlanCard: false,
        RedeemPanel: false,
        MotionTransition: motionTransitionStub,
        AppLayout: {
          template: '<div><slot name="page-heading-actions" /><slot /></div>',
        },
        Teleport: true,
        Transition: false,
      },
    },
  })
  await flushPromises()
  await vi.dynamicImportSettled()
  await flushPromises()
  return wrapper
}

describe('PaymentView external redemption code shop', () => {
  it('opens the configured shop safely beside the code form without creating an order', async () => {
    publicSettingsState.value = {
      purchase_subscription_enabled: true,
      purchase_subscription_url: ' https://shop.example.com/codes ',
    }
    const wrapper = await mountCheckoutPage('/purchase', 3)
    const shop = wrapper.get('[data-testid="redeem-shop"]')
    const purchaseLink = shop.get('a')
    expect(purchaseLink.attributes('href')).toBe('https://shop.example.com/codes')
    expect(purchaseLink.attributes('target')).toBe('_blank')
    expect(purchaseLink.attributes('rel')).toBe('noopener noreferrer')
    expect(purchaseLink.text()).toContain('purchase.buyRedeemCode')
    expect(wrapper.get('#redeem').element.contains(shop.element)).toBe(true)
    expect(wrapper.get('#redeem').find('#code').exists()).toBe(true)
    expect(wrapper.findComponent(RouterLink).props('to')).toBe('/purchase#redeem')
    expect(wrapper.findAllComponents(SubscriptionPlanCard)).toHaveLength(0)
    expect(getCreditPacks).not.toHaveBeenCalled()
    expect(wrapper.findComponent(AmountInput).exists()).toBe(true)
    purchaseLink.element.addEventListener('click', (event) => event.preventDefault())
    await purchaseLink.trigger('click')
    expect(createOrder).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it.each([
    null,
    { purchase_subscription_enabled: false, purchase_subscription_url: 'https://shop.example.com' },
    { purchase_subscription_enabled: true, purchase_subscription_url: '' },
    { purchase_subscription_enabled: true, purchase_subscription_url: 'javascript:alert(1)' },
    { purchase_subscription_enabled: true, purchase_subscription_url: '//shop.example.com' },
  ])('hides an unavailable or unsafe shop: %j', async (settings) => {
    publicSettingsState.value = settings
    const wrapper = await mountCheckoutPage('/purchase')
    expect(wrapper.find('[data-testid="redeem-shop"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('shows the shop with no subscription plans and hides it while paying', async () => {
    publicSettingsState.value = {
      purchase_subscription_enabled: true,
      purchase_subscription_url: 'https://shop.example.com/codes',
    }
    const wrapper = await mountCheckoutPage('/purchase')
    expect(wrapper.find('[data-testid="redeem-shop"]').exists()).toBe(true)
    await wrapper.get('#code').setValue('KEEP-CODE')
    const view = wrapper.vm as unknown as { paymentPhase: string }
    view.paymentPhase = 'paying'
    await flushPromises()
    expect(wrapper.find('[data-testid="redeem-shop"]').exists()).toBe(false)
    expect(wrapper.find('[role=tablist]').exists()).toBe(false)
    expect((wrapper.get('#code').element as HTMLInputElement).value).toBe('KEEP-CODE')
    wrapper.unmount()
  })

  it('hides the shop during subscription confirmation', async () => {
    publicSettingsState.value = {
      purchase_subscription_enabled: true,
      purchase_subscription_url: 'https://shop.example.com/codes',
    }
    const wrapper = await mountSubscriptionConfirm()
    expect(wrapper.find('[data-testid="redeem-shop"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('provides purchase and redemption text in both catalogs', () => {
    expect(zh.purchase.buyRedeemCode).toBe('购买兑换码')
    expect(en.purchase.buyRedeemCode).toBe('Buy redemption codes')
    for (const catalog of [en, zh]) {
      expect(catalog.purchase.redeemCodeDescription).toBeTruthy()
      expect(catalog.purchase.redeemPurchasedCode).toBeTruthy()
      expect(catalog.purchase.shopUrl).toBeTruthy()
    }
  })
})

describe('PaymentView checkout destinations', () => {
  /** A bookmarked code form can mount after the router has already finished navigation. */
  it('scrolls a direct redemption link to the mounted form', async () => {
    const original = Element.prototype.scrollIntoView
    const scroll = vi.fn()
    Element.prototype.scrollIntoView = scroll
    routeState.hash = '#redeem'
    try {
      const wrapper = await mountCheckoutPage('/purchase')
      expect(scroll.mock.contexts).toContain(wrapper.get('#redeem').element)
      wrapper.unmount()
    } finally {
      Element.prototype.scrollIntoView = original
    }
  })

  /** A failed checkout request must not take the independent code form down with it. */
  it('keeps the code form usable when online checkout fails to load', async () => {
    const wrapper = await mountCheckoutPage('/purchase', 0, new Error('Checkout unavailable'))
    expect(showError).toHaveBeenCalledOnce()
    expect(wrapper.findComponent(AmountInput).exists()).toBe(false)
    await wrapper.get('#code').setValue('VALID-CODE')
    expect(wrapper.get('#redeem button[type=submit]').attributes('disabled')).toBeUndefined()
    wrapper.unmount()
  })

  /**
   * An administrator can disable balance payments while selling regular subscriptions.
   * The same page still accepts codes and never opens the subscription catalog.
   */
  it.each([false, true])(
    'keeps code redemption visible with top-ups disabled: %s',
    async (disabled) => {
      const wrapper = await mountCheckoutPage('/purchase', 3, { balance_disabled: disabled })
      expect(wrapper.find('[role=tablist]').exists()).toBe(false)
      expect(
        wrapper.get('#redeem').element.parentElement?.classList.contains('lg:grid-cols-2'),
      ).toBe(true)
      expect(wrapper.find('#redeem #code').exists()).toBe(true)
      expect(wrapper.find('[data-testid="redeem-history"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="redeem-subscriptions"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="checkout-summary"]').exists()).toBe(!disabled)
      expect(wrapper.findComponent(AmountInput).exists()).toBe(!disabled)
      expect(wrapper.findComponent(SubscriptionPlanCard).exists()).toBe(false)
      expect(getCreditPacks).not.toHaveBeenCalled()
      expect(createOrder).not.toHaveBeenCalled()
      wrapper.unmount()
    },
  )

  /** With site payments disabled the code form works without a checkout or shop request. */
  it('skips checkout and displays only redemption when payments are off', async () => {
    publicSettingsState.value = {
      payment_enabled: false,
      purchase_subscription_enabled: true,
      purchase_subscription_url: 'https://shop.example.com/codes',
    }
    const wrapper = await mountCheckoutPage('/purchase')
    expect(getCheckoutInfo).not.toHaveBeenCalled()
    expect(wrapper.findComponent(AmountInput).exists()).toBe(false)
    expect(wrapper.find('[data-testid="redeem-shop"]').exists()).toBe(false)
    expect(wrapper.find('#redeem #code').exists()).toBe(true)
    wrapper.unmount()
  })

  /**
   * The store link belongs to recharge even when the shop sells subscription codes.
   * Browsing subscription offers must not show a recharge form or a redemption shortcut.
   */
  it('shows only subscription offers on the subscription page', async () => {
    publicSettingsState.value = {
      purchase_subscription_enabled: true,
      purchase_subscription_url: 'https://shop.example.com/codes',
    }
    const wrapper = await mountCheckoutPage('/subscribe', 2)
    expect(wrapper.findAllComponents(SubscriptionPlanCard)).toHaveLength(2)
    expect(wrapper.findComponent(AmountInput).exists()).toBe(false)
    expect(wrapper.find('#redeem').exists()).toBe(false)
    expect(wrapper.find('[role=tablist]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="redeem-shop"]').exists()).toBe(false)
    expect(getCreditPacks).toHaveBeenCalledOnce()
    wrapper.unmount()
  })
})

describe('PaymentView subscription plan group matching', () => {
  // A subscription route names a group listed in a plan's group_ids. Initial checkout selection
  // must choose that plan and expose its subscription confirmation controls.
  it('selects a plan when the route group is included in group_ids', async () => {
    const wrapper = await mountSubscriptionConfirm({
      plan: {
        group_ids: [2, 3],
      },
    })

    expect(
      (
        wrapper.vm as unknown as {
          selectedPlan: SubscriptionPlan | null // selected subscription plan fixture
        }
      ).selectedPlan?.id,
    ).toBe(7)
  })

  // A subscription plan has an empty modern group list. A valid route group must treat the plan
  // as globally available and select it for checkout.
  it('treats an empty group_ids list as available to every group', async () => {
    const wrapper = await mountSubscriptionConfirm({
      plan: {
        group_ids: [],
      },
    })

    expect(
      (
        wrapper.vm as unknown as {
          selectedPlan: SubscriptionPlan | null // selected subscription plan fixture
        }
      ).selectedPlan?.id,
    ).toBe(7)
  })

  // A route contains an invalid group identifier while a global plan exists. Initialization must
  // leave plan selection open rather than treating invalid context as a valid renewal group.
  it('does not select a global plan for an invalid route group', async () => {
    const wrapper = await mountSubscriptionConfirm(
      {
        plan: {
          group_ids: [],
        },
      },
      { group: 'invalid' },
    )

    expect(
      (
        wrapper.vm as unknown as {
          selectedPlan: SubscriptionPlan | null // selected subscription plan fixture
        }
      ).selectedPlan,
    ).toBeNull()
  })
})

describe('PaymentView credit packs', () => {
  /** The pack shares a numeric ID with the first regular plan to exercise separate purchase paths. */
  const packPlan = {
    id: 1,
    name: 'Balance pack',
    price: 50,
    total: 60,
    validity_days: 30,
    daily_limit: 5,
    monthly_limit: 60,
    group_ids: [3],
    group_names: ['OpenAI'],
    purchase_limit: 3,
    purchased: 0,
    issuance_limit: 0,
    issued: 0,
    revision: 2,
    enabled: true,
  }

  /**
   * The subscription page can offer only packs or both kinds of plans. Buying a pack
   * requires confirmation and refreshes the catalog without starting an external order.
   */
  it.each([0, 1])('offers wallet purchases alongside %i regular plans', async (count) => {
    getCreditPacks.mockResolvedValue({ plans: [packPlan], packs: [{ id: 30 }] })
    const wrapper = await mountCheckoutPage('/subscribe', count, count ? {} : { methods: {} })
    expect(wrapper.findAllComponents(SubscriptionPlanCard)).toHaveLength(count)
    expect(wrapper.text()).toContain('Balance pack')
    expect(wrapper.text()).not.toContain('payment.noPlans')
    expect(wrapper.text()).not.toContain('creditPacks.owned')
    const buy = wrapper.get('article button')
    expect(buy.text()).toBe('creditPacks.buy')
    await buy.trigger('click')
    expect(purchaseCreditPack).not.toHaveBeenCalled()
    const dialog = wrapper.getComponent({ name: 'SubscriptionCatalog' }).getComponent(ConfirmDialog)
    expect(dialog.props('show')).toBe(true)
    dialog.vm.$emit('confirm')
    await flushPromises()
    expect(purchaseCreditPack).toHaveBeenCalledExactlyOnceWith(packPlan)
    expect(showSuccess).toHaveBeenCalledWith('creditPacks.success')
    expect(getCreditPacks).toHaveBeenCalledTimes(2)
    expect(createOrder).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  /**
   * Neither catalog lists a plan. A single empty state should cover both catalogs,
   * without advertising the credit pack shop on its own.
   */
  it('shows one empty state when both catalogs are empty', async () => {
    const wrapper = await mountCheckoutPage('/subscribe')
    expect(wrapper.text()).toContain('payment.noPlans')
    expect(wrapper.text()).not.toContain('creditPacks.empty')
    wrapper.unmount()
  })

  /**
   * The pack request fails independently of checkout. Buyers still see regular plans
   * and can retry the pack request without reloading the payment page.
   */
  it('keeps regular plans visible while retrying a failed pack request', async () => {
    getCreditPacks.mockRejectedValueOnce(new Error('offline'))
    const wrapper = await mountCheckoutPage('/subscribe', 1)
    expect(wrapper.get('[role=alert]').text()).toBe('creditPacks.failed')
    expect(wrapper.findAllComponents(SubscriptionPlanCard)).toHaveLength(1)
    await wrapper.get('button[title="common.refresh"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).not.toContain('creditPacks.failed')
    expect(wrapper.text()).not.toContain('payment.noPlans')
    expect(getCreditPacks).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })
})

describe('PaymentView subscription plan grid', () => {
  // The subscription catalog contains several different plan counts. Its grid must retain
  // mobile, tablet, and desktop classes so added plans do not change the responsive layout rule.
  it.each([3, 4, 6])('为 %i 个套餐保留移动端、平板和桌面端响应式网格', async (planCount) => {
    const wrapper = await mountCheckoutPage('/subscribe', planCount)
    const cards = wrapper.findAllComponents(SubscriptionPlanCard)

    expect(cards).toHaveLength(planCount)
    expect([...(cards[0].element.parentElement?.classList ?? [])]).toEqual(
      expect.arrayContaining(['grid', 'grid-cols-1', 'sm:grid-cols-2', 'xl:grid-cols-3']),
    )
  })
})

describe('PaymentView recharge rate preview', () => {
  // Checkout selects a method with its own currency under different locale representations.
  // Amount labels and limit messages must consistently use that selected payment currency.
  it('uses the selected payment method currency in both locale templates', async () => {
    translate.mockClear()
    routeState.path = '/purchase'
    routeState.query = {}
    getCheckoutInfo.mockReset().mockResolvedValue(
      checkoutInfoFixture({
        balance_recharge_multiplier: 0.5,
        methods: {
          stripe: {
            ...checkoutInfoFixture().data.methods.wxpay,
            currency: 'USD',
          },
        },
      }),
    )

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          AppLayout: { template: '<div><slot /></div>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()
    wrapper.getComponent(AmountInput).vm.$emit('update:modelValue', 10)
    await flushPromises()

    expect(translate).toHaveBeenCalledWith('payment.rechargeRatePreview', {
      currency: 'USD',
      amount: '0.50',
      unitName: 'USD',
    })
    expect(en.payment.rechargeRatePreview).toBe('Current rate: 1 {currency} = {amount} {unitName}')
    expect(zh.payment.rechargeRatePreview).toBe('当前倍率：1 {currency} = {amount} {unitName}')
  })
})

describe('PaymentView subscription confirmation amounts', () => {
  // Subscription checkout has distinct balance and subscription conversion multipliers. The
  // payment preview must use the configured subscription USD-to-CNY rate for the plan charge.
  it('shows converted CNY pay amount using the subscription rate, not the balance multiplier', async () => {
    const wrapper = await mountSubscriptionConfirm({
      checkout: {
        balance_recharge_multiplier: 0.14,
        subscription_usd_to_cny_rate: 7.15,
      },
      method: {
        currency: 'CNY',
      },
      plan: {
        price: 9.99,
        original_price: 12.99,
      },
    })

    const text = wrapper.text()
    const convertedPrice = formatPaymentAmount(71.43, 'CNY')
    const convertedOriginalPrice = formatPaymentAmount(92.88, 'CNY')

    expect(text).toContain(convertedPrice)
    expect(text).toContain(convertedOriginalPrice)
    expect(text).not.toContain(formatPaymentAmount(9.99, 'CNY'))
    // The configured subscription rate converts each USD of plan price into 7.15 CNY before
    // checkout computes gateway fees.
    expect(text).not.toContain(formatPaymentAmount(71.36, 'CNY'))
    expect(wrapper.findAll('button').some((button) => button.text().includes(convertedPrice))).toBe(
      true,
    )
  })

  // The subscription conversion rate is disabled or the selected gateway uses another currency.
  // Checkout must retain the stored plan price before applying currency precision.
  it('keeps plan price when the subscription rate is not configured or payment currency is not CNY', async () => {
    // A balance multiplier alone does not enable subscription conversion; CNY subscriptions
    // keep their plan price when the dedicated subscription rate is absent.
    const cnyWrapper = await mountSubscriptionConfirm({
      checkout: {
        balance_recharge_multiplier: 0.14,
        subscription_usd_to_cny_rate: 0,
      },
      method: {
        currency: 'CNY',
      },
      plan: {
        price: 7.99,
      },
    })

    expect(cnyWrapper.text()).toContain(formatPaymentAmount(7.99, 'CNY'))
    expect(cnyWrapper.text()).not.toContain(formatPaymentAmount(57.07, 'CNY'))
    expect(cnyWrapper.text()).not.toContain(formatPaymentAmount(57.13, 'CNY'))

    const usdWrapper = await mountSubscriptionConfirm({
      checkout: {
        subscription_usd_to_cny_rate: 7.15,
      },
      method: {
        currency: 'USD',
      },
      plan: {
        price: 7.99,
        original_price: 9.99,
      },
    })

    expect(usdWrapper.text()).toContain(formatPaymentAmount(7.99, 'USD'))
    expect(usdWrapper.text()).toContain(formatPaymentAmount(9.99, 'USD'))
  })

  // A CNY subscription applies both conversion and a percentage gateway fee. The preview must
  // convert the plan price before calculating the fee and final payable amount.
  it('adds fee rate after CNY rate conversion to match backend pay_amount', async () => {
    const wrapper = await mountSubscriptionConfirm({
      checkout: {
        subscription_usd_to_cny_rate: 7.15,
        recharge_fee_rate: 2.5,
      },
      method: {
        currency: 'CNY',
        fee_rate: 2.5,
      },
      plan: {
        price: 9.99,
      },
    })

    const text = wrapper.text()
    const convertedPrice = formatPaymentAmount(71.43, 'CNY')
    const fee = formatPaymentAmount(1.79, 'CNY')
    const total = formatPaymentAmount(73.22, 'CNY')

    expect(text).toContain(convertedPrice)
    expect(text).toContain(fee)
    expect(text).toContain(total)
    expect(wrapper.findAll('button').some((button) => button.text().includes(total))).toBe(true)
  })
})

describe('PaymentView payment recovery', () => {
  beforeEach(() => {
    vi.useRealTimers()
    routeState.path = '/purchase'
    routeState.query = {}
    routerReplace.mockReset().mockResolvedValue(undefined)
    routerPush.mockReset().mockResolvedValue(undefined)
    routerResolve.mockClear()
    createOrder.mockReset()
    refreshUser.mockReset()
    fetchActiveSubscriptions.mockReset().mockResolvedValue(undefined)
    showError.mockReset()
    showInfo.mockReset()
    showWarning.mockReset()
    bridgeInvoke.mockReset()
    window.localStorage.clear()
    ;(
      window as Window & {
        WeixinJSBridge?: {
          invoke: typeof bridgeInvoke // mock WeChat payment invocation
        } // optional browser WeChat bridge
      }
    ).WeixinJSBridge = undefined
  })

  /**
   * A pending order belongs to the other checkout page. Opening this page should
   * show its own choices and leave the stored payment available on the original page.
   */
  it.each([
    ['/subscribe', 'balance'],
    ['/purchase', 'subscription'],
  ])('does not restore an unrelated order on %s', async (path, orderType) => {
    routeState.path = path
    getCheckoutInfo.mockResolvedValue(checkoutInfoWithPlansFixture())
    const snapshot = JSON.stringify({
      orderId: 17,
      amount: 50,
      payAmount: 50,
      orderType,
      qrCode: 'qr',
      expiresAt: '2099-01-01T00:00:00Z',
      paymentType: 'wxpay',
      paymentMode: 'qr',
      payUrl: '',
      clientSecret: '',
      resumeToken: '',
      createdAt: Date.now(),
    })
    window.localStorage.setItem(PAYMENT_RECOVERY_STORAGE_KEY, snapshot)
    const wrapper = shallowMount(PaymentView, {
      global: { stubs: { AppLayout: { template: '<main><slot /></main>' } } },
    })
    await flushPromises()
    expect(wrapper.findComponent(PaymentStatusPanel).exists()).toBe(false)
    expect(wrapper.findComponent(AmountInput).exists()).toBe(path === '/purchase')
    expect(window.localStorage.getItem(PAYMENT_RECOVERY_STORAGE_KEY)).toBe(snapshot)
    wrapper.unmount()
  })

  // Local recovery belongs to an administrator-defined EasyPay method. After dismissing its
  // waiting panel, checkout must retain that custom method as the selected payment option.
  it('restores a custom EasyPay method as the selected payment method', async () => {
    getCheckoutInfo.mockResolvedValue(
      checkoutInfoFixture({
        methods: {
          wxpay: checkoutInfoFixture().data.methods.wxpay,
          ldc: {
            daily_limit: 0,
            daily_used: 0,
            daily_remaining: 0,
            single_min: 0,
            single_max: 0,
            fee_rate: 0,
            available: true,
            display_name: 'LDC Pay',
          },
        },
      }),
    )
    window.localStorage.setItem(
      PAYMENT_RECOVERY_STORAGE_KEY,
      JSON.stringify({
        orderId: 888,
        amount: 66,
        qrCode: 'ldc-qr',
        expiresAt: '2099-01-01T00:10:00.000Z',
        paymentType: 'ldc',
        payUrl: 'https://pay.example.com/ldc',
        outTradeNo: 'sub2_ldc_888',
        clientSecret: '',
        intentId: '',
        currency: '',
        countryCode: '',
        paymentEnv: '',
        payAmount: 66,
        orderType: 'balance',
        paymentMode: 'popup',
        resumeToken: '',
        createdAt: Date.now(),
      }),
    )

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          AppLayout: {
            template: '<div><slot /></div>',
          },
          PaymentStatusPanel: {
            template: '<button data-test="payment-done" @click="$emit(\'done\')" />',
          },
          PaymentMethodSelector: {
            props: ['selected'],
            template: '<div data-test="method-selector">{{ selected }}</div>',
          },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()
    await flushPromises()
    await wrapper.find('[data-test="payment-done"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-test="method-selector"]').text()).toBe('ldc')
  })
})

describe('PaymentView WeChat JSAPI flow', () => {
  beforeEach(() => {
    routeState.path = '/purchase'
    routeState.query = {
      wechat_resume: '1',
      wechat_resume_token: 'resume-token-123',
    }
    routerReplace.mockReset().mockResolvedValue(undefined)
    routerPush.mockReset().mockResolvedValue(undefined)
    routerResolve.mockClear()
    createOrder.mockReset()
    refreshUser.mockReset()
    authUserState.value = {
      username: 'demo-user',
      email: 'buyer@example.com',
      balance: 0,
    }
    fetchActiveSubscriptions.mockReset().mockResolvedValue(undefined)
    showError.mockReset()
    showInfo.mockReset()
    showWarning.mockReset()
    getCheckoutInfo.mockReset().mockResolvedValue(checkoutInfoFixture())
    bridgeInvoke.mockReset()
    activeSubscriptionsState.value = []
    window.localStorage.clear()
    ;(
      window as Window & {
        WeixinJSBridge?: {
          invoke: typeof bridgeInvoke // mock WeChat payment invocation
        } // optional browser WeChat bridge
      }
    ).WeixinJSBridge = {
      invoke: bridgeInvoke,
    }
  })

  // The WeChat bridge reports a successful JSAPI result for a resumed order. Checkout must clear
  // waiting recovery and navigate to result verification with that order's identifiers.
  it('resets payment state and redirects to /payment/result after JSAPI reports success', async () => {
    createOrder.mockResolvedValue(jsapiOrderFixture('resume-token-123'))
    bridgeInvoke.mockImplementation((_action, _payload, callback) => {
      callback({ err_msg: 'get_brand_wcpay_request:ok' })
    })

    shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()
    await flushPromises()

    expect(routerReplace).toHaveBeenCalledWith({ path: '/purchase', query: {} })
    expect(routerPush).toHaveBeenCalledWith({
      path: '/payment/result',
      query: {
        order_id: '123',
        out_trade_no: 'sub2_jsapi_123',
        resume_token: 'resume-token-123',
      },
    })
    expect(window.localStorage.getItem(PAYMENT_RECOVERY_STORAGE_KEY)).toBeNull()
  })

  // The WeChat bridge reports that the user cancelled JSAPI payment. Checkout must clear its
  // waiting state and recovery snapshot while showing the cancellation feedback.
  it('resets payment state when JSAPI reports cancellation', async () => {
    createOrder.mockResolvedValue(jsapiOrderFixture('resume-token-cancel'))
    bridgeInvoke.mockImplementation((_action, _payload, callback) => {
      callback({ err_msg: 'get_brand_wcpay_request:cancel' })
    })

    shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()
    await flushPromises()

    expect(showInfo).toHaveBeenCalledWith('payment.qr.cancelled')
    expect(routerPush).not.toHaveBeenCalled()
    expect(window.localStorage.getItem(PAYMENT_RECOVERY_STORAGE_KEY)).toBeNull()
  })

  // A resumed WeChat order never obtains an available bridge before the deadline. Checkout must
  // discard stale waiting recovery and report the unavailable payment path.
  it('clears stale recovery state when JSAPI never becomes available', async () => {
    vi.useFakeTimers()
    createOrder.mockResolvedValue(jsapiOrderFixture('resume-token-missing-bridge'))
    ;(
      window as Window & {
        WeixinJSBridge?: {
          invoke: typeof bridgeInvoke // mock WeChat payment invocation
        } // optional browser WeChat bridge
      }
    ).WeixinJSBridge = undefined

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          Teleport: true,
          Transition: false,
        },
      },
    })

    await flushPromises()
    await vi.advanceTimersByTimeAsync(4000)
    await flushPromises()
    await flushPromises()

    expect(showError).toHaveBeenCalledWith(
      'payment.errors.wechatJsapiUnavailable payment.errors.wechatOpenInWeChatHint',
    )
    expect(routerPush).not.toHaveBeenCalled()
    expect(window.localStorage.getItem(PAYMENT_RECOVERY_STORAGE_KEY)).toBeNull()
    expect(wrapper.html()).not.toContain('payment-status-panel-stub')
  })

  // An old recovery entry exists when WeChat authorization return fields arrive. Initialization
  // must remove that entry before processing the resumed order so identities cannot mix.
  it('clears a stale recovery snapshot before handling wechat resume callback params', async () => {
    createOrder.mockRejectedValueOnce(new Error('resume failed'))
    window.localStorage.setItem(
      PAYMENT_RECOVERY_STORAGE_KEY,
      JSON.stringify({
        orderId: 999,
        amount: 66,
        qrCode: 'stale-qr',
        expiresAt: '2099-01-01T00:10:00.000Z',
        paymentType: 'alipay',
        payUrl: 'https://pay.example.com/stale',
        outTradeNo: 'stale-out-trade-no',
        clientSecret: '',
        intentId: '',
        currency: '',
        countryCode: '',
        paymentEnv: '',
        payAmount: 66,
        orderType: 'balance',
        paymentMode: 'popup',
        resumeToken: '',
        createdAt: Date.UTC(2099, 0, 1, 0, 0, 0),
      }),
    )

    shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()
    await flushPromises()

    expect(createOrder).toHaveBeenCalledWith(
      expect.objectContaining({
        wechat_resume_token: 'resume-token-123',
      }),
    )
    expect(window.localStorage.getItem(PAYMENT_RECOVERY_STORAGE_KEY)).toBeNull()
  })

  // A WeChat callback supplies a resume token for subscription checkout. The new request must
  // retain subscription type and plan context while leaving amount resolution to the saved
  // intent.
  it('keeps subscription resume context for token-only WeChat callbacks', async () => {
    routeState.query = {
      wechat_resume: '1',
      wechat_resume_token: 'resume-subscription-7',
      payment_type: 'wxpay_direct',
      order_type: 'subscription',
      plan_id: '7',
    }
    getCheckoutInfo.mockResolvedValue(checkoutInfoWithPlansFixture())
    createOrder.mockResolvedValue(oauthOrderFixture())

    const originalLocation = window.location
    const locationState = {
      href: 'http://localhost/purchase',
      origin: 'http://localhost',
    }
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: locationState,
    })

    shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()
    await flushPromises()

    expect(routerReplace).toHaveBeenCalledWith({ path: '/purchase', query: {} })
    expect(createOrder).toHaveBeenCalledWith(
      expect.objectContaining({
        payment_type: 'wxpay',
        order_type: 'subscription',
        plan_id: 7,
        wechat_resume_token: 'resume-subscription-7',
      }),
    )
    expect(locationState.href).toContain('/api/v1/auth/oauth/wechat/payment/start?')
    expect(new URL(locationState.href, 'http://localhost').searchParams.get('redirect')).toBe(
      '/purchase?from=wechat&payment_type=wxpay&order_type=subscription&plan_id=7',
    )

    Object.defineProperty(window, 'location', {
      configurable: true,
      value: originalLocation,
    })
  })

  // Mobile WeChat creation fails with a recoverable scenario error. Checkout must request
  // desktop QR parameters and publish the replacement waiting state only after a valid QR reply.
  it('falls back to QR flow when mobile WeChat payment is unavailable', async () => {
    routeState.query = {
      wechat_resume: '1',
      wechat_resume_token: 'resume-token-h5',
      payment_type: 'wxpay_direct',
    }
    createOrder
      .mockRejectedValueOnce({ reason: 'WECHAT_H5_NOT_AUTHORIZED' })
      .mockResolvedValueOnce({
        order_id: 778,
        amount: 88,
        pay_amount: 88,
        fee_rate: 0,
        expires_at: '2099-01-01T00:10:00.000Z',
        payment_type: 'wxpay',
        qr_code: 'weixin://wxpay/bizpayurl?pr=fallback-native',
        out_trade_no: 'sub2_qr_778',
      })

    shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()
    await flushPromises()

    expect(createOrder).toHaveBeenNthCalledWith(
      1,
      expect.objectContaining({
        payment_type: 'wxpay',
        is_mobile: true,
        wechat_resume_token: 'resume-token-h5',
      }),
    )
    expect(createOrder).toHaveBeenNthCalledWith(
      2,
      expect.objectContaining({
        payment_type: 'wxpay',
        is_mobile: false,
        payment_source: 'hosted_redirect',
      }),
    )
    expect(showWarning).toHaveBeenCalledWith('payment.errors.mobilePaymentFallbackToQr')
    expect(showError).not.toHaveBeenCalled()
    expect(window.localStorage.getItem(PAYMENT_RECOVERY_STORAGE_KEY)).toContain(
      'weixin://wxpay/bizpayurl?pr=fallback-native',
    )
  })
})

describe('PaymentView Stripe billing form', () => {
  beforeEach(() => {
    routeState.path = '/purchase'
    routeState.query = {}
    routerReplace.mockReset().mockResolvedValue(undefined)
    routerPush.mockReset().mockResolvedValue(undefined)
    routerResolve.mockClear()
    createOrder.mockReset()
    refreshUser.mockReset()
    authUserState.value = {
      username: 'demo-user',
      email: 'buyer@example.com',
      balance: 0,
    }
    fetchActiveSubscriptions.mockReset().mockResolvedValue(undefined)
    showError.mockReset()
    showInfo.mockReset()
    showWarning.mockReset()
    getCheckoutInfo.mockReset().mockResolvedValue(stripeCheckoutInfoFixture())
    bridgeInvoke.mockReset()
    activeSubscriptionsState.value = []
    window.localStorage.clear()
  })

  // Stripe checkout starts with account username and registered email. Untouched billing fields
  // must receive those defaults while optional address fields remain visibly marked as optional.
  it('uses the username and registered email as the Stripe billing defaults and marks optional fields', async () => {
    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          AppLayout: { template: '<main><slot /></main>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    const nameInput = wrapper.get('input[autocomplete="name"]')
    const emailInput = wrapper.get('input[autocomplete="email"]')
    expect((nameInput.element as HTMLInputElement).value).toBe('demo-user')
    expect((emailInput.element as HTMLInputElement).value).toBe('buyer@example.com')
    const labels = wrapper.findAll('label').map((label) => label.text())
    expect(labels).toContain('payment.billing.name')
    expect(labels).toContain('payment.billing.email')
    expect(labels).toContain('payment.billing.countrypayment.billing.optionalMark')
    expect(labels).toContain('payment.billing.postalCodepayment.billing.optionalMark')
    expect(labels).toContain('payment.billing.line1payment.billing.optionalMark')
    expect(labels).toContain('payment.billing.citypayment.billing.optionalMark')
    expect(labels).toContain('payment.billing.statepayment.billing.optionalMark')
  })

  // The account has an email address but no username. Stripe billing must use that email for the
  // default name and retain it as the billing email.
  it('uses the registered email as the Stripe billing name when username is empty', async () => {
    authUserState.value = {
      username: '',
      email: 'buyer@example.com',
      balance: 0,
    }

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          AppLayout: { template: '<main><slot /></main>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    const nameInput = wrapper.get('input[autocomplete="name"]')
    expect((nameInput.element as HTMLInputElement).value).toBe('buyer@example.com')
  })

  // A Stripe method configures fixed and percentage gateway fees. Checkout must display both
  // components and their combined payable amount after the user enters a recharge amount.
  it('shows Stripe fixed and rate fee breakdown on checkout', async () => {
    getCheckoutInfo.mockReset().mockResolvedValue(stripeCheckoutInfoWithFeeFixture())
    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          AppLayout: { template: '<main><slot /></main>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    await wrapper.getComponent({ name: 'AmountInput' }).vm.$emit('update:modelValue', 100)
    await flushPromises()

    expect(wrapper.text()).toContain('payment.fixedFee')
    expect(wrapper.text()).toContain('¥2.50')
    expect(wrapper.text()).toContain('payment.rateFee')
    expect(wrapper.text()).toContain('2.2%')
    expect(wrapper.text()).toContain('¥2.20')
    expect(wrapper.text()).toContain('payment.feeTotal')
    expect(wrapper.text()).toContain('¥4.70')
    expect(wrapper.text()).toContain('¥104.70')
  })

  // The selected payment currency supports three fractional digits. Fixed and percentage fee
  // previews must use that precision when rounding the final gateway charge.
  it('calculates fee preview with three-decimal payment currencies', async () => {
    getCheckoutInfo
      .mockReset()
      .mockResolvedValue(stripeCheckoutInfoWithCurrencyFeeFixture('KWD', 0, 1))
    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          AppLayout: { template: '<main><slot /></main>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    await wrapper.getComponent({ name: 'AmountInput' }).vm.$emit('update:modelValue', 12.345)
    await flushPromises()

    expect(wrapper.text()).toContain('KWD 0.124')
    expect(wrapper.text()).toContain('KWD 12.469')
    expect(wrapper.text()).not.toContain('KWD 12.470')
  })

  // The selected payment currency has no fractional digits. Percentage fees must round upward to
  // whole currency units, and checkout must display the resulting payable amount.
  it('calculates fee preview with zero-decimal payment currencies', async () => {
    getCheckoutInfo
      .mockReset()
      .mockResolvedValue(stripeCheckoutInfoWithCurrencyFeeFixture('JPY', 0, 2.5))
    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          AppLayout: { template: '<main><slot /></main>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    await wrapper.getComponent({ name: 'AmountInput' }).vm.$emit('update:modelValue', 100)
    await flushPromises()

    expect(wrapper.text()).toContain('¥3')
    expect(wrapper.text()).toContain('¥103')
    expect(wrapper.text()).not.toContain('¥102')
  })
})

describe('PaymentView duplicate subscription notice', () => {
  beforeEach(() => {
    routeState.path = '/subscribe'
    routeState.query = {}
    routerReplace.mockReset().mockResolvedValue(undefined)
    routerPush.mockReset().mockResolvedValue(undefined)
    routerResolve.mockClear()
    createOrder.mockReset()
    refreshUser.mockReset()
    authUserState.value = {
      username: 'demo-user',
      email: 'buyer@example.com',
      balance: 0,
    }
    showError.mockReset()
    showInfo.mockReset()
    showWarning.mockReset()
    activeSubscriptionsState.value = [
      {
        id: 99,
        plan_id: 7,
        status: 'active',
      },
    ]
    fetchActiveSubscriptions.mockReset().mockResolvedValue(activeSubscriptionsState.value)
    getCheckoutInfo.mockReset().mockResolvedValue(checkoutInfoWithPlansFixture())
    bridgeInvoke.mockReset()
    window.localStorage.clear()
  })

  // The user selects a plan that already has an active subscription. Checkout must show the
  // duplicate acknowledgement before replacing the plan list with purchase confirmation.
  it('requires confirmation before selecting an already active plan', async () => {
    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          AppLayout: { template: '<main><slot /></main>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    await wrapper
      .getComponent({ name: 'SubscriptionCatalog' })
      .vm.$emit('select', checkoutInfoWithPlansFixture().data.plans[0])
    await flushPromises()

    const dialog = wrapper.getComponent({ name: 'ConfirmDialog' })
    expect(dialog.props('show')).toBe(true)
    expect(dialog.props('title')).toBe('payment.duplicatePlan.title')
    expect(wrapper.findAllComponents({ name: 'SubscriptionCatalog' })).toHaveLength(1)

    await dialog.vm.$emit('confirm')
    await flushPromises()

    expect(wrapper.findAllComponents({ name: 'SubscriptionCatalog' })).toHaveLength(0)
    expect(wrapper.text()).toContain('payment.createOrder')
  })
})

describe('PaymentView payment help text', () => {
  beforeEach(() => {
    routeState.path = '/purchase'
    routeState.query = {}
    routerReplace.mockReset().mockResolvedValue(undefined)
    routerPush.mockReset().mockResolvedValue(undefined)
    routerResolve.mockClear()
    createOrder.mockReset()
    refreshUser.mockReset()
    authUserState.value = {
      username: 'demo-user',
      email: 'buyer@example.com',
      balance: 0,
    }
    fetchActiveSubscriptions.mockReset().mockResolvedValue(undefined)
    showError.mockReset()
    showInfo.mockReset()
    showWarning.mockReset()
    getCheckoutInfo.mockReset().mockResolvedValue({
      data: {
        ...checkoutInfoFixture().data,
        help_text:
          '**发票说明**\\n\\n[联系站长](https://example.com/invoice)<script>alert(1)</script>',
      },
    })
    bridgeInvoke.mockReset()
    activeSubscriptionsState.value = []
    window.localStorage.clear()
  })

  // Administrator help text contains Markdown and an embedded script tag. Checkout must render
  // the formatted text and link while removing executable markup before display.
  it('renders help text as sanitized Markdown', async () => {
    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          AppLayout: { template: '<main><slot /></main>' },
          PaymentHelpNote: false,
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    const help = wrapper.get('.payment-help-markdown')
    expect(help.find('strong').text()).toBe('发票说明')
    expect(help.find('a').attributes('href')).toBe('https://example.com/invoice')
    expect(help.html()).not.toContain('<script>')
  })

  // A buyer opens checkout with a subscription plan selected. The order summary
  // must still show the configured payment instructions and previewable image.
  it('shows payment help below the subscription order summary', async () => {
    const imageUrl = 'https://example.com/contact.png'
    const wrapper = await mountSubscriptionConfirm({
      checkout: { help_text: '**订阅说明**', help_image_url: imageUrl },
    })

    expect(wrapper.text()).toContain('payment.confirmSubscription')
    expect(wrapper.get('aside .payment-help-markdown strong').text()).toBe('订阅说明')
    const image = wrapper.get('aside img')
    expect(image.attributes('src')).toBe(imageUrl)
    await image.trigger('click')
    expect(wrapper.get('teleport-stub img').attributes('src')).toBe(imageUrl)
  })
})

// Invalid entitlements must stop checkout even when the principal fits the selected
// payment method. These cases exercise the page's validation and submission boundary.
describe('PaymentView credit amount validation', () => {
  // Tiny and oversized global rates cannot produce a payable order. The page explains
  // the credit problem and keeps payment disabled without sending a create request.
  it.each([1e-8, 1e11, 1e308])('blocks unfulfillable credits at rate %s', async (rate) => {
    createOrder.mockReset()
    routeState.path = '/purchase'
    routeState.query = {}
    getCheckoutInfo.mockResolvedValue(
      checkoutInfoFixture({
        balance_recharge_multiplier: rate,
      }),
    )
    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          MotionTransition: motionTransitionStub,
          AppLayout: { template: '<div><slot /></div>' },
          RouterLink: true,
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()
    wrapper.getComponent(AmountInput).vm.$emit('update:modelValue', 100)
    await flushPromises()
    expect(wrapper.text()).toContain('payment.errors.INVALID_CREDITED_AMOUNT')
    const pay = wrapper
      .findAll('button')
      .find((button) => button.text().includes('payment.createOrder'))!
    expect(pay.attributes('disabled')).toBeDefined()
    await pay.trigger('click')
    expect(createOrder).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})

// Personal recharge terms retain the selected currency and site unit while distinguishing
// inherited, equal, lower, and one-to-one rates through the actual translation component.
describe('PaymentView personal recharge rate', () => {
  // Rendering both locales with real named slots protects the deleted global number,
  // emphasized personal number, accessible explanation, and credited balance calculation.
  it.each([
    ['en', 18, 10, true],
    ['zh', 18, 10, true],
    ['en', 0.5, 10, true],
    ['zh', 1, 10, true],
    ['en', 10, 10, false],
  ] as const)(
    'renders %s personal rate %s against %s',
    async (locale, rate, globalRate, struck) => {
      routeState.path = '/purchase'
      routeState.query = {}
      getCheckoutInfo.mockResolvedValue(
        checkoutInfoFixture({
          balance_recharge_multiplier: rate,
          default_balance_recharge_multiplier: globalRate,
          user_balance_recharge_multiplier: rate,
        }),
      )
      const wrapper = shallowMount(PaymentView, {
        global: {
          plugins: [createPinia(), createI18n({ legacy: false, locale, messages: { en, zh } })],
          stubs: {
            I18nT: false,
            RouterLink: true,
            MotionTransition: motionTransitionStub,
            AppLayout: { template: '<div><slot /></div>' },
            Teleport: true,
            Transition: false,
          },
        },
      })
      await flushPromises()
      wrapper.getComponent(AmountInput).vm.$emit('update:modelValue', 100)
      await flushPromises()
      const personal = wrapper.get('[data-test="personal-recharge-rate"]')
      expect(personal.text()).toBe(rate.toFixed(2))
      expect(personal.classes()).toEqual(
        expect.arrayContaining(['text-primary-600', 'dark:text-primary-400', 'font-semibold']),
      )
      expect(wrapper.find('[data-test="default-recharge-rate"]').exists()).toBe(struck)
      expect(wrapper.get('[data-test="recharge-rate-preview"]').text()).toContain('CNY')
      expect(translate).toHaveBeenCalledWith(
        'payment.personalRechargeRateAccessible',
        expect.objectContaining({ amount: rate.toFixed(2), defaultAmount: '10.00' }),
      )
      const summary = wrapper.get('[data-test="recharge-rate-preview"]').element.parentElement
      expect(summary?.textContent).toContain(
        (100 * rate).toLocaleString('en-US', {
          minimumFractionDigits: 2,
          maximumFractionDigits: 2,
        }),
      )
      wrapper.unmount()
    },
  )
})

// Hosted cryptocurrency creation can time out after the server saves its order. The
// purchase page must retain that identity through the waiting panel and a later remount.
describe('PaymentView EPUSDT recovery', () => {
  // The gateway returns an unconfirmed creation with saved personal-rate credit. Checkout
  // enters its waiting state once and reloads that same order without another submission.
  it('retains an unconfirmed cryptocurrency order across checkout reloads', async () => {
    routeState.path = '/purchase'
    routeState.query = {}
    window.localStorage.clear()
    createOrder.mockReset().mockRejectedValueOnce({
      reason: 'PAYMENT_CREATE_UNCONFIRMED',
      metadata: {
        order_id: '501',
        out_trade_no: 'tr_crypto_recovery',
        amount: '1800',
        pay_amount: '100',
        currency: 'CNY',
        expires_at: new Date(Date.now() + 15 * 60 * 1000).toISOString(),
      },
    })
    getCheckoutInfo.mockReset().mockResolvedValue(
      checkoutInfoFixture({
        methods: { epusdt: checkoutInfoFixture().data.methods.wxpay },
        balance_recharge_multiplier: 18,
        default_balance_recharge_multiplier: 10,
        user_balance_recharge_multiplier: 18,
      }),
    )
    const options = {
      global: {
        plugins: [createPinia()],
        stubs: {
          MotionTransition: motionTransitionStub,
          AppLayout: { template: '<div><slot /></div>' },
          RouterLink: true,
          Teleport: true,
          Transition: false,
        },
      },
    }
    const wrapper = shallowMount(PaymentView, options)
    await flushPromises()
    wrapper.getComponent(AmountInput).vm.$emit('update:modelValue', 100)
    await flushPromises()
    const submit = wrapper
      .findAll('button')
      .find((button) => button.text().includes('payment.crypto.cashier'))!
    await submit.trigger('click')
    await flushPromises()
    expect(createOrder).toHaveBeenCalledTimes(1)
    expect(wrapper.getComponent(PaymentStatusPanel).props('orderId')).toBe(501)
    expect(wrapper.getComponent(PaymentStatusPanel).props('payUrl')).toBe('')
    expect(JSON.parse(window.localStorage.getItem(PAYMENT_RECOVERY_STORAGE_KEY)!)).toMatchObject({
      orderId: 501,
      outTradeNo: 'tr_crypto_recovery',
      amount: 1800,
      payAmount: 100,
      paymentType: 'epusdt',
      paymentMode: 'popup',
    })
    wrapper.unmount()
    const restored = shallowMount(PaymentView, options)
    await flushPromises()
    expect(restored.getComponent(PaymentStatusPanel).props('orderId')).toBe(501)
    expect(createOrder).toHaveBeenCalledTimes(1)
    restored.unmount()
    window.localStorage.clear()
  })
})
