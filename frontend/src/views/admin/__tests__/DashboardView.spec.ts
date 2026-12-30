import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'

import type { DashboardStats } from '@/api/admin/dashboard.types'
import { resolveRollingRange } from '@/utils/dateRange'
import DashboardView from '../DashboardView.vue'
import DashboardUserTrend from '@/components/charts/DashboardUserTrend.vue'

// DashboardView.spec.ts checks administrator dashboard initialization and its
// pending-data presentation. Mocked snapshot, trend, and ranking endpoints isolate the
// initial date-range request, while a deferred snapshot lets the test observe the
// layout skeleton before summary cards become available.

// Hoisted dashboard mocks keep live counts independent of the summary, user trend,
// and ranking responses during component initialization.
const { getActiveRequests, getSnapshotV2, getUserUsageTrend, getUserSpendingRanking } = vi.hoisted(
  () => ({
    getActiveRequests: vi.fn(),
    getSnapshotV2: vi.fn(),
    getUserUsageTrend: vi.fn(),
    getUserSpendingRanking: vi.fn(),
  }),
)

vi.mock('@/api/admin', () => ({
  adminAPI: {
    dashboard: {
      getActiveRequests,
      getSnapshotV2,
      getUserUsageTrend,
      getUserSpendingRanking,
    },
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
  }),
}))

vi.mock('vue-router', () => ({
  useRouter: () => ({
    push: vi.fn(),
  }),
}))

vi.mock('vue-chartjs', () => ({
  Line: {
    props: ['data'],
    template: '<div class="series">{{ JSON.stringify(data) }}</div>',
  },
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

// createDashboardStats returns a complete zero-valued summary for dashboard rendering
// tests.
const createDashboardStats = (): DashboardStats => ({
  total_users: 0,
  today_new_users: 0,
  active_users: 0,
  hourly_active_users: 0,
  stats_updated_at: '',
  stats_stale: false,
  total_api_keys: 0,
  active_api_keys: 0,
  total_providers: 0,
  normal_providers: 0,
  error_providers: 0,
  ratelimit_providers: 0,
  overload_providers: 0,
  total_requests: 0,
  total_input_tokens: 0,
  total_output_tokens: 0,
  total_cache_creation_tokens: 0,
  total_cache_read_tokens: 0,
  total_tokens: 0,
  total_cost: 0,
  total_actual_cost: 0,
  today_requests: 0,
  today_input_tokens: 0,
  today_output_tokens: 0,
  today_cache_creation_tokens: 0,
  today_cache_read_tokens: 0,
  today_tokens: 0,
  today_cost: 0,
  today_actual_cost: 0,
  average_duration_ms: 0,
  uptime: 0,
  rpm: 0,
  tpm: 0,
})

// pinia holds the fresh store container installed before each test mounts the dashboard
// component and its composables.
let pinia: ReturnType<typeof createPinia>

describe('admin DashboardView', () => {
  beforeEach(() => {
    pinia = createPinia()
    setActivePinia(pinia)

    getActiveRequests.mockReset().mockResolvedValue(18)
    getSnapshotV2.mockReset()
    getUserUsageTrend.mockReset()
    getUserSpendingRanking.mockReset()

    getSnapshotV2.mockResolvedValue({
      stats: createDashboardStats(),
      trend: [],
      models: [],
    })
    getUserUsageTrend.mockResolvedValue({
      trend: [],
      start_date: '',
      end_date: '',
      granularity: 'hour',
    })
    getUserSpendingRanking.mockResolvedValue({
      ranking: [],
      total_actual_cost: 0,
      total_requests: 0,
      total_tokens: 0,
      start_date: '',
      end_date: '',
    })
  })

  // The snapshot request remains pending while the mounted dashboard initializes. The
  // layout skeleton must stay visible until the deferred response resolves, then give
  // way to summary cards with the dashboard's minute rates and live provider concurrency.
  it('数据未返回时显示布局骨架，返回后渲染统计卡', async () => {
    let resolveSnapshot!: (value: unknown) => void
    getSnapshotV2.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveSnapshot = resolve
        }),
    )
    const wrapper = mount(DashboardView, {
      global: {
        plugins: [pinia],
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Icon: true,
          DateRangePicker: true,
          Select: true,
          ModelDistributionChart: true,
          TokenUsageTrend: true,
          Line: true,
        },
      },
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="dashboard-skeleton"]').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('admin.dashboard.apiKeys')
    expect(getActiveRequests).not.toHaveBeenCalled()

    resolveSnapshot({
      stats: { ...createDashboardStats(), rpm: 23, tpm: 4500 },
      trend: [],
      models: [],
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="dashboard-skeleton"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('admin.dashboard.apiKeys')
    expect(wrapper.get('[data-testid="performance-rpm"]').text()).toBe('23')
    expect(wrapper.get('[data-testid="performance-tpm"]').text()).toBe('4.50K')
    expect(wrapper.get('[data-testid="performance-concurrency"]').text()).toBe('18')
    expect(wrapper.text()).toContain('admin.dashboard.totalConcurrency')
    expect(
      wrapper.get('[data-testid="performance-metrics-card"] [title]').attributes('title'),
    ).toBe('admin.dashboard.performanceHint')
    expect(wrapper.get('[data-testid="performance-metrics-card"]').text()).not.toContain(
      'admin.dashboard.periodPerformance',
    )
    wrapper.unmount()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it('keeps same-name users separate and aligns sparse trend series to shared dates', () => {
    const point = { email: '', username: 'same', requests: 1, cost: 0, actual_cost: 0 }
    const wrapper = mount(DashboardUserTrend, {
      props: {
        userTrendLoading: false,
        trend: [
          { ...point, user_id: 1, date: '2026-12-29', tokens: 19 },
          { ...point, user_id: 2, date: '2026-12-28', tokens: 23 },
        ],
      },
    })
    const data = JSON.parse(wrapper.get('.series').text())
    expect(data.labels).toEqual(['2026-12-28', '2026-12-29'])
    expect(data.datasets).toMatchObject([{ data: [0, 19] }, { data: [23, 0] }])
    wrapper.unmount()
  })

  it('loads the top-user trend on reveal and reuses ranking data until refresh', async () => {
    const reveal: Array<() => void> = []
    vi.stubGlobal(
      'IntersectionObserver',
      class {
        constructor(callback: (entries: { isIntersecting: boolean }[]) => void) {
          reveal.push(() => callback([{ isIntersecting: true }]))
        }
        observe() {}
        disconnect() {}
      },
    )
    const wrapper = mount(DashboardView, {
      global: {
        plugins: [pinia],
        stubs: {
          AppLayout: { template: '<div><slot name="page-heading-actions" /><slot /></div>' },
          Icon: true,
          DateRangePicker: true,
          Select: true,
          ModelDistributionChart: {
            template: `<button class="rank" @click="$emit('ranking-visibility', true)" />`,
          },
          TokenUsageTrend: true,
          DashboardUserTrend: true,
        },
      },
    })
    await flushPromises()
    expect(getSnapshotV2).toHaveBeenCalledTimes(1)
    expect(getUserUsageTrend).not.toHaveBeenCalled()
    expect(getUserSpendingRanking).not.toHaveBeenCalled()
    expect(reveal).toHaveLength(2)
    reveal[0]()
    await flushPromises()
    expect(getUserSpendingRanking).not.toHaveBeenCalled()
    await wrapper.get('.rank').trigger('click')
    await wrapper.get('.rank').trigger('click')
    expect(getUserSpendingRanking).toHaveBeenCalledTimes(1)
    expect(getUserUsageTrend).not.toHaveBeenCalled()
    reveal[1]()
    reveal[1]()
    await flushPromises()
    expect(getUserUsageTrend).toHaveBeenCalledTimes(1)
    await wrapper.get('button[title="common.refresh"]').trigger('click')
    expect(getUserSpendingRanking).toHaveBeenCalledTimes(2)
    expect(getUserUsageTrend).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  // The dashboard mounts without a selected custom date range. Its first snapshot
  // request must use exact local timestamps spanning the previous 24 hours, and clicking
  // refresh after time advances must resample the rolling window to the latest clock.
  it('uses timestamp last 24 hours by default and resamples on manual refresh', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date(2026, 11, 3, 19, 30, 0))
    const initialRange = resolveRollingRange('last24Hours')

    const wrapper = mount(DashboardView, {
      global: {
        plugins: [pinia],
        stubs: {
          AppLayout: { template: '<div><slot name="page-heading-actions" /><slot /></div>' },
          LoadingSpinner: true,
          Icon: true,
          DateRangePicker: true,
          Select: true,
          ModelDistributionChart: true,
          TokenUsageTrend: true,
          Line: true,
        },
      },
    })

    await flushPromises()

    expect(getSnapshotV2).toHaveBeenCalledTimes(1)
    expect(getSnapshotV2).toHaveBeenCalledWith(
      expect.objectContaining({
        start_date: initialRange.startDate,
        end_date: initialRange.endDate,
        granularity: 'hour',
      }),
    )

    vi.setSystemTime(new Date(2026, 11, 3, 19, 40, 0))
    const refreshedRange = resolveRollingRange('last24Hours')
    await wrapper.get('button[title="common.refresh"]').trigger('click')
    await flushPromises()

    expect(getSnapshotV2).toHaveBeenLastCalledWith(
      expect.objectContaining({
        start_date: refreshedRange.startDate,
        end_date: refreshedRange.endDate,
        granularity: 'hour',
      }),
    )
    wrapper.unmount()
  })
})
