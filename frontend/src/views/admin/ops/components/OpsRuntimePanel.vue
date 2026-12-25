<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  Chart as ChartJS,
  CategoryScale,
  LinearScale,
  PointElement,
  LineElement,
  Legend,
  Tooltip,
} from 'chart.js'
import type { ChartOptions } from 'chart.js'
import { Line } from 'vue-chartjs'
import Select from '@/components/common/Select.vue'
import { getRuntimePerformance } from '@/api/admin/opsRuntime'
import type { RuntimePoint } from '@/api/admin/opsRuntime'
import { CHART_PALETTE, useChartTheme } from '@/composables/useChartTheme'
import { isAbortError } from '@/utils/abortError'

// OpsRuntimePanel.vue displays process CPU, GC, memory and allocation trends.
// A mounted panel owns separate live and history polls. Range changes cancel
// previous reads and advance the response generation before requesting data,
// so an older range cannot overwrite the active chart or its error state.
//
// Unmounting cancels both readers and their timers. Gaps remain null in each
// dataset; the graph does not interpolate unavailable samples. Process metrics
// have no model or provider dimension, and pause details identify maxima when
// the backend combines several minute percentiles into a larger bucket.

ChartJS.register(CategoryScale, LinearScale, PointElement, LineElement, Legend, Tooltip)

/** RuntimeChart specifies one pair of labeled metric axes for the panel. */
interface RuntimeChart {
  title: string // localized chart title key
  indices: number[] // displayed metric array positions
  right: number[] // metrics using the right axis
  leftUnit: string // primary axis measurement unit
  rightUnit?: string // optional secondary axis unit
}

// The panel owns all request generations, timers and displayed samples.
const { t } = useI18n()
const { colors } = useChartTheme()
const range = ref('6h')
const current = ref<RuntimePoint | null>(null)
const points = ref<RuntimePoint[]>([])
const bucketSeconds = ref(60)
const liveError = ref(false)
const historyError = ref(false)
const error = computed(() => liveError.value || historyError.value)
let generation = 0
let disposed = false
let liveController: AbortController | undefined
let historyController: AbortController | undefined
let liveTimer: ReturnType<typeof setInterval> | undefined
let historyTimer: ReturnType<typeof setInterval> | undefined

// The numeric metric order matches the nullable array stored by Ops.
const names = [
  'cores',
  'gc',
  'assist',
  'managed',
  'heap',
  'live',
  'limit',
  'allocation',
  'cycles',
  'pause95',
  'pause99',
  'cpus',
  'host',
  'container',
  'process',
] as const
const charts: RuntimeChart[] = [
  { title: 'cpuChart', indices: [12, 14, 0], right: [0], leftUnit: '%', rightUnit: 'cores' },
  { title: 'gcChart', indices: [1, 2], right: [], leftUnit: '%' },
  { title: 'memoryChart', indices: [13, 3, 4, 5, 6], right: [], leftUnit: 'MiB' },
  { title: 'allocationChart', indices: [7, 8], right: [8], leftUnit: 'MiB/s', rightUnit: 'GC/s' },
]
const rangeOptions = computed(() =>
  ['1h', '6h', '24h', '7d', '30d'].map((value) => ({
    value,
    label: t(`admin.ops.runtimePerformance.ranges.${value}`),
  })),
)

/** measurement reads a stored scalar or derives process share from logical cores.
 * Missing denominators remain unavailable instead of producing a zero CPU value. */
function measurement(point: RuntimePoint | null, index: number): number | null {
  if (!point) return null
  if (index === 14) {
    const cores = point.values[0]
    const cpus = point.values[11]
    return cores != null && cpus != null && cpus > 0 ? (cores / cpus) * 100 : null
  }
  return point.values[index] ?? null
}

/** display formats current observations while retaining the missing-sample placeholder. */
function display(index: number): string {
  const value = measurement(current.value, index)
  return value == null ? '—' : value.toLocaleString(undefined, { maximumFractionDigits: 2 })
}

/** chartData preserves absent measurements as visible gaps in each series. */
function chartData(chart: RuntimeChart) {
  return {
    labels: points.value.map((point) => new Date(point.at).toLocaleString()),
    datasets: chart.indices.map((index, color) => ({
      label: t(`admin.ops.runtimePerformance.${names[index]}`),
      data: points.value.map((point) => measurement(point, index)),
      borderColor: CHART_PALETTE[color % CHART_PALETTE.length],
      backgroundColor: CHART_PALETTE[color % CHART_PALETTE.length],
      pointRadius: 0,
      borderWidth: 2,
      spanGaps: false,
      yAxisID: chart.right.includes(index) ? 'right' : 'left',
    })),
  }
}

/** chartOptions applies theme colors and separates quantities with different units. */
function chartOptions(chart: RuntimeChart): ChartOptions<'line'> {
  return {
    responsive: true,
    maintainAspectRatio: false,
    animation: false,
    plugins: { legend: { labels: { color: colors.value.text } } },
    scales: {
      x: { ticks: { color: colors.value.muted, maxTicksLimit: 6 }, grid: { display: false } },
      left: {
        beginAtZero: true,
        title: { display: true, text: chart.leftUnit, color: colors.value.text },
        ticks: { color: colors.value.muted },
        grid: { color: colors.value.grid },
      },
      right: {
        display: chart.right.length > 0,
        position: 'right',
        beginAtZero: true,
        title: { display: true, text: chart.rightUnit, color: colors.value.text },
        ticks: { color: colors.value.muted },
        grid: { drawOnChartArea: false },
      },
    },
  }
}

/** refresh owns one request per data kind and rejects replies from older ranges.
 * History errors preserve chart data but are visible; live errors remove stale
 * cards. Unmounting cancels readers before any subsequent state publication. */
async function refresh(history: boolean) {
  const expected = generation
  if (history ? historyController : liveController) return
  const controller = new AbortController()
  if (history) historyController = controller
  else liveController = controller
  try {
    const data = await getRuntimePerformance(range.value, history, controller.signal)
    if (disposed || expected !== generation) return
    if (
      (!data.current && !history) ||
      (data.current && (!current.value || new Date(data.current.at) >= new Date(current.value.at)))
    )
      current.value = data.current
    if (history) {
      points.value = data.points ?? []
      bucketSeconds.value = data.bucket_seconds
    }
    if (history) historyError.value = false
    else liveError.value = false
  } catch (cause) {
    if (!disposed && expected === generation && !isAbortError(cause)) {
      if (history) historyError.value = true
      else liveError.value = true
      if (!history) current.value = null
    }
  } finally {
    if (history && historyController === controller) historyController = undefined
    if (!history && liveController === controller) liveController = undefined
  }
}

// Advance the generation before cancellation so late replies cannot publish into
// the new range, even when the underlying request ignores its abort signal.
watch(range, () => {
  generation++
  historyController?.abort()
  liveController?.abort()
  historyController = undefined
  liveController = undefined
  points.value = []
  void refresh(true)
})

onMounted(() => {
  void refresh(true)
  liveTimer = setInterval(() => {
    void refresh(false)
  }, 10_000)
  historyTimer = setInterval(() => {
    void refresh(true)
  }, 60_000)
})

// Dispose timers and both reader generations together; pending replies must not
// publish state after this tab's component has left the dashboard.
onBeforeUnmount(() => {
  disposed = true
  generation++
  clearInterval(liveTimer)
  clearInterval(historyTimer)
  liveController?.abort()
  historyController?.abort()
})
</script>

<template>
  <section class="space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h2 class="text-lg font-semibold text-heading">{{
          t('admin.ops.runtimePerformance.title')
        }}</h2>
        <p class="text-sm text-muted">{{ t('admin.ops.runtimePerformance.description') }}</p>
      </div>
      <div class="w-40"
        ><Select
          v-model="range"
          :options="rangeOptions"
          :aria-label="t('admin.ops.runtimePerformance.range')"
      /></div>
    </div>
    <p v-if="error" role="alert" class="text-sm text-red-600">{{
      t('admin.ops.runtimePerformance.error')
    }}</p>
    <p class="text-xs text-muted"
      >{{ t('admin.ops.collectedAt') }}
      {{ current ? new Date(current.at).toLocaleString() : '—' }}</p
    >
    <div class="grid grid-cols-2 gap-4 lg:grid-cols-6">
      <div v-for="index in [12, 0, 1, 5, 7, 8]" :key="index" class="card p-4">
        <p class="text-xs text-muted">{{ t(`admin.ops.runtimePerformance.${names[index]}`) }}</p>
        <p class="text-lg font-semibold text-heading">{{ display(index) }}</p>
      </div>
    </div>
    <div class="grid grid-cols-1 gap-4 lg:grid-cols-2">
      <div v-for="chart in charts" :key="chart.title" class="card p-4">
        <h3 class="mb-4 text-sm font-medium text-heading">{{
          t(`admin.ops.runtimePerformance.${chart.title}`)
        }}</h3>
        <div class="h-64"><Line :data="chartData(chart)" :options="chartOptions(chart)" /></div>
      </div>
    </div>
    <p class="text-xs text-muted">{{ t('admin.ops.runtimePerformance.denominator') }}</p>
    <details class="card p-4 text-sm text-muted">
      <summary>{{ t('admin.ops.runtimePerformance.pauseDetails') }}</summary>
      <p>P95: {{ display(9) }} ms · P99: {{ display(10) }} ms</p>
      <p
        >{{ t('admin.ops.runtimePerformance.gcPerMinute') }}:
        {{ current?.values[8] == null ? '—' : (current.values[8] * 60).toFixed(2) }}</p
      >
      <p>{{
        bucketSeconds > 60
          ? t('admin.ops.runtimePerformance.maxPercentiles')
          : t('admin.ops.runtimePerformance.minutePercentiles')
      }}</p>
    </details>
  </section>
</template>
