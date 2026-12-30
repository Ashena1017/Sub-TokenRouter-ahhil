import { formatLocalDate, resolveRollingRange } from '@/utils/dateRange'
import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, ref } from 'vue'

import UsageView from '../UsageView.vue'
import Pagination from '@/components/common/Pagination.vue'
import type { AdminUsageStatsResponse } from '@/api/admin/usage'

// UsageView.spec.ts tests administrator usage queries, endpoint caching, route hydration,
// and background CSV export panel integration. API substitutes control response order and
// child controls expose page actions, while column preference cases retain the real page
// storage operations.

// Administrator API substitutes record list, summary, concurrency, chart, user, and export
// queries; routeQuery supplies mutable initial navigation filters for hydration cases.
const {
  list,
  getStats,
  getPerformanceTrend,
  getActiveRequests,
  getSnapshotV2,
  getById,
  getModelStats,
  listErrorLogs,
  listExportTasks,
  routeQuery,
} = vi.hoisted(() => {
  vi.stubGlobal('localStorage', {
    getItem: vi.fn(() => null),
    setItem: vi.fn(),
    removeItem: vi.fn(),
  })

  return {
    list: vi.fn(),
    getStats: vi.fn(),
    getPerformanceTrend: vi.fn().mockResolvedValue({ points: [] }),
    getActiveRequests: vi.fn(),
    getSnapshotV2: vi.fn(),
    getById: vi.fn(),
    getModelStats: vi.fn(),
    listErrorLogs: vi.fn(),
    listExportTasks: vi.fn().mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      page_size: 10,
      pages: 0,
    }),
    routeQuery: {} as Record<string, string>,
  }
})

// messages supplies administrator chart, table, and column-setting labels so tests locate
// controls and compare visible headings.
const messages: Record<string, string> = {
  'usage.tps': 'TPS',
  'usage.cacheRate': 'Cache rate',
  'usage.tpsExport': 'TPS (tok/s)',
  'admin.dashboard.timeRange': 'Time Range',
  'admin.dashboard.day': 'Day',
  'admin.dashboard.hour': 'Hour',
  'admin.usage.failedToLoadUser': 'Failed to load user',
  'admin.usage.requestId': 'Request ID',
  'admin.usage.upstreamRequestId': 'Upstream ID',
  'usage.requestedModel': 'Requested model',
  'usage.sentUpstreamModel': 'Sent upstream model',
  'usage.upstreamResponseModel': 'Upstream response model',
  'usage.upstreamModelMismatch': 'Upstream model mismatch',
  'common.yes': 'Yes',
  'common.no': 'No',
}

vi.mock('@/api/admin', () => ({
  adminAPI: {
    usage: {
      list,
      getStats,
      getPerformanceTrend,
    },
    dashboard: {
      getActiveRequests,
      getSnapshotV2,
      getModelStats,
    },
    users: {
      getById,
    },
  },
}))

vi.mock('@/api/admin/usage', () => ({
  adminUsageAPI: {
    listExportTasks,
  },
}))

vi.mock('@/api/admin/ops', () => ({
  listErrorLogs,
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showWarning: vi.fn(),
    showSuccess: vi.fn(),
    showInfo: vi.fn(),
  }),
}))

vi.mock('@/utils/format', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/utils/format')>()),
  formatReasoningEffort: (value: string | null | undefined) => value ?? '-',
}))

vi.mock('@/composables/useBalanceDisplay', () => ({
  useBalanceDisplay: () => ({
    balanceUnitName: { value: 'Credits' },
    usdUnitName: 'USD',
    formatBalanceAmount: (value: number) => `$${value.toFixed(4)}`,
    formatUsdAmount: (value: number) => `$${value.toFixed(4)}`,
  }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => messages[key] ?? key,
    }),
  }
})

vi.mock('vue-router', () => ({
  useRoute: () => ({
    query: routeQuery,
  }),
}))

// AppLayoutStub renders the administrator page slot so page-loading tests can inspect
// sections independently of the surrounding application layout.
const AppLayoutStub = { template: '<div><slot /></div>' }
// UsageFiltersStub exposes label revision, label setter, and filter summary methods used by
// route hydration and background export tests, with a settings slot for column controls.
const UsageFiltersStub = defineComponent({
  props: {
    activeExportCount: {
      type: Number,
      default: 0,
    },
  },
  emits: ['change', 'refresh', 'reset', 'cleanup', 'export'],
  // setup exposes a mutable user label and revision-aware setter for route-hydration tests.
  setup(_, { expose }) {
    const userLabel = ref('')
    let userLabelRevision = 0
    // setUserLabel advances the fixture label revision before publishing the requested
    // label. This lets hydration tests simulate a later selection even when the numeric
    // user filter remains unchanged.
    const setUserLabel = (email: string) => {
      userLabelRevision += 1
      userLabel.value = email
    }
    const getFilterSummaryLabels = () =>
      userLabel.value ? [{ key: 'user_id', label: 'User', value: userLabel.value }] : []
    expose({
      getUserLabelRevision: () => userLabelRevision,
      setUserLabel,
      getFilterSummaryLabels,
    })
    return { userLabel }
  },
  template:
    '<div><span data-test="user-filter-label">{{ userLabel }}</span><span data-test="active-export-count">{{ activeExportCount }}</span><slot name="after-reset" /></div>',
})
// UsageExportDialogStub captures inherited date, filter, and chip props passed by admin UsageView.
const UsageExportDialogStub = {
  name: 'UsageExportDialog',
  props: [
    'show', // modal visibility flag
    'mode', // user or administrator mode
    'startDate', // inherited inclusive start date
    'endDate', // inherited inclusive end date
    'filters', // inherited filter object
    'filterLabels', // human-readable filter summary chips
  ],
  emits: ['close', 'tasksChanged', 'activeIdsChanged'],
  template: '<div data-test="usage-export-dialog" />',
}
// UsageTableStub accepts visible column definitions so preference tests observe the
// exact columns passed by the administrator page.
const UsageTableStub = {
  props: [
    'columns', // visible table column definitions
  ],
  emits: ['userClick'],
  template:
    '<div data-test="usage-table"><button class="user-click" @click="$emit(\'userClick\', 2)">user</button></div>',
}
// UserTokenRankingStub exposes a row-selection event so the page can exercise lazy
// mounting and ranking drill-down through the rendered button.
const UserTokenRankingStub = {
  emits: ['select-user'],
  template:
    '<div data-test="ranking"><button class="pick-user" @click="$emit(\'select-user\', 5, \'rank@test.com\')">pick</button></div>',
}
// ModelDistributionChartStub exposes the selected metric and emits changes so tests
// inspect independent model-chart display choices.
const ModelDistributionChartStub = {
  props: [
    'metric', // selected chart measurement key
  ],
  emits: ['update:metric'],
  template: `
    <div data-test="model-chart">
      <span class="metric">{{ metric }}</span>
      <button class="switch-metric" @click="$emit('update:metric', 'actual_cost')">switch</button>
    </div>
  `,
}
// GroupDistributionChartStub exposes the metric so tests compare group-chart
// selection with the independent model chart while using the same snapshot.
const GroupDistributionChartStub = {
  props: [
    'metric', // selected chart measurement key
  ],
  emits: ['update:metric'],
  template: `
    <div data-test="group-chart">
      <span class="metric">{{ metric }}</span>
      <button class="switch-metric" @click="$emit('update:metric', 'actual_cost')">switch</button>
    </div>
  `,
}
// EndpointDistributionChartStub marks the endpoint card without drawing a canvas,
// keeping page-level loader and layout tests independent of Chart.js rendering.
const EndpointDistributionChartStub = {
  template: '<div data-test="endpoint-chart" />',
}

// mountRouteFilteredUsageView renders the administrator page with controlled child
// components and the route-label search stub. Tests retain the real page loaders while
// recording query parameters and observing filter-label changes. Passing realStats mounts
// the shared summary and performance cards so their rendered observations can be checked.
const mountRouteFilteredUsageView = (realStats = false) =>
  mount(UsageView, {
    global: {
      stubs: {
        AppLayout: AppLayoutStub,
        UsageStatsCards: !realStats,
        BalanceIcon: true,
        UsageFilters: UsageFiltersStub,
        UsageTable: true,
        UsageExportDialog: UsageExportDialogStub,
        UsageCleanupDialog: true,
        UserBalanceHistoryModal: true,
        Pagination: true,
        Select: true,
        DateRangePicker: true,
        Icon: true,
        TokenUsageTrend: true,
        ModelDistributionChart: true,
        GroupDistributionChart: true,
        EndpointDistributionChart: true,
        UserTokenRanking: true,
      },
    },
  })

// createUsageSummary returns a complete filtered-summary fixture with independent
// overrides for each response. Rates are supplied by the API substitute so page tests
// verify publication and filtering instead of repeating the server's recent-window calculation.
const createUsageSummary = (
  overrides: Partial<AdminUsageStatsResponse> = {},
): AdminUsageStatsResponse => ({
  total_requests: 0,
  total_input_tokens: 0,
  total_output_tokens: 0,
  total_cache_tokens: 0,
  total_cache_creation_tokens: 0,
  total_cache_read_tokens: 0,
  total_tokens: 0,
  total_cost: 0,
  total_actual_cost: 0,
  total_provider_cost: 0,
  average_duration_ms: 0,
  average_rpm: 0,
  average_tpm: 0,
  ...overrides,
})

describe('admin UsageView 路由筛选', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    Object.keys(routeQuery).forEach((key) => delete routeQuery[key])
    list.mockReset().mockResolvedValue({ items: [], total: 0, pages: 0 })
    listExportTasks.mockReset().mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      page_size: 10,
      pages: 0,
    })
    getStats.mockReset().mockResolvedValue(createUsageSummary())
    getActiveRequests.mockReset().mockResolvedValue(9)
    getSnapshotV2.mockReset().mockResolvedValue({ trend: [], models: [], groups: [] })
    getModelStats.mockReset().mockResolvedValue({ models: [] })
    getById.mockReset()
  })

  // Clear the shared route query before restoring the clock so later page mounts cannot
  // inherit another hydration scenario's user or date filters.
  afterEach(() => {
    Object.keys(routeQuery).forEach((key) => delete routeQuery[key])
    vi.useRealTimers()
  })

  // Usage totals and recent rates arrive together, while concurrency loads separately.
  // The card must use both sources even when a snapshot contains different rates.
  it('shows recent rates from the filtered summary independently of chart snapshots', async () => {
    getStats.mockResolvedValue(createUsageSummary({ average_rpm: 12.25, average_tpm: 5400 }))
    getSnapshotV2.mockResolvedValue({ stats: { rpm: 999, tpm: 999000 }, trend: [], groups: [] })
    const wrapper = mountRouteFilteredUsageView(true)
    try {
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('—')
      await flushPromises()
      const performanceCard = wrapper.get('[data-testid="performance-metrics-card"]')
      const cards = performanceCard.element.parentElement!
      expect(cards.classList).toContain('lg:grid-cols-5')
      expect(cards.children[2]).toBe(performanceCard.element)
      expect(performanceCard.text()).toContain('admin.dashboard.performance')
      expect(performanceCard.text()).toContain('admin.dashboard.totalConcurrency')
      expect(performanceCard.get('[data-testid="performance-concurrency"]').text()).toBe('9')
      expect(performanceCard.get('[title]').attributes('title')).toBe(
        'admin.dashboard.recentPerformanceHint',
      )
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('12.25')
      expect(wrapper.get('[data-testid="performance-tpm"]').text()).toBe('5.40K')
      vi.advanceTimersByTime(120)
      await flushPromises()
      expect(getSnapshotV2).toHaveBeenCalledTimes(1)
      expect(getSnapshotV2).toHaveBeenCalledWith(
        expect.objectContaining({
          include_stats: false,
          include_trend: true,
          include_group_stats: true,
        }),
      )
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('12.25')
      getStats.mockResolvedValue(createUsageSummary({ average_rpm: 37.5, average_tpm: 765000 }))
      wrapper.findComponent(UsageFiltersStub).vm.$emit('refresh')
      await flushPromises()
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('37.5')
      expect(wrapper.get('[data-testid="performance-tpm"]').text()).toBe('765.00K')
    } finally {
      wrapper.unmount()
    }
  })

  // Two summary refreshes finish in reverse order while the rate card is visible.
  // The newest recent rates must remain displayed when an earlier request completes,
  // even if that request's transport ignores cancellation.
  it('retains the newest recent rates when summaries complete out of order', async () => {
    let finishEarlier!: (value: unknown) => void
    getStats.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finishEarlier = resolve
        }),
    )
    const wrapper = mountRouteFilteredUsageView(true)
    try {
      await flushPromises()
      getStats.mockResolvedValue(createUsageSummary({ average_rpm: 80, average_tpm: 90000 }))
      wrapper.findComponent(UsageFiltersStub).vm.$emit('refresh')
      await flushPromises()
      finishEarlier(createUsageSummary({ average_rpm: 10, average_tpm: 1000 }))
      await flushPromises()
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('80')
      expect(wrapper.get('[data-testid="performance-tpm"]').text()).toBe('90.00K')
    } finally {
      wrapper.unmount()
    }
  })

  // All selections refresh summaries. Only request predicates replace the live
  // count, including zero and false. Clearing them restores the unfiltered count.
  it.each([
    { name: 'user', filters: { user_id: 5 } },
    { name: 'API key', filters: { api_key_id: 8 } },
    { name: 'model', filters: { model: 'gpt-5' } },
    { name: 'provider', filters: { provider_id: 11 } },
    { name: 'group', filters: { group_id: 12 } },
    { name: 'team', filters: { team_id: 13 } },
    { name: 'source', filters: { request_source: 'system' } },
    { name: 'request mode', filters: { request_type: 'ws_v2' } },
    { name: 'billing mode', filters: { billing_mode: 'per_request' } },
    {
      name: 'false and zero predicates',
      filters: { stream: false, billing_type: 0, native_compaction_v2: false },
    },
    { name: 'dates', filters: { start_date: '2026-10-01', end_date: '2026-10-02' } },
    { name: 'timezone', filters: { timezone: 'Asia/Shanghai' } },
  ])('reloads recent rates for the $name filter', async ({ filters }) => {
    getStats.mockResolvedValue(createUsageSummary({ average_rpm: 12, average_tpm: 5400 }))
    const wrapper = mountRouteFilteredUsageView(true)
    try {
      await flushPromises()
      let finishSummary!: (value: unknown) => void
      const liveFilter = !('start_date' in filters || 'timezone' in filters)
      getActiveRequests.mockResolvedValue(4)
      getStats.mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            finishSummary = resolve
          }),
      )
      wrapper.findComponent(UsageFiltersStub).vm.$emit('update:modelValue', filters)
      await flushPromises()
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('—')
      expect(wrapper.get('[data-testid="performance-tpm"]').text()).toBe('—')
      expect(wrapper.get('[data-testid="performance-concurrency"]').text()).toBe(
        liveFilter ? '4' : '9',
      )
      expect(getActiveRequests).toHaveBeenCalledTimes(liveFilter ? 2 : 1)
      expect(getActiveRequests).toHaveBeenLastCalledWith(
        expect.any(AbortSignal),
        liveFilter ? filters : {},
      )
      wrapper.findComponent(UsageFiltersStub).vm.$emit('change')
      await flushPromises()
      expect(getStats).toHaveBeenLastCalledWith(
        expect.objectContaining(filters),
        expect.objectContaining({ signal: expect.any(AbortSignal) }),
      )
      finishSummary(createUsageSummary({ average_rpm: 0.25, average_tpm: 500 }))
      await flushPromises()
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('0.25')
      expect(wrapper.get('[data-testid="performance-tpm"]').text()).toBe('500')
      getActiveRequests.mockResolvedValue(9)
      wrapper.findComponent(UsageFiltersStub).vm.$emit('update:modelValue', {})
      await flushPromises()
      expect(getActiveRequests).toHaveBeenCalledTimes(liveFilter ? 3 : 1)
      expect(getActiveRequests).toHaveBeenLastCalledWith(expect.any(AbortSignal), {})
      expect(wrapper.get('[data-testid="performance-concurrency"]').text()).toBe('9')
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('—')
      wrapper.findComponent(UsageFiltersStub).vm.$emit('change')
      await flushPromises()
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('12')
    } finally {
      wrapper.unmount()
    }
  })

  // A route-selected user owns the first sample. Changing page size or jumping
  // to another page reloads the table without replacing that sample or its timer.
  it('keeps the live user filter across page and page-size changes', async () => {
    routeQuery.user_id = '42'
    list.mockResolvedValue({ items: [], total: 1000 })
    const wrapper = mountRouteFilteredUsageView(true)
    try {
      await flushPromises()
      expect(getActiveRequests).toHaveBeenCalledTimes(1)
      expect(getActiveRequests).toHaveBeenCalledWith(expect.any(AbortSignal), { user_id: 42 })
      const pagination = wrapper.getComponent(Pagination)
      pagination.vm.$emit('update:pageSize', 100)
      await flushPromises()
      pagination.vm.$emit('update:page', 3)
      await flushPromises()
      expect(list).toHaveBeenLastCalledWith(
        expect.objectContaining({ user_id: 42, page: 3, page_size: 100 }),
        expect.anything(),
      )
      expect(getActiveRequests).toHaveBeenCalledTimes(1)
      await vi.advanceTimersByTimeAsync(5_000)
      expect(getActiveRequests).toHaveBeenCalledTimes(2)
      expect(getActiveRequests).toHaveBeenLastCalledWith(expect.any(AbortSignal), { user_id: 42 })
    } finally {
      wrapper.unmount()
    }
  })

  // Refreshing one selection can fail without discarding its successful averages.
  // A changed provider clears that observation, and old responses cannot refill it
  // before the change event or after the new selection fails.
  it('keeps changed scopes empty and retains same-scope averages on refresh failure', async () => {
    getStats.mockResolvedValue(createUsageSummary({ average_rpm: 4, average_tpm: 800 }))
    const logError = vi.spyOn(console, 'error').mockImplementation(() => {})
    const wrapper = mountRouteFilteredUsageView(true)
    try {
      await flushPromises()
      getStats.mockRejectedValueOnce(new Error('same selection temporarily unavailable'))
      wrapper.findComponent(UsageFiltersStub).vm.$emit('refresh')
      await flushPromises()
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('4')
      expect(wrapper.get('[data-testid="performance-tpm"]').text()).toBe('800')
      let finishEarlier!: (value: unknown) => void
      let finishBeforeChange!: (value: unknown) => void
      getStats.mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            finishEarlier = resolve
          }),
      )
      wrapper.findComponent(UsageFiltersStub).vm.$emit('refresh')
      await flushPromises()
      getStats.mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            finishBeforeChange = resolve
          }),
      )
      wrapper.findComponent(UsageFiltersStub).vm.$emit('refresh')
      await flushPromises()
      wrapper.findComponent(UsageFiltersStub).vm.$emit('update:modelValue', { provider_id: 9 })
      await flushPromises()
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('—')
      finishBeforeChange(createUsageSummary({ average_rpm: 88, average_tpm: 88000 }))
      await flushPromises()
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('—')
      getStats.mockRejectedValueOnce(new Error('changed selection unavailable'))
      wrapper.findComponent(UsageFiltersStub).vm.$emit('change')
      await flushPromises()
      expect(logError).toHaveBeenCalledWith('Failed to load usage statistics:', expect.any(Error))
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('—')
      finishEarlier(createUsageSummary({ average_rpm: 99, average_tpm: 99000 }))
      await flushPromises()
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('—')
      expect(wrapper.get('[data-testid="performance-tpm"]').text()).toBe('—')
      getStats.mockResolvedValue(createUsageSummary({ average_rpm: 7, average_tpm: 700 }))
      wrapper.findComponent(UsageFiltersStub).vm.$emit('refresh')
      await flushPromises()
      expect(getStats).toHaveBeenLastCalledWith(
        expect.objectContaining({ provider_id: 9, nocache: 1 }),
        expect.any(Object),
      )
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('7')
    } finally {
      wrapper.unmount()
      logError.mockRestore()
    }
  })

  // Request-ID searches keep retained-history totals and recent-minute rates.
  // A request outside that minute displays zero, while hidden charts do not
  // supply unrelated dashboard measurements.
  it('shows recent zero traffic for a date-free request-ID search', async () => {
    getStats.mockResolvedValue(createUsageSummary({ average_rpm: 4, average_tpm: 800 }))
    const wrapper = mountRouteFilteredUsageView(true)
    try {
      vi.advanceTimersByTime(120)
      await flushPromises()
      getSnapshotV2.mockClear()
      getStats.mockResolvedValue(createUsageSummary({ average_rpm: 0, average_tpm: 0 }))
      wrapper.findComponent(UsageFiltersStub).vm.$emit('update:modelValue', {
        request_id: 'req-123',
        start_date: '2026-10-01',
        end_date: '2026-10-02',
      })
      wrapper.findComponent(UsageFiltersStub).vm.$emit('change')
      await flushPromises()
      expect(getStats).toHaveBeenLastCalledWith(
        expect.objectContaining({
          request_id: 'req-123',
          start_date: undefined,
          end_date: undefined,
        }),
        expect.any(Object),
      )
      expect(getSnapshotV2).not.toHaveBeenCalled()
      expect(getActiveRequests).toHaveBeenLastCalledWith(expect.any(AbortSignal), {
        request_id: 'req-123',
      })
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('0')
      expect(wrapper.get('[data-testid="performance-tpm"]').text()).toBe('0')
    } finally {
      wrapper.unmount()
    }
  })

  // Compatible API responses can contain small fractional rate measurements.
  // Significant digits keep those observations distinct from measured zero while
  // both metrics retain compact notation at larger scales.
  it('distinguishes zero traffic from small positive recent rates', async () => {
    getStats.mockResolvedValue(createUsageSummary({ average_rpm: 0.00000123, average_tpm: 0.125 }))
    const wrapper = mountRouteFilteredUsageView(true)
    try {
      await flushPromises()
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('0.00000123')
      expect(wrapper.get('[data-testid="performance-tpm"]').text()).toBe('0.125')
      getStats.mockResolvedValue(createUsageSummary({ average_rpm: 0, average_tpm: 0 }))
      wrapper.findComponent(UsageFiltersStub).vm.$emit('refresh')
      await flushPromises()
      expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('0')
      expect(wrapper.get('[data-testid="performance-tpm"]').text()).toBe('0')
    } finally {
      wrapper.unmount()
    }
  })

  // Navigation can remove the page before its deferred snapshot begins.
  // Teardown must cancel that timer so no chart request starts after the page has left.
  it('cancels the initial snapshot when the usage page is unmounted', async () => {
    const wrapper = mountRouteFilteredUsageView()
    wrapper.unmount()
    vi.advanceTimersByTime(120)
    await flushPromises()
    expect(getSnapshotV2).not.toHaveBeenCalled()
  })

  it.each([
    ['desktop', 'click'],
    ['desktop', 'keyup.enter'],
    ['mobile', 'submit'],
  ])('jumps to requested pages with 50 rows using %s %s', async (layout, event) => {
    list.mockImplementation(async ({ page, page_size, exact_total }) => ({
      items: [],
      total: exact_total ? 1000 : Math.min(1000, page * page_size + 1),
    }))
    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: true,
          UsageExportProgress: true,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: true,
          GroupDistributionChart: true,
          EndpointDistributionChart: true,
          UserTokenRanking: true,
        },
      },
    })
    try {
      vi.advanceTimersByTime(120)
      await flushPromises()
      const pagination = wrapper.getComponent(Pagination)
      pagination.getComponent({ name: 'Select' }).vm.$emit('update:modelValue', 50)
      await flushPromises()

      for (const [input, expectedPage] of [
        ['9', 9],
        ['17', 17],
        ['3', 3],
        ['999', 20],
      ] as const) {
        const controls = pagination.get(`.pagination-${layout}`)
        await controls.get('input').setValue(input)
        const target =
          event === 'click'
            ? controls.get('.pagination-jump-button')
            : event === 'submit'
              ? controls.get('form')
              : controls.get('input')
        await target.trigger(event)
        await flushPromises()

        expect(list).toHaveBeenLastCalledWith(
          expect.objectContaining({
            page: expectedPage,
            page_size: 50,
          }),
          expect.anything(),
        )
        expect(pagination.props('page')).toBe(expectedPage)
        expect(pagination.props('total')).toBe(1000)
      }
      expect(list.mock.calls.every(([params]) => params.exact_total === true)).toBe(true)
    } finally {
      wrapper.unmount()
    }
  })

  it.each([0, 23])(
    'defaults to today at local hour %i for the picker and data requests',
    async (hour) => {
      vi.setSystemTime(new Date(2026, 9, 17, hour, 5))
      const wrapper = mountRouteFilteredUsageView()
      vi.advanceTimersByTime(120)
      await flushPromises()

      expect(wrapper.findComponent({ name: 'DateRangePicker' }).props()).toMatchObject({
        startDate: '2026-10-17',
        endDate: '2026-10-17',
      })
      const range = { start_date: '2026-10-17', end_date: '2026-10-17' }
      expect(list).toHaveBeenCalledWith(expect.objectContaining(range), expect.anything())
      expect(getStats).toHaveBeenCalledWith(expect.objectContaining(range), expect.anything())
      expect(getSnapshotV2).toHaveBeenCalledWith(
        expect.objectContaining({ ...range, granularity: 'hour' }),
      )
      wrapper.unmount()
    },
  )

  it('uses explicit route dates instead of today', async () => {
    vi.setSystemTime(new Date(2026, 9, 17, 12))
    routeQuery.start_date = '2026-10-01'
    routeQuery.end_date = '2026-10-07'
    const wrapper = mountRouteFilteredUsageView()
    vi.advanceTimersByTime(120)
    await flushPromises()

    expect(wrapper.findComponent({ name: 'DateRangePicker' }).props()).toMatchObject({
      startDate: '2026-10-01',
      endDate: '2026-10-07',
    })
    const range = { start_date: '2026-10-01', end_date: '2026-10-07' }
    expect(list).toHaveBeenCalledWith(expect.objectContaining(range), expect.anything())
    expect(getStats).toHaveBeenCalledWith(expect.objectContaining(range), expect.anything())
    expect(getSnapshotV2).toHaveBeenCalledWith(
      expect.objectContaining({ ...range, granularity: 'day' }),
    )
    wrapper.unmount()
  })

  it('resets the date range to the current local day after midnight', async () => {
    vi.setSystemTime(new Date(2026, 9, 17, 23, 55))
    const wrapper = mountRouteFilteredUsageView()
    vi.advanceTimersByTime(120)
    await flushPromises()
    vi.setSystemTime(new Date(2026, 9, 18, 0, 5))
    wrapper.findComponent(UsageFiltersStub).vm.$emit('reset')
    await flushPromises()

    expect(wrapper.findComponent({ name: 'DateRangePicker' }).props()).toMatchObject({
      startDate: '2026-10-18',
      endDate: '2026-10-18',
    })
    expect(list).toHaveBeenLastCalledWith(
      expect.objectContaining({
        start_date: '2026-10-18',
        end_date: '2026-10-18',
      }),
      expect.anything(),
    )
    wrapper.unmount()
  })

  it('端点图按需加载，切换时取消旧请求且复用已加载结果', async () => {
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()
    expect(getStats).toHaveBeenCalledTimes(1)
    expect(getStats.mock.calls[0][0].endpoint_source).toBe('inbound')
    const chart = wrapper.findComponent({ name: 'EndpointDistributionChart' })
    chart.vm.$emit('update:source', 'upstream')
    await flushPromises()
    expect(getStats.mock.calls[1][0].endpoint_source).toBe('upstream')
    let resolvePath!: (value: any) => void
    getStats.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolvePath = resolve
        }),
    )
    chart.vm.$emit('update:source', 'path')
    await flushPromises()
    expect(getStats.mock.calls[2][0].endpoint_source).toBe('path')
    const signal = getStats.mock.calls[2][1].signal as AbortSignal
    chart.vm.$emit('update:source', 'upstream')
    await flushPromises()
    expect(signal.aborted).toBe(true)
    expect(getStats).toHaveBeenCalledTimes(3)
    resolvePath({ endpoint_paths: [{ endpoint: 'stale', requests: 999 }] })
    await flushPromises()
    expect(chart.props('endpointPathStats')).toEqual([])
    wrapper.unmount()
  })

  // Filters change while a raw endpoint chart is selected. The test protects independent
  // summary and raw-source loading and canceling the obsolete endpoint request during the
  // refresh.
  it('筛选变更后重新加载当前端点图，摘要独立更新', async () => {
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()
    const chart = wrapper.findComponent({ name: 'EndpointDistributionChart' })
    chart.vm.$emit('update:source', 'upstream')
    await flushPromises()
    getStats.mockClear()
    getStats.mockImplementation((params) =>
      params.endpoint_source === 'upstream'
        ? new Promise(() => {})
        : Promise.resolve({ total_requests: 17, endpoints: [] }),
    )
    wrapper.findComponent(UsageFiltersStub).vm.$emit('change')
    await flushPromises()
    expect(getStats.mock.calls.map((call) => call[0].endpoint_source)).toEqual([
      'upstream',
      'inbound',
    ])
    expect(wrapper.findComponent({ name: 'UsageStatsCards' }).props('stats').total_requests).toBe(
      17,
    )
    expect(chart.props('loading')).toBe(true)
    const rawCall = getStats.mock.calls.find((call) => call[0].endpoint_source === 'upstream')!
    wrapper.unmount()
    expect(rawCall[1].signal.aborted).toBe(true)
  })

  // Emitting export from UsageFilters snapshots human-readable filter labels from the
  // filter bar before opening UsageExportDialog. The dialog receives administrator mode,
  // current page dates, and the active user filter payload.
  it('opens UsageExportDialog in admin mode with inherited dates and resolved filter chips', async () => {
    routeQuery.user_id = '42'
    getById.mockResolvedValue({ id: 42, email: 'route-user@test.com' })

    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()

    const dialog = wrapper.findComponent(UsageExportDialogStub)
    expect(dialog.props('show')).toBe(false)

    wrapper.findComponent(UsageFiltersStub).vm.$emit('export')
    await flushPromises()

    expect(dialog.props('show')).toBe(true)
    expect(dialog.props('mode')).toBe('admin')
    expect(dialog.props('filters')).toMatchObject({ user_id: 42 })
    expect(dialog.props('filterLabels')).toEqual([
      { key: 'user_id', label: 'User', value: 'route-user@test.com' },
    ])
    wrapper.unmount()
  })

  // Mounting the admin Usage view with an active running export populates UsageFilters'
  // activeExportCount badge immediately. Emitting tasksChanged from UsageExportDialog
  // updates the forwarded badge count in sync.
  it('forwards active background export counts to UsageFilters', async () => {
    listExportTasks.mockResolvedValueOnce({
      items: [{ id: 88, status: 'running' }],
      total: 1,
      page: 1,
      page_size: 10,
      pages: 1,
    })

    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()

    expect(wrapper.find('[data-test="active-export-count"]').text()).toBe('1')

    wrapper.findComponent(UsageExportDialogStub).vm.$emit('tasksChanged', 0)
    await flushPromises()
    expect(wrapper.find('[data-test="active-export-count"]').text()).toBe('0')
    wrapper.unmount()
  })

  // The route supplies a user identifier before the usage page mounts. The test protects
  // using that predicate in list queries and resolving the corresponding readable filter
  // label.
  it('应用 user_id 请求筛选时回显路由用户', async () => {
    routeQuery.user_id = '42'
    getById.mockResolvedValue({ id: 42, email: 'route-user@test.com' })

    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()

    expect(getById).toHaveBeenCalledWith(42, true)
    expect(list).toHaveBeenCalledWith(expect.objectContaining({ user_id: 42 }), expect.anything())
    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('route-user@test.com')
  })

  // The selected user changes before route-label retrieval completes. The test protects
  // retaining the newer user label when the earlier user response eventually arrives
  // successfully.
  it('user_id 已变化时忽略过期的路由用户标签', async () => {
    routeQuery.user_id = '42'
    let resolveLookup!: (user: {
      id: number // record numeric identifier
      email: string // user email display text
    }) => void
    getById.mockReturnValue(
      new Promise((resolve) => {
        resolveLookup = resolve
      }),
    )

    const wrapper = mountRouteFilteredUsageView()
    await wrapper.vm.$nextTick()
    ;(wrapper.vm as any).filters.user_id = 84
    ;(wrapper.findComponent(UsageFiltersStub).vm as any).setUserLabel('current-user@test.com')

    resolveLookup({ id: 42, email: 'stale-user@test.com' })
    await flushPromises()

    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('current-user@test.com')
  })

  // The same user is selected again after route-label retrieval starts. The test protects
  // the newer selected label from a delayed successful hydration response.
  it('路由用户查询成功时不覆盖之后选定的标签', async () => {
    routeQuery.user_id = '42'
    let resolveLookup!: (user: {
      id: number // record numeric identifier
      email: string // user email display text
    }) => void
    getById.mockReturnValue(
      new Promise((resolve) => {
        resolveLookup = resolve
      }),
    )

    const wrapper = mountRouteFilteredUsageView()
    await wrapper.vm.$nextTick()
    ;(wrapper.findComponent(UsageFiltersStub).vm as any).setUserLabel('picked@test.com')

    resolveLookup({ id: 42, email: 'route-user@test.com' })
    await flushPromises()

    expect((wrapper.vm as any).filters.user_id).toBe(42)
    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('picked@test.com')
  })

  // The same user is selected again after route-label retrieval starts and that lookup
  // fails. The test protects the selected label from replacement with numeric identity.
  it('路由用户查询失败时不覆盖之后选定的标签', async () => {
    routeQuery.user_id = '42'
    let rejectLookup!: (error: Error) => void
    getById.mockReturnValue(
      new Promise((_, reject) => {
        rejectLookup = reject
      }),
    )

    const wrapper = mountRouteFilteredUsageView()
    await wrapper.vm.$nextTick()
    ;(wrapper.findComponent(UsageFiltersStub).vm as any).setUserLabel('picked@test.com')

    rejectLookup(new Error('lookup failed'))
    await flushPromises()

    expect((wrapper.vm as any).filters.user_id).toBe(42)
    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('picked@test.com')
  })

  // Route-label retrieval fails while its user selection remains current. The test protects
  // keeping the user predicate and displaying the numeric identifier as the readable
  // fallback.
  it('路由用户查询失败时回显用户 ID', async () => {
    routeQuery.user_id = '42'
    getById.mockRejectedValue(new Error('lookup failed'))

    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()

    expect(list).toHaveBeenCalledWith(expect.objectContaining({ user_id: 42 }), expect.anything())
    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('42')
  })
})

describe('admin UsageView distribution metric toggles', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    list.mockReset()
    getStats.mockReset()
    getSnapshotV2.mockReset()
    getById.mockReset()
    getModelStats.mockReset()

    list.mockResolvedValue({
      items: [],
      total: 0,
      pages: 0,
    })
    getStats.mockResolvedValue({
      total_requests: 0,
      total_input_tokens: 0,
      total_output_tokens: 0,
      total_cache_tokens: 0,
      total_tokens: 0,
      total_cost: 0,
      total_actual_cost: 0,
      average_duration_ms: 0,
    })
    getSnapshotV2.mockResolvedValue({
      trend: [],
      models: [],
      groups: [],
    })
    getModelStats.mockResolvedValue({ models: [] })
  })

  // Restore the real clock after each fake-timer scenario so later cases do not inherit
  // its pending debounce or refresh schedule.
  afterEach(() => {
    vi.useRealTimers()
  })

  // A model-statistics refresh remains pending after earlier rows were displayed. The test
  // protects retaining those rows during refresh and replacing them when the new response
  // arrives.
  it('keeps previous model stats visible during refresh until new data arrives', async () => {
    // The initial response supplies model A before the delayed refresh begins.
    getModelStats.mockResolvedValueOnce({ models: [{ model: 'A', total_tokens: 10 }] })

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: true,
          UsageExportDialog: UsageExportDialogStub,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          AuditLogModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: ModelDistributionChartStub,
          GroupDistributionChart: GroupDistributionChartStub,
          EndpointDistributionChart: true,
          UserTokenRanking: true,
        },
      },
    })
    vi.advanceTimersByTime(120)
    await flushPromises()
    expect((wrapper.vm as any).requestedModelStats).toEqual([{ model: 'A', total_tokens: 10 }])

    // resolveSecond supplies the replaceable resolver for a pending model-statistics
    // refresh.
    let resolveSecond: (v: any) => void = () => {}
    getModelStats.mockReturnValueOnce(
      new Promise((res) => {
        resolveSecond = res
      }),
    )
    ;(wrapper.vm as any).refreshData()
    await flushPromises()
    expect((wrapper.vm as any).requestedModelStats).toEqual([{ model: 'A', total_tokens: 10 }])

    // The completed refresh replaces the displayed model with B.
    resolveSecond({ models: [{ model: 'B', total_tokens: 20 }] })
    await flushPromises()
    expect((wrapper.vm as any).requestedModelStats).toEqual([{ model: 'B', total_tokens: 20 }])
  })

  // The usage page renders both filters and a records table. The test protects separate
  // card sections so the filter container does not also own the table.
  it('renders filters and the usage table in separate sections', async () => {
    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: UsageTableStub,
          UsageExportDialog: UsageExportDialogStub,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: true,
          GroupDistributionChart: true,
          EndpointDistributionChart: true,
          UserTokenRanking: true,
        },
      },
    })
    vi.advanceTimersByTime(120)
    await flushPromises()

    const filtersCard = wrapper.get('[data-testid="admin-usage-filters-card"]')
    const tableSection = wrapper.get('[data-testid="admin-usage-table-section"]')
    expect(filtersCard.classes()).toContain('card')
    expect(filtersCard.find('[data-test="usage-table"]').exists()).toBe(false)
    expect(tableSection.find('[data-test="usage-table"]').exists()).toBe(true)
  })

  // Model and group charts change their display metric independently. The test protects
  // their separate selections and reuse of existing snapshot data
  // without another fetch.
  it('keeps model and group metric toggles independent without refetching chart data', async () => {
    vi.setSystemTime(new Date(2026, 11, 3, 19, 30, 0))

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: true,
          UsageExportDialog: UsageExportDialogStub,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: ModelDistributionChartStub,
          GroupDistributionChart: GroupDistributionChartStub,
          EndpointDistributionChart: EndpointDistributionChartStub,
          UserTokenRanking: true,
        },
      },
    })

    vi.advanceTimersByTime(120)
    await flushPromises()

    expect(getSnapshotV2).toHaveBeenCalledTimes(1)
    const now = new Date()
    expect(getSnapshotV2).toHaveBeenCalledWith(
      expect.objectContaining({
        start_date: formatLocalDate(now),
        end_date: formatLocalDate(now),
        granularity: 'hour',
      }),
    )

    const modelChart = wrapper.find('[data-test="model-chart"]')
    const groupChart = wrapper.find('[data-test="group-chart"]')

    expect(modelChart.find('.metric').text()).toBe('tokens')
    expect(groupChart.find('.metric').text()).toBe('tokens')

    await modelChart.find('.switch-metric').trigger('click')
    await flushPromises()

    expect(modelChart.find('.metric').text()).toBe('actual_cost')
    expect(groupChart.find('.metric').text()).toBe('tokens')
    expect(getSnapshotV2).toHaveBeenCalledTimes(1)

    await groupChart.find('.switch-metric').trigger('click')
    await flushPromises()

    expect(modelChart.find('.metric').text()).toBe('actual_cost')
    expect(groupChart.find('.metric').text()).toBe('actual_cost')
    expect(getSnapshotV2).toHaveBeenCalledTimes(1)
  })
})

describe('admin UsageView request ID column visibility', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.mocked(localStorage.getItem).mockReset().mockReturnValue(null)
    vi.mocked(localStorage.setItem).mockReset()
    list.mockReset().mockResolvedValue({ items: [], total: 0, pages: 0 })
    listExportTasks.mockReset().mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      page_size: 10,
      pages: 0,
    })
    getStats.mockReset().mockResolvedValue({
      total_requests: 0,
      total_input_tokens: 0,
      total_output_tokens: 0,
      total_cache_tokens: 0,
      total_tokens: 0,
      total_cost: 0,
      total_actual_cost: 0,
      average_duration_ms: 0,
    })
    getSnapshotV2.mockReset().mockResolvedValue({ trend: [], models: [], groups: [] })
    getModelStats.mockReset().mockResolvedValue({ models: [] })
  })

  // Restore the real clock after each fake-timer scenario so later cases do not inherit
  // its pending debounce or refresh schedule.
  afterEach(() => {
    vi.useRealTimers()
  })

  // mountColumnView renders administrator usage with the column-aware table stub. Storage
  // substitutes and the real settings actions remain active so tests can compare visible
  // definitions across preference changes.
  const mountColumnView = () =>
    mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: UsageTableStub,
          UsageExportDialog: UsageExportDialogStub,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          AuditLogModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: true,
          GroupDistributionChart: true,
          EndpointDistributionChart: true,
          UserTokenRanking: true,
        },
      },
    })

  // Old column preferences precede a metric column and then explicitly hide it. The test
  // protects its default placement, unsortable status, and retaining the hidden choice
  // after remount.
  it.each([
    { key: 'tps', label: 'TPS', after: 'latency' },
    { key: 'cache_rate', label: 'Cache rate', after: 'tokens' },
  ])('$label 默认可见且隐藏后重新挂载仍隐藏', async ({ key, label, after }) => {
    const saved = new Map([['usage-hidden-columns', JSON.stringify(['ip_address'])]])
    vi.mocked(localStorage.getItem).mockImplementation((key) => saved.get(key) ?? null)
    vi.mocked(localStorage.setItem).mockImplementation((key, value) => {
      saved.set(key, value)
    })
    const wrapper = mountColumnView()
    await flushPromises()
    const columns = wrapper.findComponent(UsageTableStub).props('columns') as Array<{
      key: string // table column identifier
      sortable?: boolean // server sorting availability flag
    }>
    expect(columns.findIndex((column) => column.key === key)).toBe(
      columns.findIndex((column) => column.key === after) + 1,
    )
    if (key === 'cache_rate') {
      expect(columns.findIndex((column) => column.key === 'cost')).toBe(
        columns.findIndex((column) => column.key === key) + 1,
      )
    }
    expect(columns.find((column) => column.key === key)?.sortable).toBe(false)
    await wrapper.get('button[title="admin.users.columnSettings"]').trigger('click')
    await wrapper
      .findAll('button')
      .find((button) => button.text() === label)!
      .trigger('click')
    expect(JSON.parse(saved.get('usage-hidden-columns')!)).toContain(key)
    wrapper.unmount()
    const restored = mountColumnView()
    await flushPromises()
    expect(
      restored
        .findComponent(UsageTableStub)
        .props('columns')
        .map(
          (column: {
            key: string // table column identifier
          }) => column.key,
        ),
    ).not.toContain(key)
    restored.unmount()
  })

  // The request-ID column is visible by default and then hidden through settings. The test
  // protects removing it from the table and persisting that explicit preference.
  it('shows request ID by default and persists an explicit hide', async () => {
    const wrapper = mountColumnView()
    await wrapper.vm.$nextTick()

    const usageTable = wrapper.findComponent(UsageTableStub)
    expect(usageTable.props('columns')).toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'request_id' })]),
    )

    await wrapper.get('button[title="admin.users.columnSettings"]').trigger('click')
    const requestIdToggle = wrapper
      .findAll('button')
      .find((button) => button.text() === 'Request ID')
    expect(requestIdToggle).toBeDefined()
    await requestIdToggle!.trigger('click')

    expect(usageTable.props('columns')).not.toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'request_id', label: 'Request ID' })]),
    )
    expect(localStorage.setItem).toHaveBeenCalledWith(
      'usage-hidden-columns-version',
      'upstream-request-id-hidden-by-default',
    )
  })

  // The upstream-ID column starts hidden and is enabled through settings. The test protects
  // its default omission and adding its definition to the visible table columns.
  it('keeps upstream ID hidden by default and allows enabling it from column settings', async () => {
    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: UsageTableStub,
          UsageExportDialog: UsageExportDialogStub,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          AuditLogModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: true,
          GroupDistributionChart: true,
          EndpointDistributionChart: true,
          UserTokenRanking: true,
        },
      },
    })
    await wrapper.vm.$nextTick()

    const usageTable = wrapper.findComponent(UsageTableStub)
    expect(usageTable.props('columns')).not.toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'upstream_request_id' })]),
    )

    await wrapper.get('button[title="admin.users.columnSettings"]').trigger('click')
    const upstreamToggle = wrapper
      .findAll('button')
      .find((button) => button.text() === 'Upstream ID')
    expect(upstreamToggle).toBeDefined()
    await upstreamToggle!.trigger('click')

    expect(usageTable.props('columns')).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ key: 'upstream_request_id', label: 'Upstream ID' }),
      ]),
    )
  })

  // An old preference contains user-selected hidden columns before migration. The test
  // protects retaining those choices while adding the upstream-ID default and writing the
  // updated preference.
  it('migrates an old preference without replacing existing hidden columns', async () => {
    vi.mocked(localStorage.getItem).mockImplementation((key: string) => {
      if (key === 'usage-hidden-columns') return JSON.stringify(['ip_address'])
      return null
    })

    const wrapper = mountColumnView()
    await wrapper.vm.$nextTick()
    const columns = wrapper.findComponent(UsageTableStub).props('columns') as Array<{
      key: string // table column identifier
    }>

    expect(columns).not.toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'ip_address' })]),
    )
    expect(columns).toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'request_id' })]),
    )
    expect(localStorage.setItem).toHaveBeenCalledWith(
      'usage-hidden-columns',
      expect.stringContaining('request_id'),
    )
  })

  // The earlier request-ID preference version is stored with request ID enabled.
  // The test protects that saved visible choice when the usage table mounts again.
  it('respects an enabled request ID after the migration version is stored', async () => {
    vi.mocked(localStorage.getItem).mockImplementation((key: string) => {
      if (key === 'usage-hidden-columns') return JSON.stringify(['ip_address'])
      if (key === 'usage-hidden-columns-version') return 'request-id-hidden-by-default'
      return null
    })

    const wrapper = mountColumnView()
    await wrapper.vm.$nextTick()

    expect(wrapper.findComponent(UsageTableStub).props('columns')).toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'request_id' })]),
    )
  })
})

describe('admin UsageView handleUserClick', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    list.mockReset()
    getStats.mockReset()
    getSnapshotV2.mockReset()
    getById.mockReset()

    list.mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStats.mockResolvedValue({
      total_requests: 0,
      total_input_tokens: 0,
      total_output_tokens: 0,
      total_cache_tokens: 0,
      total_tokens: 0,
      total_cost: 0,
      total_actual_cost: 0,
      average_duration_ms: 0,
    })
    getSnapshotV2.mockResolvedValue({ trend: [], models: [], groups: [] })
  })

  // Restore the real clock after each fake-timer scenario so later cases do not inherit
  // its pending debounce or refresh schedule.
  afterEach(() => {
    vi.useRealTimers()
  })

  // A usage row refers to a user who may have been deleted. The test protects requesting
  // the user with include_deleted when the row emits its navigation event.
  it('opens user via include_deleted when clicking a usage row user', async () => {
    getById.mockResolvedValue({ id: 2, email: 'd@test.com', deleted_at: '2026-05-28T00:00:00Z' })

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: UsageTableStub,
          UsageExportDialog: UsageExportDialogStub,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          AuditLogModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: true,
          GroupDistributionChart: true,
          EndpointDistributionChart: true,
          UserTokenRanking: true,
        },
      },
    })

    vi.advanceTimersByTime(120)
    await flushPromises()

    await wrapper.find('[data-test="usage-table"] .user-click').trigger('click')
    await flushPromises()

    expect(getById).toHaveBeenCalledWith(2, true)
  })
})

describe('admin UsageView errors tab filter forwarding', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    list.mockReset()
    getStats.mockReset()
    getSnapshotV2.mockReset()
    getModelStats.mockReset()
    listErrorLogs.mockReset()

    list.mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStats.mockResolvedValue({
      total_requests: 0,
      total_input_tokens: 0,
      total_output_tokens: 0,
      total_cache_tokens: 0,
      total_tokens: 0,
      total_cost: 0,
      total_actual_cost: 0,
      average_duration_ms: 0,
    })
    getSnapshotV2.mockResolvedValue({ trend: [], models: [], groups: [] })
    getModelStats.mockResolvedValue({ models: [] })
    listErrorLogs.mockResolvedValue({ items: [], total: 0, pages: 0 })
  })

  // Restore the real clock after each fake-timer scenario so later cases do not inherit
  // its pending debounce or refresh schedule.
  afterEach(() => {
    vi.useRealTimers()
  })

  // An administrator arrives with a saved size from another table that allows more rows.
  // Error queries must use an available option within the Ops limit and retain standard choices.
  it.each([
    { savedSize: 30, expectedSize: 30 },
    { savedSize: 1000, expectedSize: 200 },
  ])(
    'restores saved error page size $savedSize within available Ops choices',
    async ({ savedSize, expectedSize }) => {
      window.__APP_CONFIG__ = { table_page_size_options: [200, 1000] } as any
      const storage = vi
        .spyOn(window.localStorage, 'getItem')
        .mockImplementation((key) => (key === 'table-page-size' ? String(savedSize) : null))
      try {
        const wrapper = mountRouteFilteredUsageView()
        vi.advanceTimersByTime(120)
        await flushPromises()
        await wrapper.findAll('[data-testid="usage-detail-tab"]')[1].trigger('click')
        await flushPromises()
        expect(listErrorLogs).toHaveBeenLastCalledWith(
          expect.objectContaining({ page: 1, page_size: expectedSize }),
        )
        expect(wrapper.findComponent({ name: 'OpsErrorLogTable' }).props('pageSize')).toBe(
          expectedSize,
        )
        wrapper.unmount()
      } finally {
        storage.mockRestore()
        delete window.__APP_CONFIG__
      }
    },
  )

  // Calendar and rolling shortcuts remain ordered beside the date control. Custom
  // minute ranges reach usage, chart, and error requests with matching endpoints.
  it('preserves a minute range in usage, charts and error requests', async () => {
    const wrapper = mountRouteFilteredUsageView()
    vi.advanceTimersByTime(120)
    await flushPromises()
    const picker = wrapper.findComponent({ name: 'DateRangePicker' })
    expect(picker.props()).toMatchObject({
      enableTime: true,
      quickPresets: ['today', 'yesterday', 'last24Hours'],
    })
    const range = {
      startDate: '2026-10-19T12:20:00.000Z',
      endDate: '2026-10-19T13:40:00.000Z',
      preset: null,
    }
    picker.vm.$emit('change', range)
    await flushPromises()
    const requestRange = { start_date: range.startDate, end_date: range.endDate }
    expect(list).toHaveBeenLastCalledWith(expect.objectContaining(requestRange), expect.anything())
    expect(getStats).toHaveBeenCalledWith(expect.objectContaining(requestRange), expect.anything())
    expect(getSnapshotV2).toHaveBeenCalledWith(
      expect.objectContaining({ ...requestRange, granularity: 'hour' }),
    )
    await wrapper.findAll('[data-testid="usage-detail-tab"]')[1].trigger('click')
    await flushPromises()
    expect(listErrorLogs).toHaveBeenLastCalledWith(
      expect.objectContaining({ start_time: range.startDate, end_time: range.endDate }),
    )
    wrapper.unmount()
  })

  it('forwards model/provider_id/group_id to listErrorLogs on the errors tab', async () => {
    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: true,
          UsageExportDialog: UsageExportDialogStub,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          AuditLogModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: true,
          GroupDistributionChart: true,
          EndpointDistributionChart: true,
          UserTokenRanking: true,
          OpsErrorLogTable: true,
          OpsErrorDetailModal: true,
        },
      },
    })
    vi.advanceTimersByTime(120)
    await flushPromises()

    // Set the model, provider, group, client status, and upstream status filters
    // before opening the error tab.
    const vm = wrapper.vm as any
    vm.filters.model = 'gpt-5.3-codex'
    vm.filters.provider_id = 7
    vm.filters.group_id = 3
    vm.filters.status_code = 502
    vm.filters.upstream_status_code = 429
    await flushPromises()

    // Opening the second tab triggers its error loader using the current shared filter values.
    const tabs = wrapper.findAll('[data-testid="usage-detail-tab"]')
    await tabs[1].trigger('click')
    await flushPromises()

    expect(listErrorLogs).toHaveBeenCalledWith(
      expect.objectContaining({
        view: 'all',
        model: 'gpt-5.3-codex',
        provider_id: 7,
        group_id: 3,
        status_codes: '502',
        upstream_status_codes: '429',
      }),
    )
    expect(vm.errVisibleColumnKeys).toContain('status')
    expect(vm.errVisibleColumnKeys).toContain('upstream_status')
  })
})

describe('admin UsageView ranking tab', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    list.mockReset()
    getStats.mockReset()
    getSnapshotV2.mockReset()
    getModelStats.mockReset()

    list.mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStats.mockResolvedValue({
      total_requests: 0,
      total_input_tokens: 0,
      total_output_tokens: 0,
      total_cache_tokens: 0,
      total_tokens: 0,
      total_cost: 0,
      total_actual_cost: 0,
      average_duration_ms: 0,
    })
    getSnapshotV2.mockResolvedValue({ trend: [], models: [], groups: [] })
    getModelStats.mockResolvedValue({ models: [] })
  })

  // Restore the real clock after each fake-timer scenario so later cases do not inherit
  // its pending debounce or refresh schedule.
  afterEach(() => {
    vi.useRealTimers()
  })

  // The ranking tab is unopened until the user selects it. The test protects lazy mounting
  // and row drill-down updating user filters before returning to usage records.
  it('mounts ranking lazily and drill-down sets user filter then jumps back to usage tab', async () => {
    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: true,
          UsageExportDialog: UsageExportDialogStub,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: true,
          GroupDistributionChart: true,
          EndpointDistributionChart: true,
          UserTokenRanking: UserTokenRankingStub,
          OpsErrorLogTable: true,
          OpsErrorDetailModal: true,
        },
      },
    })
    vi.advanceTimersByTime(120)
    await flushPromises()

    // The ranking component stays unmounted before the ranking tab is selected.
    expect(wrapper.find('[data-test="ranking"]').exists()).toBe(false)

    const tabs = wrapper.findAll('[data-testid="usage-detail-tab"]')
    expect(tabs).toHaveLength(3)
    await tabs[2].trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-test="ranking"]').exists()).toBe(true)

    // Drill-down updates user identity, returns to usage records, and retrieves the newly filtered list.
    list.mockClear()
    await wrapper.find('[data-test="ranking"] .pick-user').trigger('click')
    await flushPromises()

    expect((wrapper.vm as any).activeTab).toBe('usage')
    expect((wrapper.vm as any).filters.user_id).toBe(5)
    expect(list).toHaveBeenCalledWith(expect.objectContaining({ user_id: 5 }), expect.anything())
  })

  // Administrator /admin/usage must enable showProtocolConversion on the shared
  // UsageTable so converted rows display their mode badge and diagnostic tooltip.
  it('enables showProtocolConversion on the administrator UsageTable', async () => {
    const AdminUsageTableStub = defineComponent({
      name: 'UsageTable',
      props: [
        'showProtocolConversion', // administrator protocol-conversion visibility flag
      ],
      template: '<div data-test="admin-usage-table" />',
    })
    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: AdminUsageTableStub,
          UsageExportDialog: UsageExportDialogStub,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: true,
          GroupDistributionChart: true,
          EndpointDistributionChart: true,
          UserTokenRanking: UserTokenRankingStub,
          OpsErrorLogTable: true,
          OpsErrorDetailModal: true,
        },
      },
    })
    vi.advanceTimersByTime(120)
    await flushPromises()

    const table = wrapper.findComponent(AdminUsageTableStub)
    expect(table.exists()).toBe(true)
    expect(table.props('showProtocolConversion')).toBe(true)
  })

  // Manual refresh must resample the active rolling 24-hour timestamp range to the latest
  // instant, and opening the Errors tab must serialize timestamp bounds to RFC3339 without
  // throwing RangeError.
  it('resamples rolling ranges on refresh and converts timestamp bounds for admin errors', async () => {
    vi.setSystemTime(new Date(2026, 11, 3, 19, 30, 0))
    listErrorLogs.mockReset().mockResolvedValue({ items: [], total: 0 })

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: true,
          UsageExportDialog: UsageExportDialogStub,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: true,
          GroupDistributionChart: true,
          EndpointDistributionChart: true,
          UserTokenRanking: UserTokenRankingStub,
          OpsErrorLogTable: true,
          OpsErrorDetailModal: true,
        },
      },
    })
    vi.advanceTimersByTime(120)
    await flushPromises()

    const initialRange = resolveRollingRange('last24Hours', new Date(2026, 11, 3, 19, 30, 0))
    wrapper.getComponent({ name: 'DateRangePicker' }).vm.$emit('change', {
      ...initialRange,
      preset: 'last24Hours',
    })
    await flushPromises()
    expect(list).toHaveBeenLastCalledWith(
      expect.objectContaining({
        start_date: initialRange.startDate,
        end_date: initialRange.endDate,
      }),
      expect.anything(),
    )

    // Advance the clock by five minutes and trigger manual refresh.
    vi.setSystemTime(new Date(2026, 11, 3, 19, 35, 0))
    const refreshedRange = resolveRollingRange('last24Hours', new Date(2026, 11, 3, 19, 35, 0))
    ;(wrapper.vm as any).refreshData()
    await flushPromises()

    expect(list).toHaveBeenLastCalledWith(
      expect.objectContaining({
        start_date: refreshedRange.startDate,
        end_date: refreshedRange.endDate,
      }),
      expect.anything(),
    )

    // Switch to the Errors tab with timestamp bounds active; listErrorLogs must receive valid RFC3339 instants.
    const tabs = wrapper.findAll('[data-testid="usage-detail-tab"]')
    await tabs[1].trigger('click')
    await flushPromises()

    expect(listErrorLogs).toHaveBeenCalledWith(
      expect.objectContaining({
        start_time: new Date(refreshedRange.startDate).toISOString(),
        end_time: new Date(refreshedRange.endDate).toISOString(),
      }),
    )
  })
})
