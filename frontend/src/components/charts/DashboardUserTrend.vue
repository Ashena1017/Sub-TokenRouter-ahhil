<template>
  <div class="card p-4">
    <h3 class="mb-4 text-sm font-semibold text-gray-900 dark:text-white">
      {{ t('admin.dashboard.recentUsage') }} (Top 12)
    </h3>
    <div class="h-64">
      <ChartSkeleton v-if="userTrendLoading" height="100%" />
      <Line v-else-if="userTrendChartData" :data="userTrendChartData" :options="lineOptions" />
      <div
        v-else
        class="flex h-full flex-col items-center justify-center gap-2 text-sm text-gray-500 dark:text-dark-400"
      >
        <Icon name="chart" size="lg" class="text-gray-300 dark:text-dark-600" />
        <span>{{ t('admin.dashboard.noDataAvailable') }}</span>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount } from 'vue'
import { useI18n } from 'vue-i18n'
import type { UserUsageTrendPoint } from '@/api/admin/dashboard.types'
import ChartSkeleton from '@/components/common/ChartSkeleton.vue'
import Icon from '@/components/icons/Icon.vue'
import { formatTokens } from '@/utils/format'
import { externalTooltipHandler, hideExternalTooltip } from '@/utils/chartExternalTooltip'

import {
  Chart as ChartJS,
  CategoryScale,
  LinearScale,
  PointElement,
  LineElement,
  Tooltip,
  Legend,
  Filler,
} from 'chart.js'
import { Line } from 'vue-chartjs'
import {
  useChartTheme,
  CHART_PALETTE,
  CHART_TICK_FONT_SIZE,
  CHART_LEGEND_FONT_SIZE,
} from '@/composables/useChartTheme'

// DashboardUserTrend.vue groups top payers by user identifier before aligning
// token counts to shared date labels. The dashboard loads this chart as its
// section approaches the viewport and supplies the current range's results.

const { t } = useI18n()
const props = defineProps<{ trend: UserUsageTrendPoint[]; userTrendLoading: boolean }>()

// Register the scales, elements, tooltip, and legend needed by the line chart before
// any child chart instance is mounted.
ChartJS.register(CategoryScale, LinearScale, PointElement, LineElement, Tooltip, Legend, Filler)

// The external tooltip lives outside the chart tree; hide it before teardown so its
// floating DOM content cannot remain visible.
onBeforeUnmount(hideExternalTooltip)

// Theme state feeds computed chart colors so changing the application theme updates
// tick and grid colors reactively.
const { isDark } = useChartTheme()
// chartColors supplies the dashboard palette used by chart legends, axis ticks, and
// grid lines in either theme.
const chartColors = computed(() => ({
  text: isDark.value ? '#D4D4D8' : '#2D4F68',
  grid: isDark.value ? '#27272A' : '#DDF4FC',
}))

// User-trend chart options use the external tooltip renderer and sort tooltip items by
// descending token values.
const lineOptions = computed(() => ({
  responsive: true,
  maintainAspectRatio: false,
  interaction: {
    intersect: false,
    mode: 'index' as const,
  },
  plugins: {
    legend: {
      position: 'top' as const,
      labels: {
        color: chartColors.value.text,
        usePointStyle: true,
        pointStyle: 'circle',
        padding: 15,
        font: {
          size: CHART_LEGEND_FONT_SIZE,
        },
      },
    },
    tooltip: {
      enabled: false,
      external: externalTooltipHandler,
      itemSort: (a: any, b: any) => {
        const aValue = typeof a?.raw === 'number' ? a.raw : Number(a?.parsed?.y ?? 0)
        const bValue = typeof b?.raw === 'number' ? b.raw : Number(b?.parsed?.y ?? 0)
        return bValue - aValue
      },
      callbacks: {
        label: (context: any) => {
          return `${context.dataset.label}: ${formatTokens(context.raw)}`
        },
      },
    },
  },
  scales: {
    x: {
      grid: {
        color: chartColors.value.grid,
      },
      ticks: {
        color: chartColors.value.text,
        font: {
          size: CHART_TICK_FONT_SIZE,
        },
      },
    },
    y: {
      grid: {
        color: chartColors.value.grid,
      },
      ticks: {
        color: chartColors.value.text,
        font: {
          size: CHART_TICK_FONT_SIZE,
        },
        callback: (value: string | number) => formatTokens(Number(value)),
      },
    },
  },
}))

// userTrendChartData groups token observations by user identifier and aligns every
// dataset to the same sorted date labels. Accounts with duplicate names remain
// separate because labels do not identify groups. Every dataset receives one value
// per shared date, with zero for missing observations, so dates cannot shift between
// users. An empty series produces null for the template to select its empty state.
const userTrendChartData = computed(() => {
  if (!props.trend?.length) return null

  // getDisplayName selects a trimmed username, then email, then translated user
  // identifier. The label is for display; chart grouping continues to use user_id so
  // duplicate names remain separate datasets.
  const getDisplayName = (point: UserUsageTrendPoint): string => {
    const username = point.username?.trim()
    if (username) {
      return username
    }

    const email = point.email?.trim()
    if (email) {
      return email
    }

    return t('admin.redeem.userPrefix', { id: point.user_id })
  }

  // Group by stable user identifiers so accounts sharing a display name cannot merge
  // their observations into one chart dataset.
  const userGroups = new Map<
    number,
    {
      name: string // displayed name text
      data: Map<string, number> // date-indexed token observations
    }
  >()
  const allDates = new Set<string>()

  props.trend.forEach((point) => {
    allDates.add(point.date)
    const key = point.user_id
    if (!userGroups.has(key)) {
      userGroups.set(key, { name: getDisplayName(point), data: new Map() })
    }
    userGroups.get(key)!.data.set(point.date, point.tokens)
  })

  const sortedDates = Array.from(allDates).sort()
  const colors = CHART_PALETTE

  const datasets = Array.from(userGroups.values()).map((group, idx) => ({
    label: group.name,
    // Fill missing observations against the common date axis so each dataset keeps
    // its values aligned with the displayed date labels.
    data: sortedDates.map((date) => group.data.get(date) || 0),
    borderColor: colors[idx % colors.length],
    backgroundColor: `${colors[idx % colors.length]}20`,
    fill: false,
    tension: 0.3,
  }))

  return {
    labels: sortedDates,
    datasets,
  }
})
</script>
