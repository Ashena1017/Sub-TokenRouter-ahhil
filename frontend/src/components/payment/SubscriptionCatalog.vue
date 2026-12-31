<template>
  <div class="space-y-6">
    <section v-if="!checkoutPlans && ($slots.owned || packs.length)" class="space-y-3">
      <h2 class="font-semibold">{{ t('creditPacks.owned') }}</h2>
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-3">
        <slot
          name="owned"
          :card-deadlines="cardDeadlines"
          :open-reset="openReset"
          :reset-disabled="resetDisabled"
        />
        <article
          v-for="pack in packs"
          :key="`pack:${pack.id}`"
          class="card min-w-0 space-y-4 break-words p-5"
        >
          <header class="flex flex-wrap items-center justify-between gap-2">
            <h3 class="min-w-0 break-words font-medium"
              >{{ pack.name }} <span class="text-xs text-gray-500">#{{ pack.id }}</span></h3
            >
            <div class="ml-auto flex flex-wrap items-center justify-end gap-2">
              <button
                v-if="applicableCards(pack).length"
                type="button"
                class="btn btn-secondary btn-sm"
                :disabled="resetDisabled"
                @click="openReset(pack)"
              >
                {{ t('creditPacks.useCard') }}
              </button>
              <span v-if="!pack.available" class="badge badge-gray">{{ status(pack) }}</span>
              <span v-else class="badge badge-success tabular-nums"
                >{{ t('creditPacks.available') }} {{ quota(pack.available) }}</span
              >
            </div>
          </header>
          <div class="space-y-1 text-xs text-gray-600 empty:hidden dark:text-dark-300">
            <time
              v-for="card in cardDeadlines(pack)"
              :key="card.id"
              :datetime="card.expires_at"
              class="block tabular-nums"
              >{{ card.label }}</time
            >
          </div>
          <div class="space-y-1 text-sm">
            <div class="flex flex-wrap justify-between gap-1">
              <span>{{ t('creditPacks.cumulative') }}</span>
              <span class="font-medium tabular-nums">
                {{ t('creditPacks.used') }} {{ quota(pack.used) }} / {{ quota(pack.total) }}
              </span>
            </div>
            <div class="flex flex-wrap justify-between gap-1">
              <span>{{ t('creditPacks.totalRemaining') }}</span>
              <span class="font-medium tabular-nums">{{
                quota(Math.max(0, pack.total - pack.used))
              }}</span>
            </div>
            <div class="h-2 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700">
              <div
                class="h-full rounded-full bg-primary-500"
                :style="{ width: `${Math.max(0, 100 - (pack.used / pack.total) * 100)}%` }"
              />
            </div>
          </div>
          <div class="space-y-1 text-sm">
            <div
              v-for="row in windows(pack)"
              :key="row.label"
              class="flex flex-wrap justify-between gap-1"
            >
              <span class="text-gray-500 dark:text-dark-400">{{ row.label }}</span>
              <span class="tabular-nums"
                >{{ quota(row.used) }} / {{ limit(row.limit, quota) }}</span
              >
            </div>
            <p v-if="pack.weekly_reset_at" class="text-xs text-gray-500 dark:text-dark-400">
              {{ t('creditPacks.weeklyReset', { date: formatDateTime(pack.weekly_reset_at) }) }}
            </p>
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
            :disabled="loading || buying || usingCard || offersLoading"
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
      v-if="!checkoutPlans"
      :show="!!selectedCard"
      :title="t('creditPacks.useCard')"
      :message="
        selectedCard
          ? t('creditPacks.useCardConfirm', {
              type: cardName(selectedCard),
              target: cardTarget(selectedCard),
              effect: cardEffect(selectedCard),
            })
          : ''
      "
      :confirm-text="t('creditPacks.useCard')"
      :loading="usingCard"
      @confirm="redeemCard"
      @cancel="!usingCard && (selectedCard = null)"
    >
      <fieldset
        v-if="selectedCard && cardChoices.length > 1"
        class="space-y-2"
        :disabled="usingCard"
      >
        <legend class="text-sm font-medium">{{ t('creditPacks.chooseCard') }}</legend>
        <label
          v-for="card in cardChoices"
          :key="card.id"
          class="flex cursor-pointer items-start gap-2 rounded-control border border-gray-200 p-3 text-sm dark:border-dark-600"
        >
          <input v-model="selectedCard" type="radio" name="reset-card" :value="card" class="mt-1" />
          <span class="min-w-0 space-y-1 break-words">
            <span class="block font-medium">{{ cardName(card) }} · {{ cardTarget(card) }}</span>
            <span class="block text-xs">{{ cardEffect(card) }}</span>
            <span class="block text-xs text-gray-500 dark:text-dark-400">
              #{{ card.id }} ·
              {{ t('creditPacks.expires', { date: formatDateTime(card.expires_at) }) }}
            </span>
          </span>
        </label>
      </fieldset>
      <p v-else-if="selectedCard" class="text-xs text-gray-500 dark:text-dark-400">
        {{ t('creditPacks.expires', { date: formatDateTime(selectedCard.expires_at) }) }}
      </p>
    </ConfirmDialog>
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
          {{ t('creditPacks.weekly') }}: {{ limit(target.weekly_limit) }} ·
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
  useResetCard,
  type CreditPack,
  type CreditPackPlan,
  type ResetCard,
} from '@/api/creditPacks'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import CreditPackPlanCard from '@/components/payment/CreditPackPlanCard.vue'
import SubscriptionPlanCard from '@/components/payment/SubscriptionPlanCard.vue'
import { useCreditPackDisplay } from '@/components/payment/useCreditPackDisplay'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { formatDateTime, formatDateTimeToMinute } from '@/utils/format'

// SubscriptionCatalog.vue groups account entitlements and sale offers by what the
// user can do with them. My Subscriptions supplies its plan chains in the owned
// slot. Checkout supplies its own localized offers and handles online selections.
// The catalog loads balance purchases independently of online payment settings.
// The two catalogs can reuse numeric IDs, so only online plans emit selections.
//
// Manual grants show their source and retain any revocation marker in the
// recipient's history. A balance purchase refreshes the wallet and allowances
// even after an uncertain response, before the buyer can confirm another purchase.
// Each active grant offers its own reset cards and the account's shared cards.
// The confirmation shows which grants and lifetime counters the chosen card resets.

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
const { amount, quota, limit, groups } = useCreditPackDisplay()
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

// Selection is separate from consumption so opening a card never spends it.
const resetCards = ref<ResetCard[]>([])
const cardChoices = ref<ResetCard[]>([])
const selectedCard = ref<ResetCard | null>(null)
const usingCard = ref(false)
const resetDisabled = computed(
  () => loading.value || failed.value || usingCard.value || buying.value,
)

// Each grant type has its own ID sequence. The server orders cards by expiry,
// and shared cards stay in one list regardless of the number of active grants.
const cardsByGrant = computed(() => {
  const shared: ResetCard[] = []
  const grants = {
    subscription: new Map<number, ResetCard[]>(),
    credit_pack: new Map<number, ResetCard[]>(),
  }
  for (const card of resetCards.value) {
    if (card.kind === 'all') {
      shared.push(card)
      continue
    }
    const index = grants[card.kind]
    const cards = index.get(card.grant_id)
    if (cards) cards.push(card)
    else index.set(card.grant_id, [card])
  }
  return { shared, ...grants }
})

// applicableCards returns unexpired cards for an active grant. Reaching a
// period limit can leave zero available credit while a reset is still useful.
// Weekly cards require a weekly ceiling, including cards shared by the account.
//
// Both catalogs have their own ID sequences. Look up the grant in its own
// catalog and place its cards first so the dialog defaults to a targeted card
// before offering one that could reset other grants as well.
function applicableCards(grant: UserSubscription | CreditPack) {
  if (grant.revoked_at || ('status' in grant && grant.status !== 'active')) return []
  const now = Date.now()
  if (!(Date.parse(grant.starts_at) <= now && now < Date.parse(grant.expires_at))) return []
  const kind = 'status' in grant ? 'subscription' : 'credit_pack'
  const weeklyLimit = 'status' in grant ? grant.weekly_limit_usd : grant.weekly_limit
  const targeted = cardsByGrant.value[kind].get(grant.id) ?? []
  return [...targeted, ...cardsByGrant.value.shared].filter(
    (card) =>
      now < Date.parse(card.expires_at) && (card.card_type !== 'weekly' || (weeklyLimit ?? 0) > 0),
  )
}

// cardDeadlines puts the earliest expiry first on both kinds of purchased plan.
// Sorting this grant's copy leaves the dialog's preference for targeted cards intact.
function cardDeadlines(grant: UserSubscription | CreditPack) {
  return applicableCards(grant)
    .sort(
      (left, right) =>
        Date.parse(left.expires_at) - Date.parse(right.expires_at) || left.id - right.id,
    )
    .map((card) => ({
      id: card.id,
      expires_at: card.expires_at,
      label: `${cardName(card)} · ${t('creditPacks.expires', { date: formatDateTime(card.expires_at) })}`,
    }))
}

// openReset offers the earliest expiring targeted card first. Account-wide
// cards remain selectable, and their confirmation names the full scope even
// when the user opens the dialog from an individual grant.
function openReset(grant: UserSubscription | CreditPack) {
  if (resetDisabled.value) return
  cardChoices.value = applicableCards(grant)
  selectedCard.value = cardChoices.value[0] ?? null
}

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
    { label: t('creditPacks.week'), used: pack.weekly_used, limit: pack.weekly_limit },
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
    resetCards.value = catalog.reset_cards ?? []
  } catch {
    failed.value = true
  } finally {
    loading.value = false
  }
}

// cardName distinguishes the reset effect from the grant scope.
function cardName(card: ResetCard) {
  return t(card.card_type === 'weekly' ? 'creditPacks.weeklyCard' : 'creditPacks.fullCard')
}

// cardTarget identifies one issued grant or the account's active holdings.
function cardTarget(card: ResetCard) {
  if (card.kind === 'all' && card.card_type === 'weekly') return t('creditPacks.cardAllWeekly')
  if (card.kind === 'all') return t('creditPacks.cardAll')
  const type = t(card.kind === 'credit_pack' ? 'creditPacks.title' : 'creditPacks.standard')
  return `${type} · ${card.plan_name} #${card.grant_id}`
}

// cardEffect shows the server-issued lifetime permission before the user confirms consumption.
function cardEffect(card: ResetCard) {
  if (card.card_type === 'weekly') return t('creditPacks.weeklyEffect')
  if (card.kind === 'subscription') return t('creditPacks.cardRegular')
  return t(card.reset_total ? 'creditPacks.cardFull' : 'creditPacks.cardWindows')
}

// redeemCard submits only the selected card ID. The catalog and subscription
// list reload after either outcome because a lost response may follow a committed
// reset. A rejected empty reset leaves the card available for another day.
async function redeemCard() {
  const card = selectedCard.value
  if (!card || loading.value || failed.value || usingCard.value) return
  usingCard.value = true
  try {
    const result = await useResetCard(card.id)
    app.showSuccess(t('creditPacks.resetDone', { ...result }))
  } catch (error) {
    const reason = error && typeof error === 'object' && 'reason' in error ? error.reason : ''
    if (reason === 'NO_RESETTABLE_USAGE') app.showError(t('creditPacks.noUsage'))
    else if (reason === 'RESET_CARD_UNAVAILABLE') app.showError(t('creditPacks.cardUnavailable'))
    else app.showError(t('creditPacks.cardFailed'))
  } finally {
    selectedCard.value = null
    emit('refresh')
    await load()
    usingCard.value = false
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
