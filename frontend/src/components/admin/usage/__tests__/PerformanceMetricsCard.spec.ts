import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import PerformanceMetricsCard from '../PerformanceMetricsCard.vue'

// PerformanceMetricsCard.spec.ts exercises concurrency polling through the dashboard
// API client. A controlled transport supplies missing, delayed, and numeric responses
// while fake timers and visibility events reproduce tab switches and navigation.

// The request mock exposes cancellation signals and leaves response validation to the
// dashboard API so malformed samples follow the same path as in the browser.
const get = vi.hoisted(() => vi.fn())
vi.mock('@/api/client', () => ({ apiClient: { get } }))
vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key }),
}))

// mountCard leaves the parent rates pending to isolate the independent live count.
const mountCard = () =>
  mount(PerformanceMetricsCard, {
    props: { metrics: null },
    global: { stubs: { Icon: true } },
  })

describe('PerformanceMetricsCard', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    get.mockReset()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  // Polls can fail or return invalid observations after a measured zero. The card
  // must show a dash until a valid sample arrives, then display the full count.
  it('distinguishes idle, failed and unavailable samples and recovers on the next poll', async () => {
    get
      .mockResolvedValueOnce({ data: { active_requests: 0 } })
      .mockRejectedValueOnce(new Error('offline'))
      .mockResolvedValueOnce({ data: { active_requests: null } })
      .mockResolvedValueOnce({ data: { active_requests: -1 } })
      .mockResolvedValueOnce({ data: { active_requests: 1234 } })
    const wrapper = mountCard()
    try {
      const count = wrapper.get('[data-testid="performance-concurrency"]')
      expect(count.text()).toBe('—')
      await flushPromises()
      expect(get).toHaveBeenCalledWith('/admin/dashboard/realtime', {
        signal: expect.any(AbortSignal),
        params: undefined,
        timeout: 5_000,
      })
      expect(count.text()).toBe('0')
      for (const expected of ['—', '—', '—', '1,234']) {
        await vi.advanceTimersByTimeAsync(5_000)
        expect(count.text()).toBe(expected)
      }
    } finally {
      wrapper.unmount()
    }
    await vi.advanceTimersByTimeAsync(10_000)
    expect(get).toHaveBeenCalledTimes(5)
  })

  // A slow filtered response can arrive after a second selection. The card must
  // clear the old sample immediately and keep polling only the newest predicates.
  it('ignores late responses when a filtered poll is superseded', async () => {
    let finishEarlier!: (result: unknown) => void
    get.mockResolvedValueOnce({ data: { active_requests: 11 } })
    get.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finishEarlier = resolve
        }),
    )
    get.mockResolvedValue({ data: { active_requests: 2 } })
    const wrapper = mountCard()
    try {
      await flushPromises()
      const count = wrapper.get('[data-testid="performance-concurrency"]')
      expect(count.text()).toBe('11')
      await wrapper.setProps({ filters: { user_id: 1 } })
      expect(count.text()).toBe('—')
      const filters = { provider_id: 5, user_id: 2, billing_type: 0, stream: false }
      await wrapper.setProps({ filters })
      await flushPromises()
      expect(get.mock.calls[1][1].signal.aborted).toBe(true)
      finishEarlier({ data: { active_requests: 77 } })
      await flushPromises()
      expect(count.text()).toBe('2')
      await wrapper.setProps({ filters: { ...filters } })
      await vi.advanceTimersByTimeAsync(5_000)
      expect(get).toHaveBeenCalledTimes(4)
      expect(get).toHaveBeenLastCalledWith(
        '/admin/dashboard/realtime',
        expect.objectContaining({ params: filters }),
      )
    } finally {
      wrapper.unmount()
    }
  })

  // A pending transport ignores cancellation while the tab is hidden and reopened.
  // The stale response must neither overwrite the new count nor schedule another poll.
  it('pauses while hidden and rejects late responses from the previous session', async () => {
    const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
    let finishEarlier!: (result: unknown) => void
    get.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finishEarlier = resolve
        }),
    )
    get.mockResolvedValue({ data: { active_requests: 8 } })
    const wrapper = mountCard()
    try {
      await vi.advanceTimersByTimeAsync(10_000)
      expect(get).toHaveBeenCalledTimes(1)
      visibility.mockReturnValue('hidden')
      document.dispatchEvent(new Event('visibilitychange'))
      await vi.advanceTimersByTimeAsync(10_000)
      expect(get.mock.calls[0][1].signal.aborted).toBe(true)
      expect(get).toHaveBeenCalledTimes(1)
      visibility.mockReturnValue('visible')
      document.dispatchEvent(new Event('visibilitychange'))
      await flushPromises()
      expect(get).toHaveBeenCalledTimes(2)
      finishEarlier({ data: { active_requests: 77 } })
      await flushPromises()
      expect(wrapper.get('[data-testid="performance-concurrency"]').text()).toBe('8')
      await vi.advanceTimersByTimeAsync(5_000)
      expect(get).toHaveBeenCalledTimes(3)
    } finally {
      wrapper.unmount()
    }
    expect(get.mock.calls[2][1].signal.aborted).toBe(true)
  })
})
