<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { getSlowProtection } from '@/api/admin/slowProtection'
import type { SlowSnapshot } from '@/api/admin/slowProtection'
import { isAbortError } from '@/utils/abortError'

// OpsUpstreamHealthPanel.vue displays bounded upstream health and protection events.
// Only the provider-list editor can change policy. Polling belongs to this mounted
// panel, and unmount aborts the active request before removing its refresh timer.

// The panel retains one response and one in-flight read without overlapping polls.
const { t } = useI18n()
const snapshot = ref<SlowSnapshot | null>(null)
const error = ref(false)
let controller: AbortController | undefined
let timer: ReturnType<typeof setInterval> | undefined
let disposed = false

/** refresh replaces the snapshot only while the panel remains mounted and current. */
async function refresh() {
  if (controller) return
  controller = new AbortController()
  try {
    const data = await getSlowProtection(true, controller.signal)
    if (!disposed) {
      snapshot.value = data
      error.value = false
    }
  } catch (cause) {
    if (!disposed && !isAbortError(cause)) error.value = true
  } finally {
    controller = undefined
  }
}

// Dispose both the refresh timer and active reader when another Ops tab opens.
onMounted(() => {
  void refresh()
  timer = setInterval(refresh, 10000)
})
onBeforeUnmount(() => {
  disposed = true
  if (timer) clearInterval(timer)
  controller?.abort()
})
</script>

<template>
  <section class="space-y-4">
    <div class="card flex flex-wrap items-center gap-3 p-4">
      <h2 class="font-semibold text-heading">{{ t('admin.slowProtection.health') }}</h2>
      <span v-if="snapshot" class="text-sm"
        >{{ t('admin.slowProtection.mode') }}:
        {{ t(`admin.slowProtection.${snapshot.config.mode}`) }}</span
      >
      <RouterLink to="/admin/providers" class="btn btn-secondary">{{
        t('admin.slowProtection.manage')
      }}</RouterLink>
    </div>
    <p v-if="error" role="alert" class="text-sm text-red-600">{{
      t('admin.slowProtection.loadError')
    }}</p>
    <p class="text-xs text-muted">{{ t('admin.slowProtection.healthHint') }}</p>
    <div class="card overflow-x-auto p-4">
      <table class="w-full text-left text-sm">
        <thead
          ><tr
            ><th>{{ t('admin.slowProtection.cohort') }}</th
            ><th>P95 (ms)</th><th>{{ t('admin.slowProtection.waiting') }}</th
            ><th>{{ t('admin.slowProtection.errors') }}</th
            ><th>{{ t('admin.slowProtection.weight') }}</th
            ><th>{{ t('admin.slowProtection.reason') }}</th></tr
          ></thead
        >
        <tbody>
          <tr
            v-for="row in snapshot?.health ?? []"
            :key="JSON.stringify(row.cohort)"
            class="border-t border-default"
          >
            <td class="py-3"
              >#{{ row.cohort.provider_id }} · {{ row.cohort.model }} ·
              {{ row.cohort.reasoning || '—' }} ·
              {{ ['<1 MiB', '1–5 MiB', '5–10 MiB', '10–20 MiB', '≥20 MiB'][row.cohort.size_band]
              }}<br /><span class="text-xs text-muted"
                >{{ row.supplier }} · n={{ row.samples }}</span
              ></td
            >
            <td>{{ row.p95_ms?.toFixed(0) ?? '—' }}</td>
            <td
              >{{ row.waiting }} / {{ row.generating }}<br /><span class="text-xs text-muted"
                >{{ t('admin.slowProtection.overdue') }} {{ row.overdue }} ·
                {{ row.max_wait_ms }} ms</span
              ></td
            >
            <td
              >{{ (row.error_ratio * 100).toFixed(1) }}%<br /><span class="text-xs text-muted"
                >{{ t('admin.slowProtection.timeouts') }}
                {{ (row.timeout_ratio * 100).toFixed(1) }}%</span
              ></td
            >
            <td
              >{{ row.original_weight }} →
              {{ snapshot?.config.mode === 'automatic' ? row.factor : 1 }}<br /><span
                v-if="snapshot?.config.mode === 'observe'"
                class="text-xs text-muted"
                >{{ t('admin.slowProtection.suggested') }} {{ row.factor }}</span
              ></td
            >
            <td
              >{{ row.reason ? t(`admin.slowProtection.reasons.${row.reason}`) : '—' }}<br /><span
                class="text-xs text-muted"
                >{{ t('admin.slowProtection.gap') }} {{ row.max_content_gap_ms }} ms<br />{{
                  t('admin.slowProtection.networkIdle')
                }}
                {{ row.max_network_idle_ms }} ms<br />{{
                  t('admin.slowProtection.downstreamWrite')
                }}
                {{ row.max_downstream_write_ms }} ms</span
              ></td
            >
          </tr>
        </tbody>
      </table>
      <p v-if="!snapshot?.health.length" class="p-4 text-sm text-muted">{{
        t('admin.slowProtection.empty')
      }}</p>
    </div>
    <div class="card p-4">
      <h3 class="mb-2 font-semibold">{{ t('admin.slowProtection.events') }}</h3>
      <ul class="space-y-2 text-sm"
        ><li v-for="(event, index) in [...(snapshot?.events ?? [])].reverse()" :key="index"
          >{{ new Date(event.at).toLocaleString() }} ·
          {{ t(`admin.slowProtection.${event.mode}`) }} · #{{ event.cohort.provider_id }} ·
          {{ t(`admin.slowProtection.actions.${event.action}`) }} · {{ event.factor }}</li
        ></ul
      >
    </div>
  </section>
</template>
