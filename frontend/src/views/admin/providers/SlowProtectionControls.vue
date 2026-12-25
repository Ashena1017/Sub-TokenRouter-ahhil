<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Select from '@/components/common/Select.vue'
import { getSlowProtection, saveSlowProtection } from '@/api/admin/slowProtection'
import type { SlowProtectionConfig } from '@/api/admin/slowProtection'
import { isAbortError } from '@/utils/abortError'

// SlowProtectionControls.vue edits the single policy above the provider list.
// Draft changes remain local until Save succeeds; health views display the saved
// mode without providing another editor. Explicit calibration and supplier identity
// prevent automatic protection from guessing thresholds or shared upstream ownership.

// This component owns a cancelable initial read and an independently saved draft.
const { t } = useI18n()
const config = ref<SlowProtectionConfig | null>(null)
const domains = ref('')
const expanded = ref(false)
const saving = ref(false)
const error = ref('')
const saved = ref(false)
const controller = new AbortController()
let disposed = false

// Numeric controls expose calibrated units while leaving missing thresholds at zero.
const fields = [
  'window_seconds',
  'min_samples',
  'slow_ms',
  'slow_ratio',
  'error_ratio',
  'max_waiting',
  'sustain_seconds',
  'cooldown_seconds',
  'recovery_seconds',
  'max_attempts',
  'wait_budget_seconds',
  'supplier_attempts',
  'extra_retries_per_minute',
] as const

/** load captures persisted policy and ignores completion after component disposal. */
async function load() {
  try {
    const data = await getSlowProtection(false, controller.signal)
    if (disposed) return
    config.value = data.config
    domains.value = data.config.supplier_groups
      .map((group) => `${group.name}: ${group.provider_ids.join(', ')}`)
      .join('\n')
    error.value = ''
  } catch (cause) {
    if (!disposed && !isAbortError(cause)) error.value = t('admin.slowProtection.loadError')
  }
}

/** save validates explicit domain syntax before persisting the complete administrator draft.
 * A failed save leaves the draft available for correction. No optimistic mode
 * publication occurs, and navigation cannot trigger a second automatic save. */
async function save() {
  if (!config.value || saving.value) return
  saving.value = true
  saved.value = false
  error.value = ''
  try {
    const groups = domains.value
      .split('\n')
      .filter((line) => line.trim())
      .map((line) => {
        const split = line.indexOf(':')
        if (split < 1) throw new Error(t('admin.slowProtection.domainError'))
        const ids = line
          .slice(split + 1)
          .split(',')
          .map((id) => Number(id.trim()))
        if (ids.length < 2 || ids.some((id) => !Number.isSafeInteger(id) || id <= 0))
          throw new Error(t('admin.slowProtection.domainError'))
        return { name: line.slice(0, split).trim(), provider_ids: ids }
      })
    const result = await saveSlowProtection({ ...config.value, supplier_groups: groups })
    if (!disposed) {
      config.value = result
      saved.value = true
    }
  } catch (cause) {
    if (!disposed)
      error.value = cause instanceof Error ? cause.message : t('admin.slowProtection.saveError')
  } finally {
    if (!disposed) saving.value = false
  }
}

// Unmount cancels reads while an explicitly submitted save remains server-owned.
onMounted(load)
onBeforeUnmount(() => {
  disposed = true
  controller.abort()
})
</script>

<template>
  <section class="card mb-4 p-4" :aria-label="t('admin.slowProtection.title')">
    <div class="flex flex-wrap items-center gap-3">
      <h2 class="text-sm font-semibold text-heading">{{ t('admin.slowProtection.title') }}</h2>
      <template v-if="config">
        <Select
          v-model="config.mode"
          class="w-40"
          :options="
            ['off', 'observe', 'automatic'].map((value) => ({
              value,
              label: t(`admin.slowProtection.${value}`),
            }))
          "
          :aria-label="t('admin.slowProtection.mode')"
        />
        <label class="flex items-center gap-2 text-sm"
          ><input v-model="config.basic" type="checkbox" />{{
            t('admin.slowProtection.basic')
          }}</label
        >
        <label class="flex items-center gap-2 text-sm"
          ><input v-model="config.advanced" type="checkbox" />{{
            t('admin.slowProtection.advanced')
          }}</label
        >
        <button
          class="btn btn-secondary"
          type="button"
          :aria-expanded="expanded"
          @click="expanded = !expanded"
          >{{ t('admin.slowProtection.calibration') }}</button
        >
        <button class="btn btn-primary" type="button" :disabled="saving" @click="save">{{
          t('common.save')
        }}</button>
      </template>
    </div>
    <p class="mt-2 text-xs text-muted">{{ t('admin.slowProtection.boundary') }}</p>
    <p v-if="error" role="alert" class="mt-2 text-sm text-red-600">{{ error }}</p>
    <p v-if="saved" role="status" class="mt-2 text-sm text-muted">{{
      t('admin.slowProtection.saved')
    }}</p>
    <div v-if="expanded && config" class="mt-4 space-y-4">
      <p class="text-sm text-muted">{{ t('admin.slowProtection.calibrationHint') }}</p>
      <div class="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
        <label v-for="field in fields" :key="field" class="space-y-1 text-sm">
          <span>{{ t(`admin.slowProtection.fields.${field}`) }}</span>
          <input
            v-model.number="config[field]"
            class="input w-full"
            type="number"
            min="0"
            :step="field.endsWith('ratio') ? 0.01 : 1"
          />
        </label>
      </div>
      <label class="block space-y-1 text-sm">
        <span>{{ t('admin.slowProtection.domains') }}</span>
        <textarea
          v-model="domains"
          class="input w-full"
          rows="3"
          :placeholder="t('admin.slowProtection.domainExample')"
        />
      </label>
      <label class="flex items-center gap-2 text-sm"
        ><input v-model="config.calibrated" type="checkbox" />{{
          t('admin.slowProtection.calibrated')
        }}</label
      >
    </div>
  </section>
</template>
