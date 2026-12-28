<template>
  <BaseDialog
    :show="true"
    :title="t('admin.users.balanceAlert.title')"
    width="narrow"
    @close="!saving && emit('close')"
  >
    <div class="space-y-5">
      <div class="flex items-center gap-3 rounded-surface bg-surface-subtle p-4">
        <UserAvatar
          :avatar-url="user.avatar_url || ''"
          :user-id="user.id"
          :alt="user.email"
          size-class="h-10 w-10"
        />
        <div class="min-w-0">
          <p class="break-all font-medium text-gray-900 dark:text-white">{{ user.email }}</p>
          <p class="text-sm text-gray-500 dark:text-dark-400">
            {{ t('admin.users.currentBalance') }}: {{ displayedBalance }}
          </p>
        </div>
      </div>
      <p v-if="loading" role="status" class="text-sm">{{ t('common.loading') }}</p>
      <div v-else-if="!settings" class="flex items-center justify-between gap-3">
        <p role="alert" class="text-sm text-red-600 dark:text-red-400">
          {{ t('admin.users.balanceAlert.loadFailed') }}
        </p>
        <button type="button" class="btn btn-secondary" @click="load">{{
          t('common.retry')
        }}</button>
      </div>
      <form v-else id="balance-alert-form" class="space-y-4" @submit.prevent="save">
        <div class="flex items-center justify-between gap-3">
          <label for="balance-alert-switch" class="text-sm font-medium">
            {{ t('admin.users.balanceAlert.enable') }}
          </label>
          <Toggle id="balance-alert-switch" v-model="enabled" :disabled="saving" />
        </div>
        <div v-if="enabled" class="space-y-2">
          <label for="balance-alert-threshold" class="input-label">
            {{ t('admin.users.balanceAlert.threshold') }}
          </label>
          <div class="relative">
            <div class="input-icon font-medium text-gray-500">{{ balanceUnitSymbol }}</div>
            <input
              id="balance-alert-threshold"
              v-model.number="threshold"
              type="number"
              inputmode="decimal"
              min="0.00000001"
              step="any"
              required
              :disabled="saving"
              class="input input-has-icon input-icon-text"
            />
          </div>
          <p
            v-if="threshold !== '' && !valid"
            role="alert"
            class="text-sm text-red-600 dark:text-red-400"
          >
            {{ t('admin.users.balanceAlert.invalid') }}
          </p>
          <p v-if="willAlert" class="text-sm text-amber-700 dark:text-amber-400">
            {{ t('admin.users.balanceAlert.alreadyLow') }}
          </p>
          <p class="text-sm text-gray-500 dark:text-dark-400">{{
            t('admin.users.balanceAlert.rule')
          }}</p>
        </div>
        <p class="break-words rounded-control bg-surface-subtle p-3 text-sm">
          {{ t('admin.users.balanceAlert.recipient', { email: settings.recipient_email }) }}
        </p>
      </form>
    </div>
    <template #footer>
      <div class="flex justify-end gap-3">
        <button type="button" class="btn btn-secondary" :disabled="saving" @click="emit('close')">
          {{ t('common.cancel') }}
        </button>
        <button
          type="submit"
          form="balance-alert-form"
          class="btn btn-primary"
          :disabled="!settings || !valid || saving"
        >
          {{ saving ? t('common.saving') : t('common.save') }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { UserBalanceAlert } from '@/api/admin/users'
import type { AdminUser } from '@/api/admin/users.types'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Toggle from '@/components/common/Toggle.vue'
import UserAvatar from '@/components/common/UserAvatar.vue'
import { useBalanceDisplay } from '@/composables/useBalanceDisplay'
import { useAppStore } from '@/stores/app'

// UserBalanceAlertModal.vue edits one administrator-owned low balance alert.
// UsersView mounts a fresh editor per account, so a late load can only fill
// the original dialog's draft. The server supplies the read-only destination
// separately from the threshold and never receives a recipient from the form.

// The selected account owns this dialog instance until the parent dismisses it.
const props = defineProps<{
  user: AdminUser // Selected administrator table row.
}>()
const emit = defineEmits<{
  close: [] // Request parent dismissal.
}>()

// Shared panel services supply translated text, wallet display units and save feedback.
const { t } = useI18n()
const appStore = useAppStore()
const { balanceUnitSymbol, formatBalanceAmount } = useBalanceDisplay()

// displayedBalance preserves wallet precision so rounding never makes a low
// balance look equal to the configured threshold in the preview.
const displayedBalance = computed(() => {
  const fraction = props.user.balance.toFixed(8).split('.')[1].replace(/0+$/, '')
  return formatBalanceAmount(props.user.balance, { fractionDigits: Math.max(2, fraction.length) })
})

// The original cutoff distinguishes a newly low account from a continuing
// episode. Changing the cutoff while still low does not reset the email count.
const settings = ref<UserBalanceAlert | null>(null)
const loading = ref(true)
const saving = ref(false)
const enabled = ref(false)
const threshold = ref<number | ''>('')

// The wallet supports twelve integer and eight fractional digits. An empty draft
// is valid only when disabling monitoring, which clears the server cutoff.
const valid = computed(() => {
  if (!enabled.value) return true
  const amount = threshold.value
  return (
    typeof amount === 'number' &&
    amount > 0 &&
    amount < 1e12 &&
    Number(amount.toFixed(8)) === amount
  )
})
const willAlert = computed(
  () =>
    enabled.value &&
    valid.value &&
    (!settings.value?.enabled || props.user.balance >= settings.value.threshold) &&
    Number(threshold.value) > props.user.balance,
)

// load reads the administrator-only configuration for this mounted account. A
// failed request leaves the form unavailable until a successful retry, preventing
// a missing response from being mistaken for an explicitly disabled alert.
async function load() {
  loading.value = true
  try {
    settings.value = await adminAPI.users.getBalanceAlert(props.user.id)
    enabled.value = settings.value.enabled
    threshold.value = settings.value.threshold || ''
  } catch {
    settings.value = null
  } finally {
    loading.value = false
  }
}

// save submits the switch and validated cutoff for the mounted user. It blocks
// duplicate submissions and closes only after persistence, leaving the editable
// values in place if the administrator needs to retry.
async function save() {
  if (!settings.value || !valid.value || saving.value) return
  saving.value = true
  try {
    await adminAPI.users.updateBalanceAlert(
      props.user.id,
      enabled.value,
      enabled.value ? Number(threshold.value) : 0,
    )
    appStore.showSuccess(t('admin.users.balanceAlert.saved'))
    emit('close')
  } catch {
    appStore.showError(t('admin.users.balanceAlert.saveFailed'))
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>
