<template>
  <section class="space-y-5">
    <div class="card flex flex-wrap items-center justify-between gap-4 p-5">
      <p class="min-w-0 flex-1 basis-72 text-sm text-gray-600 dark:text-dark-300">
        {{ t('creditPacks.adminDescription') }}
      </p>
      <div class="flex flex-wrap gap-2">
        <button
          type="button"
          class="btn btn-secondary btn-icon"
          :title="t('common.refresh')"
          :disabled="loading"
          @click="load"
        >
          <Icon name="refresh" size="sm" />
        </button>
        <button type="button" class="btn btn-primary" :disabled="loading || failed" @click="edit()">
          <Icon name="plus" size="sm" />{{ t('creditPacks.create') }}
        </button>
      </div>
    </div>
    <p v-if="failed" role="alert" class="text-sm text-red-600 dark:text-red-400">{{
      t('creditPacks.failed')
    }}</p>
    <p v-else-if="loading" role="status" class="text-sm text-gray-500">{{ t('common.loading') }}</p>
    <p
      v-else-if="!plans.length"
      class="card p-8 text-center text-sm text-gray-500 dark:text-dark-400"
      >{{ t('creditPacks.emptyAdmin') }}</p
    >
    <div v-else class="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
      <CreditPackPlanCard v-for="plan in plans" :key="plan.id" :plan="plan" admin>
        <button type="button" class="btn btn-secondary btn-sm" @click="edit(plan)">{{
          t('common.edit')
        }}</button>
      </CreditPackPlanCard>
    </div>
    <BaseDialog
      :show="!!draft"
      :title="t(draft?.id ? 'creditPacks.edit' : 'creditPacks.create')"
      width="normal"
      @close="close"
    >
      <form v-if="draft" id="credit-pack-form" class="space-y-4" @submit.prevent="save">
        <label class="block">
          <span class="input-label">{{ t('creditPacks.name') }}</span>
          <input v-model.trim="draft.name" class="input" name="name" maxlength="100" required />
        </label>
        <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <label v-for="field in fields" :key="field.key" class="min-w-0">
            <span class="input-label">{{ t(`creditPacks.${field.label}`) }}</span>
            <input
              v-model.number="draft[field.key]"
              :name="field.key"
              class="input"
              type="number"
              :min="field.min"
              :max="field.max"
              :step="field.step"
              required
            />
          </label>
        </div>
        <p v-if="draft.id" class="text-sm tabular-nums">
          {{
            t('creditPacks.issued', {
              count: draft.issued,
              total: draft.issuance_limit || t('creditPacks.unlimited'),
            })
          }}
        </p>
        <p class="text-xs text-gray-500 dark:text-dark-400">{{ t('creditPacks.limitsHint') }}</p>
        <fieldset>
          <legend class="input-label">{{ t('creditPacks.groups') }}</legend>
          <div
            v-if="options.length"
            class="grid max-h-menu-sm grid-cols-1 gap-2 overflow-y-auto sm:grid-cols-2"
          >
            <label v-for="group in options" :key="group.id" class="flex items-center gap-2 text-sm">
              <input v-model="draft.group_ids" type="checkbox" class="checkbox" :value="group.id" />
              <span class="min-w-0 break-words">{{ group.name }}</span>
            </label>
          </div>
          <p class="mt-2 text-xs text-gray-500 dark:text-dark-400">{{
            t('creditPacks.groupsHint')
          }}</p>
        </fieldset>
        <div class="flex items-center justify-between gap-2 text-sm">
          <span>{{ t('creditPacks.enable') }}</span>
          <Toggle v-model="draft.enabled" :aria-label="t('creditPacks.enable')" />
        </div>
        <p v-if="validationError" role="alert" class="text-sm text-red-600 dark:text-red-400">{{
          t(validationError)
        }}</p>
      </form>
      <template #footer>
        <button class="btn btn-secondary" type="button" :disabled="saving" @click="close">{{
          t('common.cancel')
        }}</button>
        <button
          class="btn btn-primary"
          type="submit"
          form="credit-pack-form"
          :disabled="saving || !!validationError"
          >{{ t('common.save') }}</button
        >
      </template>
    </BaseDialog>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { listCreditPackPlans, saveCreditPackPlan } from '@/api/admin/creditPacks'
import { getOptions } from '@/api/admin/groups'
import { creditPackError, type CreditPackPlan } from '@/api/creditPacks'
import type { AdminGroupSummary } from '@/api/groups.types'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Toggle from '@/components/common/Toggle.vue'
import Icon from '@/components/icons/Icon.vue'
import CreditPackPlanCard from '@/components/payment/CreditPackPlanCard.vue'
import { useAppStore } from '@/stores/app'

// CreditPacksPanel.vue edits sales terms against the revision shown to the administrator.
// Issuance is cumulative, so lowering a cap also requires a fresh check when saving.
// New plans start with no daily, weekly or monthly spending ceiling.

const { t } = useI18n()
const app = useAppStore()
const plans = ref<CreditPackPlan[]>([])
const groups = ref<AdminGroupSummary[]>([])
const draft = ref<CreditPackPlan | null>(null)
const loading = ref(true)
const failed = ref(false)
const saving = ref(false)
const money = { step: 0.00000001, max: 999999999999.9999 }
const fields = [
  { key: 'price', label: 'price', min: money.step, ...money },
  { key: 'total', label: 'total', min: money.step, ...money },
  { key: 'daily_limit', label: 'daily', min: 0, ...money },
  { key: 'weekly_limit', label: 'weekly', min: 0, ...money },
  { key: 'monthly_limit', label: 'monthly', min: 0, ...money },
  { key: 'validity_days', label: 'days', min: 1, max: 36500, step: 1 },
  { key: 'purchase_limit', label: 'purchaseLimit', min: 0, max: 2147483647, step: 1 },
  { key: 'issuance_limit', label: 'issuanceLimit', min: 0, max: 2147483647, step: 1 },
] as const

const missingGroups = computed(
  () => draft.value?.group_ids.filter((id) => !groups.value.some((group) => group.id === id)) ?? [],
)
const options = computed(() => [
  ...groups.value,
  ...missingGroups.value.map((id) => ({
    id,
    name: `#${id} (${t('creditPacks.unavailableGroup')})`,
  })),
])
const validationError = computed(() => {
  const plan = draft.value
  if (!plan) return ''
  if (plan.issuance_limit > 0 && plan.issuance_limit < plan.issued) return 'creditPacks.underIssued'
  if (plan.enabled && missingGroups.value.length) return 'creditPacks.missingGroup'
  if (plan.price > 0 && plan.total <= plan.price) return 'creditPacks.invalid'
  return ''
})

async function load() {
  loading.value = true
  failed.value = false
  try {
    const [catalog, choices] = await Promise.all([listCreditPackPlans(), getOptions(true)])
    plans.value = catalog
    groups.value = choices
  } catch {
    failed.value = true
  } finally {
    loading.value = false
  }
}

function edit(plan?: CreditPackPlan) {
  draft.value = plan
    ? { ...plan, group_ids: [...plan.group_ids] }
    : {
        id: 0,
        name: '',
        revision: 0,
        price: 0,
        total: 0,
        daily_limit: 0,
        weekly_limit: 0,
        monthly_limit: 0,
        validity_days: 30,
        purchase_limit: 0,
        issuance_limit: 0,
        issued: 0,
        purchased: 0,
        group_ids: [],
        group_names: [],
        enabled: false,
      }
}

function close() {
  if (!saving.value) draft.value = null
}

async function save() {
  if (!draft.value || saving.value || validationError.value) return
  saving.value = true
  try {
    await saveCreditPackPlan(draft.value)
    app.showSuccess(t('creditPacks.saved'))
    draft.value = null
    await load()
  } catch (error) {
    const reason = creditPackError(error)
    app.showError(t(reason))
    if (reason === 'creditPacks.changed') {
      draft.value = null
      await load()
    }
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>
