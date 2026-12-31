<template>
  <article class="card flex min-w-0 flex-col gap-4 p-5">
    <header class="flex flex-wrap items-center justify-between gap-2">
      <h3 class="break-words font-semibold text-gray-900 dark:text-dark-50">{{ plan.name }}</h3>
      <span v-if="admin" class="badge" :class="plan.enabled ? 'badge-success' : 'badge-gray'">
        {{ t(plan.enabled ? 'creditPacks.enabled' : 'creditPacks.disabled') }}
      </span>
      <span v-else class="badge badge-gray">{{
        t('creditPacks.validity', { days: plan.validity_days })
      }}</span>
    </header>
    <div class="grid grid-cols-2 gap-3 rounded-control bg-gray-50 p-3 dark:bg-dark-800">
      <div v-for="field in ['price', 'total'] as const" :key="field" class="min-w-0">
        <div class="text-xs text-gray-500 dark:text-dark-400">{{ t(`creditPacks.${field}`) }}</div>
        <div
          class="mt-1 break-words text-lg font-semibold tabular-nums text-gray-900 dark:text-dark-50"
        >
          {{ amount(plan[field]) }}
        </div>
      </div>
    </div>
    <dl class="flex-1 space-y-2 text-sm text-gray-600 dark:text-dark-300">
      <div v-for="row in rows" :key="row.label" class="flex justify-between gap-4">
        <dt class="shrink-0">{{ row.label }}</dt>
        <dd class="min-w-0 break-words text-right font-medium">{{ row.value }}</dd>
      </div>
    </dl>
    <div
      class="flex flex-wrap items-center justify-between gap-2 border-t border-gray-100 pt-4 dark:border-dark-700"
    >
      <div class="space-y-1 text-xs text-gray-500 dark:text-dark-400">
        <p>{{
          t('creditPacks.issued', {
            count: plan.issued,
            total: plan.issuance_limit || t('creditPacks.unlimited'),
          })
        }}</p>
        <p v-if="plan.issuance_limit">{{
          t('creditPacks.remaining', { count: Math.max(0, plan.issuance_limit - plan.issued) })
        }}</p>
      </div>
      <slot />
    </div>
  </article>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { CreditPackPlan } from '@/api/creditPacks'
import { useCreditPackDisplay } from './useCreditPackDisplay'

// CreditPackPlanCard.vue shows the same period limits and remaining stock in
// both catalogs. Buyers see their personal purchase progress. Administrators
// see the configured purchase limit and whether the plan is listed.

const props = defineProps<{ plan: CreditPackPlan; admin?: boolean }>()
const { t } = useI18n()
const { amount, limit, groups } = useCreditPackDisplay()

const rows = computed(() => {
  const plan = props.plan
  const values = [
    { label: t('creditPacks.daily'), value: limit(plan.daily_limit) },
    { label: t('creditPacks.weekly'), value: limit(plan.weekly_limit) },
    { label: t('creditPacks.monthly'), value: limit(plan.monthly_limit) },
    { label: t('creditPacks.groups'), value: groups(plan.group_names) },
    {
      label: t('creditPacks.purchaseLimit'),
      value: props.admin
        ? plan.purchase_limit || t('creditPacks.unlimited')
        : t('creditPacks.purchased', {
            count: plan.purchased,
            total: plan.purchase_limit || t('creditPacks.unlimited'),
          }),
    },
  ]
  if (props.admin) values.push({ label: t('creditPacks.days'), value: plan.validity_days })
  return values
})
</script>
