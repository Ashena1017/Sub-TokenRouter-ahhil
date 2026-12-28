<template>
  <div class="card p-4" data-testid="performance-metrics-card">
    <div class="flex flex-col gap-2 lg:flex-row lg:items-center">
      <div class="shrink-0 self-start rounded-control bg-violet-100 p-2 dark:bg-violet-900/30">
        <Icon
          name="bolt"
          size="md"
          class="text-violet-600 dark:text-violet-400"
          :stroke-width="2"
        />
      </div>
      <div class="min-w-0 flex-1">
        <p
          class="text-xs font-medium text-gray-500 dark:text-gray-400"
          :title="
            t(
              filtered
                ? 'admin.dashboard.recentPerformanceHint'
                : 'admin.dashboard.performanceHint',
            )
          "
        >
          {{ t('admin.dashboard.performance') }}
        </p>
        <div class="mt-0.5 flex items-baseline gap-2">
          <p
            class="whitespace-nowrap text-lg font-bold tabular-nums text-gray-900 dark:text-white lg:text-xl"
            data-testid="performance-rpm"
          >
            {{ metrics ? formatRate(metrics.rpm) : '—' }}
          </p>
          <span class="text-xs text-gray-500 dark:text-gray-400">RPM</span>
        </div>
        <div class="mt-0.5 flex items-baseline gap-2">
          <p
            class="whitespace-nowrap text-sm font-semibold tabular-nums text-violet-600 dark:text-violet-400"
            data-testid="performance-tpm"
          >
            {{ metrics ? formatRate(metrics.tpm) : '—' }}
          </p>
          <span class="text-xs text-gray-500 dark:text-gray-400">TPM</span>
        </div>
        <div
          class="mt-0.5 flex flex-wrap items-baseline gap-x-2"
          :title="t('admin.dashboard.totalConcurrencyHint')"
        >
          <p
            class="whitespace-nowrap text-sm font-semibold tabular-nums text-violet-600 dark:text-violet-400"
            data-testid="performance-concurrency"
          >
            {{ totalConcurrency?.toLocaleString(getLocale()) ?? '—' }}
          </p>
          <span class="text-xs text-gray-500 dark:text-gray-400">
            {{ t('admin.dashboard.totalConcurrency') }}
          </span>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { useDocumentVisibility } from '@vueuse/core'
import { useI18n } from 'vue-i18n'
import { getLocale } from '@/i18n'
import { adminAPI } from '@/api/admin'
import type { DashboardStats } from '@/api/admin/dashboard.types'
import Icon from '@/components/icons/Icon.vue'
import { formatTokens } from '@/utils/format'

// PerformanceMetricsCard.vue displays recent request and token rates alongside live
// gateway concurrency. The parent supplies rates for the preceding minute, applying
// non-date filters on the usage page. Concurrency covers the entire instance even
// when the selected usage records belong to one user or a historical date range.
//
// Each visible session owns one request at a time. A hidden tab drops its sample
// and cancels polling. Returning to the page starts a fresh session, so a delayed
// response from the previous session cannot replace the new count or restart its timer.

// props pairs the displayed values with their measurement mode and explanatory labels.
const props = defineProps<{
  // metrics contains the latest successful rates; null displays a dash until
  // a response provides measurements over a defined time interval.
  metrics: Pick<DashboardStats, 'rpm' | 'tpm'> | null
  // filtered selects the hint explaining the usage filters and recent-minute window.
  // Omission displays the dashboard's whole-site rates for the preceding minute.
  filtered?: boolean
}>()

// Shared dashboard translations label the rates and explain their measurement
// window consistently wherever this administrator summary card is mounted.
const { t } = useI18n()

// A missing sample displays a dash, keeping failures distinct from an idle gateway.
const totalConcurrency = ref<number | null>(null)
const pollIntervalMs = 5_000

// Vue runs the cleanup on visibility changes and unmount. Aborting the session also
// invalidates late results from transports that have already completed their requests.
watch(
  useDocumentVisibility(),
  (visibility, _previous, onCleanup) => {
    if (visibility !== 'visible') return
    const controller = new AbortController()
    let timer: ReturnType<typeof setTimeout> | undefined

    // refreshConcurrency clears stale counts on failure and schedules the next poll
    // after this one settles. The parent can refresh rates independently while a
    // gateway sample is pending.
    const refreshConcurrency = async () => {
      const count = await adminAPI.dashboard.getActiveRequests(controller.signal).catch(() => null)
      if (controller.signal.aborted) return
      totalConcurrency.value = count
      timer = setTimeout(refreshConcurrency, pollIntervalMs)
    }

    onCleanup(() => {
      controller.abort()
      clearTimeout(timer)
      totalConcurrency.value = null
    })
    void refreshConcurrency()
  },
  { immediate: true },
)

// formatRate renders large measurements with compact suffixes and keeps three
// significant digits for positive compatible rates below one. Dashboard counts
// retain their ordinary locale formatting, while zero remains visibly distinct.
const formatRate = (value: number) =>
  props.filtered && value > 0 && value < 1
    ? value.toLocaleString(getLocale(), { maximumSignificantDigits: 3 })
    : formatTokens(value)
</script>
