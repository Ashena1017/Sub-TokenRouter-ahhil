<template>
  <AppLayout>
    <div class="space-y-4">
      <UsageStatsCards :stats="usageStats" :loading="inboundEndpointLoading">
        <template #performance>
          <PerformanceMetricsCard :metrics="performanceStats" :filters="concurrencyFilters" />
        </template>
      </UsageStatsCards>
      <!-- Charts Section -->
      <div class="space-y-4">
        <div class="card p-4">
          <div class="time-controls flex flex-wrap items-center justify-between gap-2">
            <div class="flex min-w-0 flex-wrap items-center gap-2">
              <span class="time-control-label text-sm font-medium text-gray-700 dark:text-gray-300"
                >{{ t('admin.dashboard.timeRange') }}:</span
              >
              <DateRangePicker
                v-model:start-date="startDate"
                v-model:end-date="endDate"
                enable-time
                :quick-presets="['today', 'yesterday', 'last24Hours']"
                @change="onDateRangeChange"
              />
            </div>
            <div class="flex shrink-0 items-center gap-2">
              <span class="time-control-label text-sm font-medium text-gray-700 dark:text-gray-300"
                >{{ t('admin.dashboard.granularity') }}:</span
              >
              <div class="w-28">
                <Select
                  v-model="granularity"
                  :options="granularityOptions"
                  @change="loadChartData()"
                />
              </div>
            </div>
          </div>
        </div>
        <!-- Request-ID mode shows summary cards and records while hiding trend and distribution charts. -->
        <div v-if="!filters.request_id" class="grid grid-cols-1 gap-4 lg:grid-cols-2">
          <ModelDistributionChart
            v-model:source="modelDistributionSource"
            v-model:metric="modelDistributionMetric"
            :model-stats="requestedModelStats"
            :upstream-model-stats="upstreamModelStats"
            :mapping-model-stats="mappingModelStats"
            :loading="modelStatsLoading"
            :show-source-toggle="true"
            :show-metric-toggle="true"
            :start-date="startDate"
            :end-date="endDate"
            :filters="breakdownFilters"
          />
          <GroupDistributionChart
            v-model:metric="groupDistributionMetric"
            :group-stats="groupStats"
            :loading="chartsLoading"
            :show-metric-toggle="true"
            :start-date="startDate"
            :end-date="endDate"
            :filters="breakdownFilters"
          />
        </div>
        <div v-if="!filters.request_id" class="grid grid-cols-1 gap-4 lg:grid-cols-2">
          <EndpointDistributionChart
            v-model:source="endpointDistributionSource"
            v-model:metric="endpointDistributionMetric"
            :endpoint-stats="inboundEndpointStats"
            :upstream-endpoint-stats="upstreamEndpointStats"
            :endpoint-path-stats="endpointPathStats"
            :loading="endpointStatsLoading"
            :show-source-toggle="true"
            :show-metric-toggle="true"
            :title="t('usage.endpointDistribution')"
            :start-date="startDate"
            :end-date="endDate"
            :filters="breakdownFilters"
          />
          <TokenUsageTrend
            compact-header
            :trend-data="trendData"
            :loading="chartsLoading"
            :granularity="granularity"
          />
        </div>
        <UsagePerformanceCharts
          v-if="!filters.request_id"
          :points="performancePoints"
          :loading="performanceLoading"
          :failed="performanceFailed"
          :start-date="startDate"
          :end-date="endDate"
          :granularity="granularity"
        />
      </div>
      <!-- Tabs and filters share one card; each data section uses its own surface below. -->
      <div class="card" data-testid="admin-usage-filters-card">
        <UsageDetailTabs :tabs="detailTabs" :active="activeTab" @select="switchTab" />

        <UsageFilters
          v-model="filters"
          ref="usageFiltersRef"
          flat
          :mode="activeTab"
          :start-date="startDate"
          :end-date="endDate"
          :active-export-count="activeExportCount"
          :model-options="modelNameOptions"
          @change="applyFilters"
          @refresh="refreshData"
          @reset="resetFilters"
          @cleanup="openCleanupDialog"
          @export="openExportDialog"
          :exporting="exporting"
          @export-excel="exportToExcel"
        >
          <template #after-reset>
            <IpGeoBatchToolbar
              v-if="activeTab === 'usage'"
              :ips="usageLogs.map((row) => row.ip_address)"
              inline
              @failed="handleIpGeoBatchFailed"
            />
            <div v-if="activeTab !== 'ranking'" class="relative" ref="columnDropdownRef">
              <button
                type="button"
                :aria-expanded="showColumnDropdown"
                @click="showColumnDropdown = !showColumnDropdown"
                class="btn btn-secondary shrink-0 btn-icon"
                :aria-label="t('admin.users.columnSettings')"
                :title="t('admin.users.columnSettings')"
              >
                <Icon name="grid" size="sm" />
                <span class="hidden">{{ t('admin.users.columnSettings') }}</span>
              </button>
              <MotionTransition name="dropdown-fade">
                <div
                  v-if="showColumnDropdown"
                  :inert="!showColumnDropdown || undefined"
                  class="dropdown top-full z-50 mt-1 max-h-80 overflow-y-auto"
                  :style="columnPanelStyle"
                >
                  <button
                    v-for="col in currentToggleableColumns"
                    :key="col.key"
                    @click="toggleCurrentColumn(col.key)"
                    class="dropdown-item justify-between"
                  >
                    <span>{{ col.label }}</span>
                    <Icon
                      v-if="isCurrentColumnVisible(col.key)"
                      name="check"
                      size="sm"
                      class="text-primary-700 dark:text-primary-500"
                      :stroke-width="2"
                      :animate-on-hover="false"
                    />
                  </button>
                </div>
              </MotionTransition>
            </div>
          </template>
        </UsageFilters>
      </div>

      <!-- The shared card owns table and pagination borders and corner clipping. -->
      <div
        v-show="activeTab === 'usage'"
        v-content-reveal="activeTab === 'usage'"
        class="card overflow-hidden"
        data-testid="admin-usage-table-section"
      >
        <UsageTable
          flat
          column-order-storage-key="admin-usage-column-order"
          :data="usageLogs"
          :loading="loading"
          :columns="visibleColumns"
          compact-user-column
          show-hidden-rates
          :show-ip-geo-toolbar="false"
          :show-protocol-conversion="true"
          :server-side-sort="true"
          :default-sort-key="'created_at'"
          :default-sort-order="'desc'"
          @sort="handleSort"
          @userClick="handleUserClick"
        />
        <Pagination
          v-if="pagination.total > 0"
          show-jump
          :page="pagination.page"
          :total="pagination.total"
          :page-size="pagination.page_size"
          @update:page="handlePageChange"
          @update:pageSize="handlePageSizeChange"
        />
      </div>

      <div
        v-show="activeTab === 'errors'"
        v-content-reveal="activeTab === 'errors'"
        data-testid="admin-usage-errors-section"
      >
        <OpsErrorLogTable
          :rows="errRows"
          :total="errTotal"
          :loading="errLoading"
          :page="errPage"
          :page-size="errPageSize"
          :visible-column-keys="errVisibleColumnKeys"
          user-clickable
          @userClick="handleUserClick"
          @openErrorDetail="openError"
          @sort="onErrSort"
          @update:page="onErrPage"
          @update:pageSize="onErrPageSize"
          @ipGeoBatchFailed="handleIpGeoBatchFailed"
        />
      </div>

      <!-- Ranking mounts on its first tab visit, then remains mounted so shared filter changes continue to refresh it. -->
      <div
        v-if="rankingMounted"
        v-show="activeTab === 'ranking'"
        class="card overflow-hidden"
        data-testid="admin-usage-ranking-section"
      >
        <UserTokenRanking
          ref="rankingRef"
          :start-date="startDate"
          :end-date="endDate"
          :filters="breakdownFilters"
          :model="filters.model"
          @select-user="handleRankingSelectUser"
        />
      </div>
      <OpsErrorDetailModal
        v-model:show="showErrorModal"
        :error-id="selectedErrorId"
        :error-type="'request'"
      />
    </div>
  </AppLayout>
  <UsageExportProgress
    :show="exportProgress.show"
    :progress="exportProgress.progress"
    :current="exportProgress.current"
    :total="exportProgress.total"
    :estimated-time="exportProgress.estimatedTime"
    @cancel="cancelExport"
  />
  <UsageExportDialog
    :show="showExportDialog"
    mode="admin"
    :start-date="startDate"
    :end-date="endDate"
    :filters="filters"
    :filter-labels="exportFilterLabels"
    @close="showExportDialog = false"
    @tasks-changed="handleDialogTasksChanged"
    @active-ids-changed="handleDialogActiveIdsChanged"
  />
  <UsageCleanupDialog
    :show="cleanupDialogVisible"
    :filters="filters"
    :start-date="startDate"
    :end-date="endDate"
    :filter-labels="cleanupFilterLabels"
    :model-options="modelNameOptions"
    @close="cleanupDialogVisible = false"
  />
  <!-- Balance history modal triggered from usage table user click -->
  <UserBalanceHistoryModal
    :show="showBalanceHistoryModal"
    :user="balanceHistoryUser"
    :hide-actions="true"
    @close="
      showBalanceHistoryModal = false;
      balanceHistoryUser = null;
    "
  />
</template>

<script setup lang="ts">
import { isAbortError } from '@/utils/abortError'
import { formatRequestTimingForExport } from '@/utils/requestTiming'
import { adminUsageAPI } from '@/api/admin/usage'
import { useBalanceDisplay } from '@/composables/useBalanceDisplay'
import UsageExportProgress from '@/components/admin/usage/UsageExportProgress.vue'

import MotionTransition from '@/components/common/MotionTransition.vue'
import { vContentReveal } from '@/directives/contentReveal'

import { ref, reactive, computed, onMounted, onUnmounted, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute } from 'vue-router'
import { useAppStore } from '@/stores/app'
import { adminAPI } from '@/api/admin'
import { useAnchoredPanel } from '@/composables/useAnchoredPanel'
import { getPersistedPageSize } from '@/composables/usePersistedPageSize'
import { getConfiguredTablePageSizeOptions } from '@/utils/tablePreferences'
import { formatReasoningEffort } from '@/utils/format'
import { resolveUsageRequestType, requestTypeToLegacyStream } from '@/utils/usageRequestType'
import { calculateUsageTps } from '@/utils/usageTps'
import { createUsagePageCursor, usagePageCursor } from '@/utils/usagePageCursor'
import { useUsageExportIndicator } from '@/composables/useUsageExportIndicator'
import AppLayout from '@/components/layout/AppLayout.vue'
import Pagination from '@/components/common/Pagination.vue'
import Select from '@/components/common/Select.vue'
import DateRangePicker from '@/components/common/DateRangePicker.vue'
import UsagePerformanceCharts from '@/components/admin/usage/UsagePerformanceCharts.vue'
import UsageStatsCards from '@/components/admin/usage/UsageStatsCards.vue'
import PerformanceMetricsCard from '@/components/admin/usage/PerformanceMetricsCard.vue'
import UsageFilters from '@/components/admin/usage/UsageFilters.vue'
import UsageTable from '@/components/admin/usage/UsageTable.vue'
import UsageExportDialog from '@/components/usage/UsageExportDialog.vue'
import UsageDetailTabs from '@/components/usage/UsageDetailTabs.vue'
import IpGeoBatchToolbar from '@/components/common/IpGeoBatchToolbar.vue'
import UserTokenRanking from '@/components/admin/usage/UserTokenRanking.vue'
import UsageCleanupDialog from '@/components/admin/usage/UsageCleanupDialog.vue'
import UserBalanceHistoryModal from '@/components/admin/user/UserBalanceHistoryModal.vue'
import OpsErrorLogTable from '@/components/ops/OpsErrorLogTable.vue'
import OpsErrorDetailModal from '@/components/ops/OpsErrorDetailModal.vue'
import { listErrorLogs } from '@/api/admin/ops'
import type { OpsErrorLog } from '@/api/admin/ops.types'
import ModelDistributionChart from '@/components/charts/ModelDistributionChart.vue'
import GroupDistributionChart from '@/components/charts/GroupDistributionChart.vue'
import TokenUsageTrend from '@/components/charts/TokenUsageTrend.vue'
import EndpointDistributionChart from '@/components/charts/EndpointDistributionChart.vue'
import Icon from '@/components/icons/Icon.vue'
import type {
  AdminUsageLog,
  DistributionMetric,
  EndpointSource,
  ModelSource,
  TrendDataPoint,
  ModelStat,
  GroupStat,
  EndpointStat,
} from '@/api/usage.types'
import type { AdminUser } from '@/api/admin/users.types'
import type {
  AdminUsageStatsResponse,
  AdminUsageQueryParams,
  PerformanceTrendPoint,
} from '@/api/admin/usage'
import type { DashboardStats } from '@/api/admin/dashboard.types'
import { concurrencyFilterKeys, type ConcurrencyFilters } from '@/api/admin/dashboard'
import type { UsageExportFilterLabel } from '@/types/ui'
import {
  formatLocalDate,
  getGranularityForRange,
  isRollingRangePreset,
  rangeEndpointToRFC3339,
  resolveRollingRange,
  type RollingRangePreset,
} from '@/utils/dateRange'

// UsageView.vue loads administrator usage records, summaries, distributions, and error
// views under shared filters. Request-ID list and summary queries omit date predicates,
// while chart visibility follows that search mode. Exporting opens UsageExportDialog with
// inherited date bounds and filter chips to manage background CSV tasks.
//
// Lists use cancellation ownership; model, summary, chart, and raw endpoint loaders also
// use sequence checks where their responses can overlap. Raw endpoint caches and
// model-source caches have separate invalidation rules. Column preferences are stored
// independently for usage and errors, and hidden-column migration appends newly hidden
// defaults while retaining saved choices. Ranking mounts on first selection and continues
// following shared filters afterward. Performance rates arrive with the usage summary
// and average the same filtered records over the server's elapsed interval. Changing
// summary filters clears preceding rates and invalidates pending summaries before
// another response can publish. The live provider count uses the same request filters
// without taking dates, table pagination, or sorting from historical records.

// Translation and application notifications provide labels and request feedback for usage
// records, filters, and export actions.
const { t } = useI18n()
const activeRollingPreset = ref<RollingRangePreset | null>(null)
// Exported charges and standard costs use the site's configured display units.
const { balanceUnitName, usdUnitName } = useBalanceDisplay()
const appStore = useAppStore()
// route provides initial user and date filters before the first card renders.
const route = useRoute()
// Usage display state stores the current summary and page separately from trend and
// distribution responses used by charts.
const usageStats = ref<AdminUsageStatsResponse | null>(null)
// The summary scope identifies the filters that own the displayed numeric totals.
let usageStatsScope = ''
const usageLogs = ref<AdminUsageLog[]>([])
// performanceStats retains recent-minute rates across refreshes of identical filters.
// A changed selection clears these rates until its response returns. Selected dates
// control the totals, while these rates use the preceding sixty seconds.
const performanceStats = ref<Pick<DashboardStats, 'rpm' | 'tpm'> | null>(null)
// Loading flags distinguish the records table, chart requests, and export operation so each
// section can render its own progress.
const loading = ref(false)
// Workbook state belongs to this page and is canceled when the page leaves.
const exporting = ref(false)
let exportAbortController: AbortController | null = null
// cancelExport aborts the active workbook fetch and lets its finally block release progress.
const cancelExport = () => exportAbortController?.abort()
const showExportDialog = ref(false)
const exportFilterLabels = ref<UsageExportFilterLabel[]>([])
const cleanupFilterLabels = ref<UsageExportFilterLabel[]>([])
const { activeExportCount, handleDialogTasksChanged, handleDialogActiveIdsChanged } =
  useUsageExportIndicator('admin', showExportDialog)
const trendData = ref<TrendDataPoint[]>([])
// The two performance cards share one request independently of the dashboard snapshot.
const performancePoints = ref<PerformanceTrendPoint[]>([])
const performanceLoading = ref(true)
const performanceFailed = ref(false)
let performanceController: AbortController | undefined
const requestedModelStats = ref<ModelStat[]>([])
const upstreamModelStats = ref<ModelStat[]>([])
const mappingModelStats = ref<ModelStat[]>([])
const groupStats = ref<GroupStat[]>([])
const chartsLoading = ref(false)
const modelStatsLoading = ref(false)
// granularity selects hourly or daily trend buckets, while distribution selectors choose
// the displayed metric and endpoint source.
const granularity = ref<'day' | 'hour'>('hour')
const modelDistributionMetric = ref<DistributionMetric>('tokens')
const modelDistributionSource = ref<ModelSource>('requested')
// loadedModelSources records which model-source results remain reusable until filters
// invalidate their individual cache flags.
const loadedModelSources = reactive<Record<ModelSource, boolean>>({
  requested: false,
  upstream: false,
  mapping: false,
})
// Group and endpoint selectors change the visible metric independently of the model chart's
// selected metric.
const groupDistributionMetric = ref<DistributionMetric>('tokens')
const endpointDistributionMetric = ref<DistributionMetric>('tokens')
const endpointDistributionSource = ref<EndpointSource>('inbound')
// Endpoint arrays hold normalized inbound counts separately from lazily fetched upstream
// and raw-path statistics for this selection.
const inboundEndpointStats = ref<EndpointStat[]>([])
const upstreamEndpointStats = ref<EndpointStat[]>([])
const endpointPathStats = ref<EndpointStat[]>([])
// Endpoint loading state separates the summary's inbound request from raw-source requests
// so changing source selects the correct indicator.
const inboundEndpointLoading = ref(true)
const rawEndpointLoading = ref(false)
const endpointStatsLoading = computed(() =>
  endpointDistributionSource.value === 'inbound'
    ? inboundEndpointLoading.value
    : rawEndpointLoading.value,
)
// loadedRawEndpoints marks reusable upstream and path results; summary reloads clear both
// flags before fetching the active raw source.
const loadedRawEndpoints = reactive({ upstream: false, path: false })
// Endpoint request ownership combines a sequence with a controller, while list and summary
// controllers own their separate requests.
let endpointReqSeq = 0
let endpointAbortController: AbortController | null = null
// abortController owns the latest usage-list request; sequence counters independently
// identify current statistics and chart requests.
let abortController: AbortController | null = null
// Chart and summary sequences reject superseded responses independently; modelStatsReqSeq
// governs the selected model-source request.
let chartReqSeq = 0
let statsReqSeq = 0
let statsAbortController: AbortController | null = null
let modelStatsReqSeq = 0
// initialSnapshotTimer defers the first chart read until the
// table starts loading, and unmount cancels it before it can dispatch new work.
let initialSnapshotTimer: ReturnType<typeof setTimeout> | undefined
// Export progress holds dialog visibility, percentage, processed rows, expected total, and
// an optional formatted remaining-time estimate.
const exportProgress = reactive({
  show: false,
  progress: 0,
  current: 0,
  total: 0,
  estimatedTime: '',
})
// cleanupDialogVisible controls the separate cleanup dialog that copies the current
// selection when it opens.
const cleanupDialogVisible = ref(false)
// Balance inspection state pairs modal visibility with the fetched administrator user
// record selected from a usage row.
const showBalanceHistoryModal = ref(false)
const balanceHistoryUser = ref<AdminUser | null>(null)

// breakdownFilters selects ranking-supported identity and billing predicates. It keeps
// explicit false and zero for nullable options while dates and model are supplied
// separately to the ranking component.
const breakdownFilters = computed(() => {
  const f: Record<string, any> = {}
  f.request_source = filters.value.request_source || 'all'
  if (filters.value.user_id) f.user_id = filters.value.user_id
  if (filters.value.api_key_id) f.api_key_id = filters.value.api_key_id
  if (filters.value.provider_id) f.provider_id = filters.value.provider_id
  if (filters.value.group_id) f.group_id = filters.value.group_id
  if (filters.value.team_id) f.team_id = filters.value.team_id
  if (filters.value.request_type != null) f.request_type = filters.value.request_type
  if (filters.value.native_compaction_v2 != null)
    f.native_compaction_v2 = filters.value.native_compaction_v2
  if (filters.value.billing_type != null) f.billing_type = filters.value.billing_type
  return f
})

// modelNameOptions deduplicates nonempty requested model names and sorts them for the
// filter panel's model choices.
const modelNameOptions = computed(() =>
  Array.from(new Set(requestedModelStats.value.map((m) => m.model).filter(Boolean))).sort(),
)

// handleUserClick retrieves a user including soft-deleted records before opening balance
// history. Failures show a notification and leave the modal selection unchanged, keeping
// historical usage identities inspectable.
const handleUserClick = async (userId: number) => {
  try {
    const user = await adminAPI.users.getById(userId, true)
    balanceHistoryUser.value = user
    showBalanceHistoryModal.value = true
  } catch {
    // A failed user lookup leaves balance history unopened and reports the missing detail
    // while keeping the usage row available.
    appStore.showError(t('admin.usage.failedToLoadUser'))
  }
}

// handleRankingSelectUser applies a ranking identity to the page filter and user label.
// It switches back to usage records and applies the new selection across the page's
// dependent queries.
const handleRankingSelectUser = (userId: number, email: string) => {
  filters.value = { ...filters.value, user_id: userId }
  usageFiltersRef.value?.setUserLabel?.(email || '')
  activeTab.value = 'usage'
  applyFilters()
}

// granularityOptions supplies translated daily and hourly choices for the trend chart
// bucket-size selector in this page.
const granularityOptions = computed(() => [
  { value: 'day', label: t('admin.dashboard.day') },
  { value: 'hour', label: t('admin.dashboard.hour') },
])
const getTodayRangeDates = (): { start: string; end: string } => {
  const today = formatLocalDate(new Date())
  return { start: today, end: today }
}
const defaultRange = getTodayRangeDates()
const startDate = ref(defaultRange.start)
const endDate = ref(defaultRange.end)
// requestDateParams removes date bounds for request-ID searches across all retained records.
const requestDateParams = () =>
  filters.value.request_id ? { start_date: undefined, end_date: undefined } : {}
// filters owns the mutable usage query selection; page changes combine these values with
// sorting and paging, while background exports inherit active predicates.
const filters = ref<AdminUsageQueryParams>({
  user_id: undefined,
  model: undefined,
  group_id: undefined,
  request_type: undefined,
  billing_type: null,
  native_compaction_v2: null,
  start_date: startDate.value,
  end_date: endDate.value,
})
// concurrencyFilters snapshots only active request predicates. Explicit false and zero
// select ordinary requests and balance payments, so only empty selections are omitted.
const concurrencyFilters = computed<ConcurrencyFilters>(() => {
  const selected = filters.value
  return Object.fromEntries(
    concurrencyFilterKeys
      .filter((key) => {
        const value = selected[key]
        if (key === 'stream' && selected.request_type) return false
        if (key === 'request_source' && value === 'all') return false
        return value != null && value !== ''
      })
      .map((key) => [key, selected[key]]),
  )
})
const pagination = reactive({ page: 1, page_size: getPersistedPageSize(), total: 0 })
// sortState holds the server sort column and direction used by displayed usage pages.
const sortState = reactive({
  sort_by: 'created_at',
  sort_order: 'desc' as 'asc' | 'desc',
})

// getSingleQueryValue extracts a nonempty string from a router query value. Arrays use
// their first nonempty string, while null, missing values, and empty strings produce
// undefined for omission.
const getSingleQueryValue = (
  value: string | null | Array<string | null> | undefined,
): string | undefined => {
  if (Array.isArray(value))
    return value.find((item): item is string => typeof item === 'string' && item.length > 0)
  return typeof value === 'string' && value.length > 0 ? value : undefined
}

// getNumericQueryValue converts the selected query string to a finite number. Missing
// strings and nonfinite conversions produce undefined; this helper does not restrict
// identifiers to positive integer values.
const getNumericQueryValue = (
  value: string | null | Array<string | null> | undefined,
): number | undefined => {
  const raw = getSingleQueryValue(value)
  if (!raw) return undefined
  const parsed = Number(raw)
  return Number.isFinite(parsed) ? parsed : undefined
}

// applyRouteQueryFilters imports initial date and user values from the route. Supplied date
// endpoints replace the default range individually and clear automatic rolling-window
// resampling so explicit route dates stay fixed across manual refreshes.
const applyRouteQueryFilters = () => {
  const queryStartDate = getSingleQueryValue(route.query.start_date)
  const queryEndDate = getSingleQueryValue(route.query.end_date)
  const queryUserId = getNumericQueryValue(route.query.user_id)

  if (queryStartDate || queryEndDate) {
    activeRollingPreset.value = null
  }
  if (queryStartDate) {
    startDate.value = queryStartDate
  }
  if (queryEndDate) {
    endDate.value = queryEndDate
  }

  filters.value = {
    ...filters.value,
    user_id: queryUserId,
    start_date: startDate.value,
    end_date: endDate.value,
  }
  granularity.value = getGranularityForRange(startDate.value, endDate.value)
}

// loadRouteUserFilterLabel resolves the route-selected user into a readable filter label. A
// missing user identifier skips retrieval, and a current failed lookup displays the numeric
// identifier.
//
// Before requesting, it captures both user identity and the filter component's label
// revision. Success and failure compare both values before assigning a label. Selecting a
// user during the request therefore keeps the newer label, even when the selected numeric
// user remains unchanged.
const loadRouteUserFilterLabel = async () => {
  // Capture the user and label revision together so successful label
  // hydration cannot overwrite a newer selection.
  const requestedUserId = filters.value.user_id
  if (!requestedUserId) return
  const userLabelRevision = usageFiltersRef.value?.getUserLabelRevision?.()

  // routeUserFilterIsCurrent compares user identity and label revision with the captured
  // route lookup.
  const routeUserFilterIsCurrent = () =>
    filters.value.user_id === requestedUserId &&
    usageFiltersRef.value?.getUserLabelRevision?.() === userLabelRevision

  try {
    const user = await adminAPI.users.getById(requestedUserId, true)
    if (!routeUserFilterIsCurrent()) return
    usageFiltersRef.value?.setUserLabel?.(user.email || String(requestedUserId))
  } catch {
    // Use numeric identity only if both the filter and label revision still match; newer
    // selected labels survive a failed hydration.
    if (!routeUserFilterIsCurrent()) return
    usageFiltersRef.value?.setUserLabel?.(String(requestedUserId))
  }
}

// onDateRangeChange synchronizes the displayed dates with query filters, tracks whether a
// rolling preset is active, and chooses trend granularity. It then applies filters,
// resetting record pagination before dependent usage requests start using the new range.
const onDateRangeChange = (range: {
  startDate: string // beginning local date or timestamp
  endDate: string // ending local date or timestamp
  preset: string | null // optional date preset identifier
}) => {
  activeRollingPreset.value = isRollingRangePreset(range.preset) ? range.preset : null
  startDate.value = range.startDate
  endDate.value = range.endDate
  filters.value = {
    ...filters.value,
    start_date: range.startDate,
    end_date: range.endDate,
  }
  granularity.value = getGranularityForRange(range.startDate, range.endDate)
  applyFilters()
}

// buildUsageListParams combines paging, filters, sort, and the requested total-count mode.
// Request-ID filtering removes dates, while canonical request type controls compatible
// legacy stream values sent to the usage API.
const buildUsageListParams = (
  page: number,
  pageSize: number,
  exactTotal: boolean,
): AdminUsageQueryParams => {
  const requestType = filters.value.request_type
  // Translate canonical request mode through the shared compatibility map; modes without a
  // legacy stream equivalent omit that older predicate.
  const legacyStream = requestType ? requestTypeToLegacyStream(requestType) : filters.value.stream
  return {
    page,
    page_size: pageSize,
    exact_total: exactTotal,
    ...filters.value,
    ...requestDateParams(),
    stream: legacyStream === null ? undefined : legacyStream,
    sort_by: sortState.sort_by,
    sort_order: sortState.sort_order,
  }
}

// pageCursor owns the continuation associated with this view's last displayed page.
const pageCursor = createUsagePageCursor()

// loadLogs replaces the usage page using the current filters and sort order. Starting a new
// load aborts the previous controller before installing a new owner for the loading flag.
//
// A response publishes rows and total only while its signal remains active. Finalization
// checks controller identity so a superseded request cannot hide the loading indicator of a
// newer request. The error path retains previously displayed rows, with cancellation and
// ordinary failures handled by the page's notification policy.
const loadLogs = async () => {
  // Abort the previous list owner before installing the new controller so late completion
  // can identify that it no longer owns publication.
  abortController?.abort()
  const c = new AbortController()
  abortController = c
  loading.value = true
  try {
    const query = buildUsageListParams(pagination.page, pagination.page_size, true)
    const res = await adminAPI.usage.list(
      { ...query, cursor: pageCursor.next(query) },
      { signal: c.signal },
    )
    if (!c.signal.aborted) {
      pageCursor.remember(query, res.items)
      usageLogs.value = res.items
      pagination.total = res.total
    }
  } catch (error: any) {
    // Canceled list work stays quiet, while other failures are logged and the previous
    // records remain available for inspection.
    if (!isAbortError(error)) console.error('Failed to load usage logs:', error)
  } finally {
    if (abortController === c) loading.value = false
  }
}
// statsParams builds summary filters for an endpoint source and optional forced refresh. It
// applies request-ID date omission and compatible stream values before adding nocache for
// callers requesting fresh totals.
const statsParams = (source: EndpointSource, force: boolean) => {
  const requestType = filters.value.request_type
  const legacyStream = requestType ? requestTypeToLegacyStream(requestType) : filters.value.stream
  return {
    ...filters.value,
    ...requestDateParams(),
    stream: legacyStream === null ? undefined : legacyStream,
    endpoint_source: source,
    ...(force ? { nocache: 1 } : {}),
  }
}

// loadEndpointStats lazily loads upstream or raw-path totals and reuses successfully loaded
// sources unless forced. Inbound data belongs to the summary loader and returns immediately
// here.
//
// Every invocation aborts the earlier raw-source request and advances its sequence,
// including cache hits. Response publication checks both sequence and signal, while loading
// cleanup checks sequence ownership. Summary refresh clears the caches before calling this
// function, so a previous source request cannot repopulate an invalidated selection.
const loadEndpointStats = async (source: EndpointSource, force = false) => {
  // Changing raw endpoint source invalidates the previous request even on cache hits,
  // preventing its late response from repopulating an obsolete selection.
  endpointAbortController?.abort()
  const seq = ++endpointReqSeq
  if (source === 'inbound' || (!force && loadedRawEndpoints[source])) {
    rawEndpointLoading.value = false
    return
  }
  const controller = new AbortController()
  endpointAbortController = controller
  rawEndpointLoading.value = true
  try {
    const response = await adminAPI.usage.getStats(statsParams(source, force), {
      signal: controller.signal,
    })
    if (seq !== endpointReqSeq || controller.signal.aborted) return
    if (source === 'upstream') upstreamEndpointStats.value = response.upstream_endpoints || []
    else endpointPathStats.value = response.endpoint_paths || []
    loadedRawEndpoints[source] = true
  } catch (error) {
    // Ignore superseded or aborted raw-source failures; a current failure leaves its cache
    // flag unset so later selection can retry.
    if (seq !== endpointReqSeq || controller.signal.aborted) return
    console.error('Failed to load endpoint statistics:', error)
  } finally {
    if (seq === endpointReqSeq) rawEndpointLoading.value = false
  }
}

// loadStats refreshes the usage summary and inbound endpoint counts, optionally bypassing
// the server cache. It cancels the prior summary, advances its sequence, and invalidates
// both raw endpoint caches.
//
// The active raw endpoint starts independently, allowing summary cards and that chart to
// finish separately. Only the current summary sequence can replace totals, clear inbound
// results on error, or release its loading state. A failed refresh can retain totals
// from the same filter scope; a changed scope waits for its own summary.
const loadStats = async (force = false) => {
  // Cancel the prior summary before invalidating raw-source caches so the replacement
  // summary and selected raw chart use the refreshed filter state.
  statsAbortController?.abort()
  const controller = new AbortController()
  statsAbortController = controller
  const seq = ++statsReqSeq
  const scope = JSON.stringify(statsParams('inbound', false))
  if (scope !== usageStatsScope) usageStats.value = null
  loadedRawEndpoints.upstream = false
  loadedRawEndpoints.path = false
  upstreamEndpointStats.value = []
  endpointPathStats.value = []
  void loadEndpointStats(endpointDistributionSource.value, force)
  inboundEndpointLoading.value = true
  try {
    const response = await adminAPI.usage.getStats(statsParams('inbound', force), {
      signal: controller.signal,
    })
    if (seq !== statsReqSeq) return
    usageStatsScope = scope
    usageStats.value = response
    performanceStats.value =
      response.average_rpm == null || response.average_tpm == null
        ? null
        : { rpm: response.average_rpm, tpm: response.average_tpm }
    inboundEndpointStats.value = response.endpoints || []
  } catch (error) {
    // A superseded request cannot clear inbound counts for a newer set of filters;
    // a matching summary stays visible because its numeric totals still describe those filters.
    if (seq !== statsReqSeq) return
    console.error('Failed to load usage statistics:', error)
    inboundEndpointStats.value = []
  } finally {
    if (seq === statsReqSeq) inboundEndpointLoading.value = false
  }
}

// invalidateModelStatsCache marks every model-source result as needing retrieval. It
// retains displayed arrays so a refresh can keep earlier chart data visible until the next
// response replaces it.
const invalidateModelStatsCache = () => {
  // Invalidate reuse flags together while keeping displayed arrays, allowing charts to
  // retain their last values until a replacement request finishes.
  loadedModelSources.requested = false
  loadedModelSources.upstream = false
  loadedModelSources.mapping = false
}

// loadModelStats retrieves one model source unless its cache flag permits reuse and refresh
// is not forced. Requests include the selected dates and supported identity, request-mode,
// and billing filters.
//
// A shared model sequence makes the latest started request authoritative for publication
// and loading cleanup. Current success stores the result and marks that source loaded;
// current failure empties its array and clears its flag. Earlier responses are ignored,
// while invalidation itself retains previously displayed arrays until a current result
// arrives.
const loadModelStats = async (source: ModelSource, force = false) => {
  if (!force && loadedModelSources[source]) {
    return
  }

  // Capture model request ownership before fetching so a newer started model
  // request controls published rows, cache flags, and loading cleanup.
  const seq = ++modelStatsReqSeq
  modelStatsLoading.value = true
  try {
    const requestType = filters.value.request_type
    const legacyStream = requestType ? requestTypeToLegacyStream(requestType) : filters.value.stream
    const baseParams = {
      start_date: filters.value.start_date || startDate.value,
      end_date: filters.value.end_date || endDate.value,
      user_id: filters.value.user_id,
      model: filters.value.model,
      api_key_id: filters.value.api_key_id,
      provider_id: filters.value.provider_id,
      group_id: filters.value.group_id,
      team_id: filters.value.team_id,
      request_type: requestType,
      request_source: filters.value.request_source || 'all',
      stream: legacyStream === null ? undefined : legacyStream,
      billing_type: filters.value.billing_type,
      native_compaction_v2: filters.value.native_compaction_v2,
    }

    const response = await adminAPI.dashboard.getModelStats({ ...baseParams, model_source: source })

    if (seq !== modelStatsReqSeq) return

    const models = response.models || []
    if (source === 'requested') {
      requestedModelStats.value = models
    } else if (source === 'upstream') {
      upstreamModelStats.value = models
    } else {
      mappingModelStats.value = models
    }
    loadedModelSources[source] = true
  } catch (error) {
    // Clear only the failed current source and mark it unloaded so a later source
    // selection can retry the model query.
    if (seq !== modelStatsReqSeq) return
    console.error('Failed to load model stats:', error)
    if (source === 'requested') {
      requestedModelStats.value = []
    } else if (source === 'upstream') {
      upstreamModelStats.value = []
    } else {
      mappingModelStats.value = []
    }
    loadedModelSources[source] = false
  } finally {
    if (seq === modelStatsReqSeq) modelStatsLoading.value = false
  }
}

// loadChartData retrieves trends and group distributions for the selected usage filters.
// Request-ID searches hide those charts and skip the snapshot request. Performance
// averages arrive through loadStats with the other filtered usage totals.
//
// A sequence identifies the current snapshot so older responses cannot replace
// newer charts, including after unmount or a filter change. Current failures retain
// the preceding chart arrays. Model statistics use their separate loader and source
// cache, while snapshots request only the trend and group sections displayed here.
const loadPerformanceTrend = async (force: boolean) => {
  performanceController?.abort()
  if (filters.value.request_id) return
  const controller = new AbortController()
  performanceController = controller
  performanceLoading.value = true
  performanceFailed.value = false
  const requestType = filters.value.request_type
  const stream = requestType ? requestTypeToLegacyStream(requestType) : filters.value.stream
  try {
    const result = await adminAPI.usage.getPerformanceTrend(
      {
        ...breakdownFilters.value,
        start_date: startDate.value,
        end_date: endDate.value,
        granularity: granularity.value,
        model: filters.value.model,
        stream: stream ?? undefined,
        billing_mode: filters.value.billing_mode,
        ...(force ? { nocache: 1 } : {}),
      },
      { signal: controller.signal },
    )
    if (!controller.signal.aborted) performancePoints.value = result.points
  } catch {
    if (controller.signal.aborted) return
    performancePoints.value = []
    performanceFailed.value = true
  } finally {
    if (!controller.signal.aborted) performanceLoading.value = false
  }
}

const loadChartData = async (force = false) => {
  clearTimeout(initialSnapshotTimer)
  void loadPerformanceTrend(force)
  const includeCharts = !filters.value.request_id
  // Capture chart ownership before awaiting the snapshot so only the latest
  // request publishes successful arrays and releases loading.
  const seq = ++chartReqSeq
  chartsLoading.value = includeCharts
  if (!includeCharts) return
  try {
    const requestType = filters.value.request_type
    const legacyStream = requestType ? requestTypeToLegacyStream(requestType) : filters.value.stream
    const snapshot = await adminAPI.dashboard.getSnapshotV2({
      start_date: filters.value.start_date || startDate.value,
      end_date: filters.value.end_date || endDate.value,
      granularity: granularity.value,
      user_id: filters.value.user_id,
      model: filters.value.model,
      api_key_id: filters.value.api_key_id,
      provider_id: filters.value.provider_id,
      group_id: filters.value.group_id,
      team_id: filters.value.team_id,
      request_type: requestType,
      request_source: filters.value.request_source || 'all',
      stream: legacyStream === null ? undefined : legacyStream,
      billing_type: filters.value.billing_type,
      native_compaction_v2: filters.value.native_compaction_v2,
      include_stats: false,
      include_trend: includeCharts,
      include_model_stats: false,
      include_group_stats: includeCharts,
      include_users_trend: false,
    })
    if (seq !== chartReqSeq) return
    trendData.value = snapshot.trend || []
    groupStats.value = snapshot.groups || []
  } catch (error) {
    // Keep preceding charts on a current request failure; changes to the summary
    // selection already revoked earlier snapshots' publication rights.
    if (seq !== chartReqSeq) return
    console.error('Failed to load chart data:', error)
  } finally {
    if (seq === chartReqSeq) chartsLoading.value = false
  }
}
// applyFilters resets usage and error pagination, invalidates model caches, and reloads
// usage sections. Errors reload only while their tab is active; inactive rows are cleared
// for the next visit.
const applyFilters = () => {
  pagination.page = 1
  invalidateModelStatsCache()
  loadLogs()
  loadStats()
  loadModelStats(modelDistributionSource.value, true)
  loadChartData()
  errPage.value = 1
  if (activeTab.value === 'errors') {
    loadAdminErrors()
  } else {
    errRows.value = []
  }
}
// refreshData resamples any active rolling range, then refreshes usage sections and forces
// fresh summary and model data. It also reloads active errors and an already mounted
// ranking when its props did not change, leaving each operation to manage its own completion.
const refreshData = () => {
  let rangeChanged = false
  if (activeRollingPreset.value) {
    const refreshed = resolveRollingRange(activeRollingPreset.value)
    rangeChanged = startDate.value !== refreshed.startDate || endDate.value !== refreshed.endDate
    startDate.value = refreshed.startDate
    endDate.value = refreshed.endDate
    filters.value = {
      ...filters.value,
      start_date: refreshed.startDate,
      end_date: refreshed.endDate,
    }
  }
  invalidateModelStatsCache()
  loadLogs()
  loadStats(true)
  loadModelStats(modelDistributionSource.value, true)
  loadChartData(true)
  if (activeTab.value === 'errors') loadAdminErrors()
  // UserTokenRanking reloads automatically when startDate/endDate props change; invoke
  // reload explicitly only when endpoints stayed unchanged to avoid duplicate requests.
  if (rankingMounted.value && !rangeChanged) rankingRef.value?.reload()
}
// resetFilters restores today and clears the rolling preset and query predicates.
// It recalculates granularity and applies the resulting selection so list, summary, model,
// and visible error queries use matching filters.
const resetFilters = () => {
  const range = getTodayRangeDates()
  activeRollingPreset.value = null
  startDate.value = range.start
  endDate.value = range.end
  filters.value = {
    start_date: startDate.value,
    end_date: endDate.value,
    request_type: undefined,
    billing_type: null,
    native_compaction_v2: null,
    billing_mode: undefined,
  }
  granularity.value = getGranularityForRange(startDate.value, endDate.value)
  applyFilters()
}
// handlePageChange selects a usage page and reloads its records.
const handlePageChange = (p: number) => {
  pagination.page = p
  loadLogs()
}
// handlePageSizeChange updates the record count and reloads the first page. Resetting
// pagination prevents an old page index from pointing beyond the newly sized sequence of
// usage pages.
const handlePageSizeChange = (s: number) => {
  pagination.page_size = s
  pagination.page = 1
  loadLogs()
}
// handleSort stores the requested server ordering and reloads page one. Returning to the
// first page gives the selected ordering a consistent starting point for the usage table.
const handleSort = (key: string, order: 'asc' | 'desc') => {
  sortState.sort_by = key
  sortState.sort_order = order
  pagination.page = 1
  loadLogs()
}

// handleIpGeoBatchFailed reports the shared batch IP lookup failure notification.
const handleIpGeoBatchFailed = () => {
  appStore.showError(t('usage.ipGeo.batchFailed'))
}
// openExportDialog snapshots resolved filter labels from UsageFilters and opens the
// background CSV export dialog.
const openExportDialog = () => {
  exportFilterLabels.value = usageFiltersRef.value?.getFilterSummaryLabels?.() ?? []
  showExportDialog.value = true
}
// openCleanupDialog snapshots resolved filter labels from UsageFilters and opens the
// cleanup task editor with the current page filters.
const openCleanupDialog = () => {
  cleanupFilterLabels.value = usageFiltersRef.value?.getFilterSummaryLabels?.() ?? []
  cleanupDialogVisible.value = true
}
// getRequestTypeLabel translates the canonical usage request mode after legacy resolution.
// Unrecognized modes produce the unknown label so exported rows retain an explicit
// request-type cell for incomplete records.
const getRequestTypeLabel = (log: AdminUsageLog): string => {
  const requestType = resolveUsageRequestType(log)
  if (requestType === 'cyber') return t('usage.cyber')
  if (requestType === 'live') return t('usage.live')
  if (requestType === 'ws_v2') return t('usage.ws')
  if (requestType === 'stream') return t('usage.stream')
  if (requestType === 'sync') return t('usage.sync')
  return t('usage.unknown')
}

// exportToExcel retrieves filtered usage pages and writes an administrator workbook. A
// running export blocks another start, and its controller supports cancellation while pages
// are being fetched.
//
// The first page establishes the expected total; each appended batch advances row counts
// and sets numeric TPS precision on the corresponding spreadsheet cells. Administrator
// columns retain provider costs, upstream identities, and diagnostic timing separately from
// user charges, with monetary units in column headers. Cancellation skips saving, and
// final cleanup releases progress only when
// the controller still belongs to this export.
const exportToExcel = async () => {
  if (exporting.value) return
  exporting.value = true
  exportProgress.show = true
  const c = new AbortController()
  exportAbortController = c
  try {
    let p = 1
    let total = pagination.total
    let exportedCount = 0
    const selection = buildUsageListParams(1, 100, true)
    let cursor: string | undefined
    const XLSX = await import('xlsx')
    const { saveAs } = await import('file-saver')
    const headers = [
      t('usage.time'),
      t('admin.usage.user'),
      t('usage.apiKeyFilter'),
      t('admin.usage.provider'),
      t('usage.model'),
      t('usage.upstreamModel'),
      t('usage.upstreamResponseModel'),
      t('usage.upstreamModelMismatch'),
      t('usage.requestedReasoningEffort'),
      t('usage.reasoningEffort'),
      t('admin.usage.group'),
      t('usage.inboundEndpoint'),
      t('usage.upstreamEndpoint'),
      t('usage.type'),
      t('admin.usage.inputTokens'),
      t('admin.usage.outputTokens'),
      t('admin.usage.cacheReadTokens'),
      t('admin.usage.cacheCreationTokens'),
      `${t('admin.usage.inputCost')} (${usdUnitName})`,
      `${t('admin.usage.outputCost')} (${usdUnitName})`,
      `${t('admin.usage.cacheReadCost')} (${usdUnitName})`,
      `${t('admin.usage.cacheCreationCost')} (${usdUnitName})`,
      t('usage.rate'),
      t('usage.providerMultiplier'),
      `${t('usage.original')} (${usdUnitName})`,
      `${t('usage.userBilled')} (${balanceUnitName.value})`,
      `${t('usage.providerBilled')} (${usdUnitName})`,
      t('usage.firstToken'),
      t('usage.ttftMode'),
      t('usage.duration'),
      t('usage.tpsExport'),
      t('usage.detailedTiming'),
      t('admin.usage.requestId'),
      t('admin.usage.upstreamRequestId'),
      t('usage.userAgent'),
      t('admin.usage.ipAddress'),
    ]
    const ws = XLSX.utils.aoa_to_sheet([headers])
    const tpsColumn = headers.indexOf(t('usage.tpsExport'))
    while (true) {
      const res = await adminUsageAPI.list(
        { ...selection, page: p, cursor, exact_total: !cursor },
        { signal: c.signal },
      )
      if (c.signal.aborted) break
      if (p === 1) {
        total = res.total
        exportProgress.total = total
      }
      const rows = (res.items || []).map((log: AdminUsageLog) => [
        log.created_at,
        log.user?.email || '',
        log.api_key?.name || '',
        log.provider?.name || '',
        log.model,
        log.upstream_model || '',
        log.upstream_response_model || '',
        log.upstream_model_mismatch == null
          ? ''
          : t(log.upstream_model_mismatch ? 'common.yes' : 'common.no'),
        formatReasoningEffort(log.requested_reasoning_effort || log.reasoning_effort),
        formatReasoningEffort(log.reasoning_effort),
        log.group?.name || '',
        log.inbound_endpoint || '',
        log.upstream_endpoint || '',
        getRequestTypeLabel(log),
        log.input_tokens,
        log.output_tokens,
        log.cache_read_tokens,
        log.cache_creation_tokens,
        log.input_cost ?? 0,
        log.output_cost ?? 0,
        log.cache_read_cost ?? 0,
        log.cache_creation_cost ?? 0,
        log.rate_multiplier ?? 1,
        log.provider_rate_multiplier ?? 1,
        log.total_cost ?? 0,
        log.actual_cost ?? 0,
        (log.provider_stats_cost ?? log.total_cost) * (log.provider_rate_multiplier ?? 1),
        log.ttft_ms ?? '',
        log.ttft_mode === 'first_event'
          ? t('usage.latencyFirstEvent')
          : log.ttft_mode === 'first_output'
            ? t('usage.latencyFirstToken')
            : '',
        log.duration_ms,
        calculateUsageTps(log) ?? '',
        formatRequestTimingForExport(log.detailed_timing),
        log.request_id || '',
        log.upstream_request_id || '',
        log.user_agent || '',
        log.ip_address || '',
      ])
      if (rows.length) {
        XLSX.utils.sheet_add_aoa(ws, rows, { origin: -1 })
        // Apply display precision after appending each batch so TPS cells retain
        // numeric values usable by spreadsheet calculations.
        for (let index = 0; index < rows.length; index++) {
          const cell = ws[XLSX.utils.encode_cell({ r: exportedCount + index + 1, c: tpsColumn })]
          if (cell?.t === 'n') cell.z = '0.0'
          // Monetary amounts and multipliers remain numbers so spreadsheet sums
          // work, while number formats keep the requested visible precision.
          for (const column of [18, 19, 20, 21, 22, 23, 24, 25, 26]) {
            const numericCell =
              ws[XLSX.utils.encode_cell({ r: exportedCount + index + 1, c: column })]
            if (numericCell?.t === 'n')
              numericCell.z = column === 22 || column === 23 ? '0.0000' : '0.000000'
          }
        }
      }
      exportedCount += rows.length
      exportProgress.current = exportedCount
      // Show rounded progress capped at a completed percentage.
      exportProgress.progress =
        total > 0 ? Math.min(100, Math.round((exportedCount / total) * 100)) : 0
      if (exportedCount >= total || res.items.length < 100) break
      cursor = usagePageCursor(selection.sort_by, res.items[res.items.length - 1])
      p++
    }
    if (!c.signal.aborted) {
      const wb = XLSX.utils.book_new()
      XLSX.utils.book_append_sheet(wb, ws, 'Usage')
      saveAs(
        new Blob([XLSX.write(wb, { bookType: 'xlsx', type: 'array' })], {
          type: 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet',
        }),
        `usage_${selection.start_date}_to_${selection.end_date}.xlsx`,
      )
      appStore.showSuccess(t('usage.exportSuccess'))
    }
  } catch (error) {
    // An export rejection reports failure and skips workbook saving; controller-owned
    // cleanup still releases the progress dialog for subsequent attempts.
    if (c.signal.aborted) return
    console.error('Failed to export:', error)
    appStore.showError(t('usage.exportFailed'))
  } finally {
    if (exportAbortController === c) {
      exportAbortController = null
      exporting.value = false
      exportProgress.show = false
    }
  }
}

// Usage column constants define mandatory fields, default hidden choices, and the browser
// storage namespace for saved preferences.
const ALWAYS_VISIBLE = ['user', 'created_at']
const DEFAULT_HIDDEN_COLUMNS = ['reasoning_effort', 'upstream_request_id', 'user_agent']
const HIDDEN_COLUMNS_KEY = 'usage-hidden-columns'
const HIDDEN_COLUMNS_VERSION_KEY = 'usage-hidden-columns-version'
// HIDDEN_COLUMNS_CURRENT_VERSION identifies the migration that adds upstream request ID to
// stored hidden preferences while keeping existing choices.
const HIDDEN_COLUMNS_CURRENT_VERSION = 'upstream-request-id-hidden-by-default'

// allColumns supplies the canonical translated usage column order before mandatory and
// saved visibility choices are applied.
const allColumns = computed(() => [
  { key: 'user', label: t('admin.usage.user'), sortable: false, class: 'w-36 min-w-36 max-w-36' },
  { key: 'api_key', label: t('usage.apiKeyFilter'), sortable: false },
  { key: 'provider', label: t('admin.usage.provider'), sortable: false },
  { key: 'model', label: t('usage.model'), sortable: true },
  { key: 'reasoning_effort', label: t('usage.reasoningEffort'), sortable: false },
  { key: 'endpoint', label: t('usage.endpoint'), sortable: false },
  { key: 'group', label: t('admin.usage.group'), sortable: false },
  { key: 'stream', label: t('usage.type'), sortable: false },
  { key: 'billing_mode', label: t('admin.usage.billingMode'), sortable: false },
  { key: 'tokens', label: t('usage.tokens'), sortable: false },
  { key: 'cache_rate', label: t('usage.cacheRate'), sortable: false },
  { key: 'cost', label: t('usage.cost'), sortable: false },
  { key: 'latency', label: t('usage.latency'), sortable: false },
  { key: 'tps', label: t('usage.tps'), sortable: false },
  { key: 'created_at', label: t('usage.time'), sortable: true },
  { key: 'request_id', label: t('admin.usage.requestId'), sortable: false },
  { key: 'upstream_request_id', label: t('admin.usage.upstreamRequestId'), sortable: false },
  { key: 'user_agent', label: t('usage.userAgent'), sortable: false },
  { key: 'ip_address', label: t('admin.usage.ipAddress'), sortable: false },
])

// Usage visibility state keeps a mutable hidden-key set and derives the optional controls
// and displayed column definitions.
const hiddenColumns = reactive<Set<string>>(new Set())

const toggleableColumns = computed(() =>
  allColumns.value.filter((col) => !ALWAYS_VISIBLE.includes(col.key)),
)

const visibleColumns = computed(() =>
  allColumns.value.filter((col) => ALWAYS_VISIBLE.includes(col.key) || !hiddenColumns.has(col.key)),
)

// isColumnVisible reports whether a column key is absent from saved hidden choices.
const isColumnVisible = (key: string) => !hiddenColumns.has(key)

// toggleColumn flips one usage visibility choice before persisting its hidden set and
// migration version. Storage errors are logged, leaving the in-memory selection active for
// the current page session.
const toggleColumn = (key: string) => {
  if (hiddenColumns.has(key)) {
    hiddenColumns.delete(key)
  } else {
    hiddenColumns.add(key)
  }
  try {
    // Write the hidden set before its migration version so a later load can retry
    // migration when the second write fails.
    localStorage.setItem(HIDDEN_COLUMNS_KEY, JSON.stringify([...hiddenColumns]))
    localStorage.setItem(HIDDEN_COLUMNS_VERSION_KEY, HIDDEN_COLUMNS_CURRENT_VERSION)
  } catch (e) {
    // Browser persistence failure leaves the selected usage visibility active in memory,
    // while logging that a future reload may not retain it.
    console.error('Failed to save columns:', e)
  }
}

// Error column constants define mandatory detail fields and a separate browser preference
// namespace from the usage table.
const ERR_ALWAYS_VISIBLE = ['user', 'status', 'created_at', 'actions']
const ERR_DEFAULT_HIDDEN_COLUMNS = ['user_agent']
const ERR_HIDDEN_COLUMNS_KEY = 'usage-error-hidden-columns'

// errAllColumns supplies settings keys in the order understood by the error table that
// renders these records.
const errAllColumns = computed(() => [
  { key: 'user', label: t('admin.ops.errorLog.user') },
  { key: 'api_key', label: t('admin.ops.errorLog.apiKey') },
  { key: 'provider', label: t('admin.ops.errorLog.provider') },
  { key: 'platform', label: t('admin.ops.errorLog.platform') },
  { key: 'model', label: t('admin.ops.errorLog.model') },
  { key: 'endpoint', label: t('admin.ops.errorLog.endpoint') },
  { key: 'group', label: t('admin.ops.errorLog.group') },
  { key: 'type', label: t('admin.ops.errorLog.type') },
  { key: 'category', label: t('usage.errors.category') },
  { key: 'status', label: t('admin.ops.errorLog.status') },
  { key: 'upstream_status', label: t('admin.ops.errorLog.upstreamStatus') },
  { key: 'message', label: t('admin.ops.errorLog.message') },
  { key: 'created_at', label: t('admin.ops.errorLog.time') },
  { key: 'user_agent', label: t('usage.userAgent') },
  { key: 'client_ip', label: t('admin.ops.errorLog.ip') },
  { key: 'actions', label: t('admin.ops.errorLog.action') },
])

// Error visibility state stores its own hidden-key set so changing error columns does not
// alter usage-table preferences.
const errHiddenColumns = reactive<Set<string>>(new Set())

const errToggleableColumns = computed(() =>
  errAllColumns.value.filter((col) => !ERR_ALWAYS_VISIBLE.includes(col.key)),
)

const errVisibleColumnKeys = computed(() =>
  errAllColumns.value
    .filter((col) => ERR_ALWAYS_VISIBLE.includes(col.key) || !errHiddenColumns.has(col.key))
    .map((col) => col.key),
)

// toggleErrColumn flips one error visibility choice and persists the error hidden set.
// Storage errors are logged while the current in-memory table selection remains available
// to the user.
const toggleErrColumn = (key: string) => {
  if (errHiddenColumns.has(key)) {
    errHiddenColumns.delete(key)
  } else {
    errHiddenColumns.add(key)
  }
  try {
    // Persist the error hidden set separately from usage preferences so changing one tab
    // leaves the other tab's saved column choices intact.
    localStorage.setItem(ERR_HIDDEN_COLUMNS_KEY, JSON.stringify([...errHiddenColumns]))
  } catch (e) {
    // Browser persistence failure leaves error visibility active in memory and reports the
    // issue only to the console for this interaction.
    console.error('Failed to save error columns:', e)
  }
}

// loadSavedErrColumns restores the error hidden-key set from browser storage. Missing
// preferences or unreadable JSON use default hidden columns so the error table still starts
// with a usable selection.
const loadSavedErrColumns = () => {
  try {
    const saved = localStorage.getItem(ERR_HIDDEN_COLUMNS_KEY)
    const keys = saved ? (JSON.parse(saved) as string[]) : ERR_DEFAULT_HIDDEN_COLUMNS
    keys.forEach((key) => errHiddenColumns.add(key))
  } catch {
    // Use error-column defaults when saved values cannot be read or decoded, allowing the
    // table to initialize despite unavailable browser preferences.
    ERR_DEFAULT_HIDDEN_COLUMNS.forEach((key) => errHiddenColumns.add(key))
  }
}

// currentToggleableColumns selects the current tab's column controls while each table
// retains its own saved visibility state.
const currentToggleableColumns = computed(() =>
  activeTab.value === 'errors' ? errToggleableColumns.value : toggleableColumns.value,
)
// isCurrentColumnVisible checks the active tab's hidden set for the requested key.
const isCurrentColumnVisible = (key: string) =>
  activeTab.value === 'errors' ? !errHiddenColumns.has(key) : isColumnVisible(key)
// toggleCurrentColumn delegates a visibility change to the active tab's preference owner.
const toggleCurrentColumn = (key: string) =>
  activeTab.value === 'errors' ? toggleErrColumn(key) : toggleColumn(key)

// loadSavedColumns restores administrator usage visibility and migrates old hidden-column
// preferences. Existing saved keys remain in the hidden set, while an outdated version adds
// upstream request ID before saving the updated set and version.
//
// New profiles use the default hidden choices and record the current version. Storage or
// parsing failures add defaults to the in-memory set, including any keys already restored
// before failure. The writes are sequential, so a failed version write can leave the
// updated hidden set available for the next load.
const loadSavedColumns = () => {
  try {
    const saved = localStorage.getItem(HIDDEN_COLUMNS_KEY)
    if (saved) {
      ;(JSON.parse(saved) as string[]).forEach((key) => {
        hiddenColumns.add(key)
      })
      // Append the newly hidden column before storing the migration version so saved
      // choices for existing columns remain intact.
      const savedVersion = localStorage.getItem(HIDDEN_COLUMNS_VERSION_KEY)
      if (savedVersion !== HIDDEN_COLUMNS_CURRENT_VERSION) {
        hiddenColumns.add('upstream_request_id')
        localStorage.setItem(HIDDEN_COLUMNS_KEY, JSON.stringify([...hiddenColumns]))
        localStorage.setItem(HIDDEN_COLUMNS_VERSION_KEY, HIDDEN_COLUMNS_CURRENT_VERSION)
      }
    } else {
      DEFAULT_HIDDEN_COLUMNS.forEach((key) => {
        hiddenColumns.add(key)
      })
      localStorage.setItem(HIDDEN_COLUMNS_VERSION_KEY, HIDDEN_COLUMNS_CURRENT_VERSION)
    }
  } catch {
    // Add usage defaults after a read or write failure; any keys already restored remain
    // in the set for this session.
    DEFAULT_HIDDEN_COLUMNS.forEach((key) => {
      hiddenColumns.add(key)
    })
  }
}

// DetailTab identifies usage records, errors, or the administrator user ranking.
type DetailTab = 'usage' | 'errors' | 'ranking'
// Tab state selects the displayed section while rankingMounted retains the ranking instance
// after its first visit.
const activeTab = ref<DetailTab>('usage')
const detailTabs = computed(() => [
  { key: 'usage' as const, label: t('usage.tabs.usage'), icon: 'document' as const },
  { key: 'errors' as const, label: t('usage.tabs.errors'), icon: 'exclamationTriangle' as const },
  { key: 'ranking' as const, label: t('usage.tabs.ranking'), icon: 'chart' as const },
])
// Component refs coordinate ranking reloads and programmatic user-label changes with the
// shared filter panel.
const usageFiltersRef = ref<InstanceType<typeof UsageFilters> | null>(null)
const rankingMounted = ref(false)
const rankingRef = ref<InstanceType<typeof UserTokenRanking> | null>(null)

// switchTab selects the visible detail section and lazily starts its data needs. Empty
// error rows trigger retrieval, while first ranking selection mounts its component for
// subsequent reactive filter updates.
const switchTab = (tab: DetailTab) => {
  activeTab.value = tab
  if (tab === 'errors' && errRows.value.length === 0) loadAdminErrors()
  if (tab === 'ranking') rankingMounted.value = true
}

// Error request state owns its records, loading flag, paging, server sort, and selected
// detail dialog independently of usage rows.
const errRows = ref<OpsErrorLog[]>([])
const errLoading = ref(false)
const errPage = ref(1)
// errPageSizeOptions matches the error table selector within the Ops API limit,
// so restoring a larger preference selects an available page length.
const errPageSizeOptions = getConfiguredTablePageSizeOptions().filter((size) => size <= 500)
// errPageSize restores the saved browser choice before the first error query, capped
// to the largest allowed option so frontend and server pagination counts agree.
const errPageSize = ref(Math.min(getPersistedPageSize(), Math.max(...errPageSizeOptions)))
const errTotal = ref(0)
const errSortBy = ref('created_at')
const errSortOrder = ref<'asc' | 'desc'>('desc')
const showErrorModal = ref(false)
const selectedErrorId = ref<number | null>(null)

// loadAdminErrors retrieves administrator error records using supported shared and
// error-specific predicates. Request-ID searches omit time bounds, date-only bounds expand
// to local day boundaries while timestamp bounds convert directly to RFC3339, failures
// retain earlier rows and report an error, and loading clears after settlement.
const loadAdminErrors = async () => {
  errLoading.value = true
  try {
    const resp = await listErrorLogs({
      page: errPage.value,
      page_size: errPageSize.value,
      view: 'all',
      request_id: filters.value.request_id || undefined,
      start_time: filters.value.request_id
        ? undefined
        : rangeEndpointToRFC3339(filters.value.start_date),
      end_time: filters.value.request_id
        ? undefined
        : rangeEndpointToRFC3339(filters.value.end_date, { endOfDay: true }),
      user_id: filters.value.user_id ?? undefined,
      api_key_id: filters.value.api_key_id ?? undefined,
      provider_id: filters.value.provider_id ?? undefined,
      group_id: filters.value.group_id ?? undefined,
      model: filters.value.model || undefined,
      phase: filters.value.error_phase || undefined,
      category: filters.value.error_category || undefined,
      status_codes:
        filters.value.status_code != null ? String(filters.value.status_code) : undefined,
      upstream_status_codes:
        filters.value.upstream_status_code != null
          ? String(filters.value.upstream_status_code)
          : undefined,
      sort_by: errSortBy.value,
      sort_order: errSortOrder.value,
    })
    errRows.value = resp.items
    errTotal.value = resp.total
  } catch (error) {
    // Keep the earlier error page after retrieval fails and notify the administrator; the
    // finalizer still releases its loading indicator.
    console.error('Failed to load admin errors:', error)
    appStore.showError(t('usage.errors.failedToLoad'))
  } finally {
    errLoading.value = false
  }
}

// onErrSort stores the error ordering and reloads its first page.
const onErrSort = (sortBy: string, sortOrder: 'asc' | 'desc') => {
  errSortBy.value = sortBy
  errSortOrder.value = sortOrder
  errPage.value = 1
  loadAdminErrors()
}
// onErrPage selects an error page and starts its retrieval.
const onErrPage = (p: number) => {
  errPage.value = p
  loadAdminErrors()
}
// onErrPageSize changes error page size and reloads from the first page.
const onErrPageSize = (s: number) => {
  errPageSize.value = s
  errPage.value = 1
  loadAdminErrors()
}
// openError selects an error record and opens its administrator detail dialog.
const openError = (id: number) => {
  selectedErrorId.value = id
  showErrorModal.value = true
}

// Column menu state owns the dropdown visibility, container for outside-click dismissal,
// and viewport-clamped horizontal style.
const showColumnDropdown = ref(false)
const columnDropdownRef = ref<HTMLElement | null>(null)
const { panelStyle: columnPanelStyle } = useAnchoredPanel(columnDropdownRef, showColumnDropdown, {
  widthRem: 12,
})

// handleColumnClickOutside closes the column menu when a document click lands outside its
// container. A missing container leaves visibility untouched, allowing the handler to run
// during mount transitions.
const handleColumnClickOutside = (event: MouseEvent) => {
  if (columnDropdownRef.value && !columnDropdownRef.value.contains(event.target as HTMLElement)) {
    showColumnDropdown.value = false
  }
}

applyRouteQueryFilters()
onMounted(() => {
  void loadRouteUserFilterLabel()
  loadLogs()
  loadStats()
  loadModelStats(modelDistributionSource.value, true)
  // Start the initial snapshot after table and summary retrieval begins; retain
  // the timer so leaving the page before dispatch can cancel that pending work.
  initialSnapshotTimer = setTimeout(() => {
    void loadChartData()
  }, 120)
  loadSavedColumns()
  loadSavedErrColumns()
  // Register one document listener for this mounted page so clicks outside the column menu
  // can close its floating controls.
  document.addEventListener('click', handleColumnClickOutside)
})
watch(endpointDistributionSource, (source) => {
  void loadEndpointStats(source)
})

// Clear rates and revoke pending summary and chart responses when effective summary
// filters change. Query serialization also covers the interval before the filter's
// change event starts its replacement requests; unchanged refreshes retain their rates.
watch(
  () => JSON.stringify(statsParams('inbound', false)),
  () => {
    performanceStats.value = null
    statsReqSeq += 1
    statsAbortController?.abort()
    chartReqSeq += 1
  },
  { flush: 'sync' },
)

// Release page-owned request controllers and the outside-click listener when leaving this
// view so pending cancelable work cannot retain those resources.
onUnmounted(() => {
  performanceController?.abort()
  // Clear deferred dispatch and invalidate active snapshot ownership together
  // so neither scheduled charts nor late summaries can publish data afterward.
  clearTimeout(initialSnapshotTimer)
  chartReqSeq += 1
  statsReqSeq += 1
  endpointReqSeq += 1
  statsAbortController?.abort()
  endpointAbortController?.abort()
  abortController?.abort()
  exportAbortController?.abort()
  document.removeEventListener('click', handleColumnClickOutside)
})

watch(modelDistributionSource, (source) => {
  void loadModelStats(source)
})

defineExpose({ requestedModelStats, refreshData })
</script>
