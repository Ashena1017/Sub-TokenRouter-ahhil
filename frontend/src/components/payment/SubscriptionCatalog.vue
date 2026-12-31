<template>
  <div class="space-y-6">
    <section v-if="!checkoutPlans && ($slots.owned || packs.length)" class="space-y-3">
      <h2 class="font-semibold">{{ t('creditPacks.owned') }}</h2>
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-3">
        <slot name="owned" />
        <article
          v-for="pack in packs"
          :key="`pack:${pack.id}`"
          class="card min-w-0 space-y-4 break-words p-5"
        >
          <header class="flex flex-wrap items-center justify-between gap-2">
            <h3 class="break-words font-medium"
              >{{ pack.name }} <span class="text-xs text-gray-500">#{{ pack.id }}</span></h3
            >
            <span v-if="!pack.available" class="badge badge-gray">{{ status(pack) }}</span>
            <span v-else class="badge badge-success"
              >{{ t('creditPacks.available') }} {{ amount(pack.available, 10) }}</span
            >
          </header>
          <div class="space-y-1 text-sm">
            <div class="flex flex-wrap justify-between gap-1">
              <span>{{ t('creditPacks.totalRemaining') }}</span>
              <span class="font-medium tabular-nums"
                >{{ amount(Math.max(0, pack.total - pack.used), 10) }} /
                {{ amount(pack.total) }}</span
              >
            </div>
            <div class="h-2 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700">
              <div
                class="h-full rounded-full bg-primary-500"
                :style="{ width: `${Math.max(0, 100 - (pack.used / pack.total) * 100)}%` }"
              />
            </div>
          </div>
          <div class="grid gap-2 text-sm sm:grid-cols-2">
            <div v-for="row in windows(pack)" :key="row.label">
              <p class="text-xs text-gray-500 dark:text-dark-400">{{ row.label }}</p>
              <p class="tabular-nums">{{ amount(row.used, 10) }} / {{ limit(row.limit) }}</p>
            </div>
          </div>
          <footer class="space-y-1 text-xs text-gray-500 dark:text-dark-400">
            <p>{{ t('creditPacks.groups') }}: {{ groups(pack.group_names) }}</p>
            <p
              ><template v-if="pack.granted">{{ t('creditPacks.granted') }}</template>
              <template v-else>{{ t('creditPacks.price') }}: {{ amount(pack.price) }}</template> ·
              {{ t('creditPacks.expires', { date: formatDateTimeToMinute(pack.expires_at) }) }}</p
            >
          </footer>
        </article>
      </div>
    </section>
    <section class="space-y-3" :aria-label="t('creditPacks.shop')">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <h2 class="font-semibold">{{ t('creditPacks.shop') }}</h2>
        <div class="flex items-center gap-3">
          <p v-if="plans.length" class="text-sm text-gray-600 dark:text-dark-300">
            {{ t('creditPacks.balance') }}
            <span class="font-semibold tabular-nums">{{ amount(auth.user?.balance ?? 0) }}</span>
          </p>
          <button
            type="button"
            class="btn btn-secondary btn-icon"
            :title="t('common.refresh')"
            :disabled="loading || buying || offersLoading"
            @click="refresh"
          >
            <Icon name="refresh" size="sm" />
          </button>
        </div>
      </div>
      <p
        v-if="failed || offersFailed"
        role="alert"
        class="text-sm text-red-600 dark:text-red-400"
        >{{ t('creditPacks.failed') }}</p
      >
      <p v-if="loading || offersLoading" role="status" class="text-sm text-gray-500">{{
        t('common.loading')
      }}</p>
      <slot
        v-else-if="!failed && !offersFailed && !plans.length && !onlinePlans.length"
        name="empty"
      >
        <p class="card p-5 text-sm text-gray-500">{{ t('creditPacks.empty') }}</p>
      </slot>
      <div
        v-if="plans.length || onlinePlans.length"
        class="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-3"
      >
        <SubscriptionPlanCard
          v-for="plan in onlinePlans"
          :key="`plan:${plan.id}`"
          :plan="plan"
          :active-subscriptions="subscriptions"
          @select="emit('select', $event)"
        />
        <CreditPackPlanCard v-for="plan in plans" :key="`pack:${plan.id}`" :plan="plan">
          <button
            type="button"
            class="btn btn-primary"
            :disabled="loading || failed || buying || !!unavailable(plan)"
            @click="target = plan"
          >
            {{ unavailable(plan) || t('creditPacks.buy') }}
          </button>
        </CreditPackPlanCard>
      </div>
    </section>
    <ConfirmDialog
      :show="!!target"
      :title="t('creditPacks.confirmTitle')"
      :message="
        target
          ? t('creditPacks.confirm', {
              name: target.name,
              price: amount(target.price),
              total: amount(target.total),
              days: target.validity_days,
            })
          : ''
      "
      :confirm-text="t('creditPacks.buy')"
      :loading="buying"
      @confirm="purchase"
      @cancel="!buying && (target = null)"
    >
      <div v-if="target" class="space-y-2 text-sm text-gray-600 dark:text-dark-300">
        <p
          >{{ t('creditPacks.daily') }}: {{ limit(target.daily_limit) }} ·
          {{ t('creditPacks.monthly') }}: {{ limit(target.monthly_limit) }}</p
        >
        <p>{{ t('creditPacks.groups') }}: {{ groups(target.group_names) }}</p>
        <p class="text-xs">{{ t('creditPacks.description') }}</p>
        <p class="text-xs">{{ t('creditPacks.windows') }}</p>
        <p class="text-xs">{{ t('creditPacks.groupsHintBuyer') }}</p>
      </div>
    </ConfirmDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { paymentAPI } from '@/api/payment'
import type { SubscriptionPlan } from '@/api/payment.types'
import type { UserSubscription } from '@/api/subscriptions.types'
import {
  creditPackError,
  getCreditPacks,
  purchaseCreditPack,
  type CreditPack,
  type CreditPackPlan,
} from '@/api/creditPacks'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import CreditPackPlanCard from '@/components/payment/CreditPackPlanCard.vue'
import SubscriptionPlanCard from '@/components/payment/SubscriptionPlanCard.vue'
import { useCreditPackDisplay } from '@/components/payment/useCreditPackDisplay'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { formatDateTimeToMinute } from '@/utils/format'

// SubscriptionCatalog.vue groups account entitlements and sale offers by what the
// user can do with them. My Subscriptions supplies its plan chains in the owned
// slot. Checkout supplies its own localized offers and handles online selections.
// The catalog loads balance purchases independently of online payment settings.
// The two catalogs can reuse numeric IDs, so only online plans emit selections.
//
// Manual grants show their source and retain any revocation marker in the
// recipient's history. A balance purchase refreshes the wallet and allowances
// even after an uncertain response, before the buyer can confirm another purchase.

const props = defineProps<{
  /** Checkout supplies even an empty list to skip fetching offers and displaying owned plans. */
  checkoutPlans?: SubscriptionPlan[]
  subscriptions?: UserSubscription[] // Active records identify renewals.
}>()
const emit = defineEmits<{
  select: [plan: SubscriptionPlan] // Online checkout selection.
  refresh: [] // Reload account subscription chains.
}>()

// Localized terms, purchase feedback and the current balance come from the account session.
const { t, locale } = useI18n()
const { amount, limit, groups } = useCreditPackDisplay()
const auth = useAuthStore()
const app = useAppStore()

// Each catalog can finish or fail independently, so its status never hides the other offers.
const fetchedPlans = ref<SubscriptionPlan[]>([])
const onlinePlans = computed(() => props.checkoutPlans ?? fetchedPlans.value)
const offersLoading = ref(false)
const offersFailed = ref(false)
const refreshCount = ref(0)
const plans = ref<CreditPackPlan[]>([])
const packs = ref<CreditPack[]>([])
const target = ref<CreditPackPlan | null>(null)
const loading = ref(true)
const buying = ref(false)
const failed = ref(false)

// Each payment-setting or language change invalidates the previous offer request.
// Late responses must not repopulate a disabled catalog or overwrite translated prices.
watch(
  [
    () =>
      !props.checkoutPlans && app.cachedPublicSettings?.payment_enabled === true
        ? locale.value
        : null,
    refreshCount,
  ],
  async ([language], _previous, onCleanup) => {
    offersFailed.value = false
    offersLoading.value = false
    fetchedPlans.value = []
    if (!language) return
    const controller = new AbortController()
    onCleanup(() => controller.abort())
    offersLoading.value = true
    try {
      const { data } = await paymentAPI.getPlans(controller.signal)
      if (!controller.signal.aborted) fetchedPlans.value = data
    } catch {
      if (!controller.signal.aborted) offersFailed.value = true
    } finally {
      if (!controller.signal.aborted) offersLoading.value = false
    }
  },
  { immediate: true },
)

// refresh reloads the user's holdings and prices after a manual retry. Checkout
// supplies its own online plans, so this view refreshes only its balance offers there.
function refresh() {
  refreshCount.value++
  emit('refresh')
  void load()
}

// windows pairs each allowance window with the amount used and its configured limit.
function windows(pack: CreditPack) {
  return [
    { label: t('creditPacks.today'), used: pack.daily_used, limit: pack.daily_limit },
    { label: t('creditPacks.month'), used: pack.monthly_used, limit: pack.monthly_limit },
  ]
}

// status explains why an allowance has no spendable credit. Revocation takes
// precedence over expiry, and exhausted lifetime credit takes precedence over
// a temporary calendar limit when both counters are empty.
function status(pack: CreditPack) {
  if (pack.revoked_at) return t('creditPacks.revoked')
  if (new Date(pack.expires_at).getTime() <= Date.now()) return t('creditPacks.expired')
  return t(pack.used >= pack.total ? 'creditPacks.exhausted' : 'creditPacks.capped')
}

// unavailable returns the first purchase restriction or an empty label for an eligible buyer.
function unavailable(plan: CreditPackPlan) {
  if (plan.issuance_limit && plan.issued >= plan.issuance_limit) return t('creditPacks.soldOut')
  if (plan.purchase_limit && plan.purchased >= plan.purchase_limit)
    return t('creditPacks.limitReached')
  if ((auth.user?.balance ?? 0) < plan.price) return t('creditPacks.insufficient')
  return ''
}

// load refreshes holdings, stock and balance. Failed reads keep the last displayed
// quantities and disable purchases until a refresh supplies current terms.
async function load() {
  loading.value = true
  failed.value = false
  try {
    const [catalog] = await Promise.all([getCreditPacks(), auth.refreshUser()])
    plans.value = catalog.plans
    packs.value = catalog.packs
  } catch {
    failed.value = true
  } finally {
    loading.value = false
  }
}

// purchase submits the confirmed offer once. Refreshing after either outcome lets buyers
// see whether an interrupted request consumed stock and changed their account balance.
async function purchase() {
  const plan = target.value
  if (!plan || loading.value || failed.value || buying.value || unavailable(plan)) return
  buying.value = true
  try {
    await purchaseCreditPack(plan)
    app.showSuccess(t('creditPacks.success'))
  } catch (error) {
    app.showError(t(creditPackError(error)))
  } finally {
    target.value = null
    await load()
    buying.value = false
  }
}

onMounted(load)
</script>
