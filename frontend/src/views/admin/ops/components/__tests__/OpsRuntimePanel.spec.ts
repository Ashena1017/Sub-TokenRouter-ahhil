import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import OpsRuntimePanel from '../OpsRuntimePanel.vue'

// OpsRuntimePanel.spec.ts verifies separate sampling and history refresh lifetimes.
// Fake timers and deferred reads exercise navigation and stale responses without
// loading charts or accessing any live application endpoint during verification.

const { read } = vi.hoisted(() => ({ read: vi.fn() }))
vi.mock('@/api/admin/opsRuntime', () => ({ getRuntimePerformance: read }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/composables/useChartTheme', () => ({
  CHART_PALETTE: ['blue'],
  useChartTheme: () => ({ colors: { value: { text: 'black', muted: 'gray', grid: 'gray' } } }),
}))
vi.mock('vue-chartjs', () => ({ Line: { template: '<div />' } }))

describe('runtime polling ownership', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    read.mockReset()
    read.mockResolvedValue({ current: null, points: [], bucket_seconds: 60, enabled: true })
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  // A mounted panel reads current values every ten seconds and history separately.
  // Unmount must stop both schedules and abort an outstanding request immediately.
  it('polls at independent cadences and stops on unmount', async () => {
    const wrapper = mount(OpsRuntimePanel, { global: { stubs: { Select: true } } })
    await flushPromises()
    const historyAtStart = read.mock.calls.filter((call) => call[1]).length
    await vi.advanceTimersByTimeAsync(10000)
    expect(read.mock.calls.filter((call) => call[1])).toHaveLength(historyAtStart)
    await vi.advanceTimersByTimeAsync(50000)
    expect(read.mock.calls.filter((call) => call[1])).toHaveLength(historyAtStart + 1)
    read.mockImplementation(() => new Promise(() => {}))
    await vi.advanceTimersByTimeAsync(10000)
    const signal = read.mock.calls.at(-1)?.[2] as AbortSignal
    const calls = read.mock.calls.length
    wrapper.unmount()
    expect(signal.aborted).toBe(true)
    await vi.advanceTimersByTimeAsync(120000)
    expect(read).toHaveBeenCalledTimes(calls)
  })

  // Range changes replace the chart request while the previous read is pending.
  // Cancellation must target the old generation and the new request must use its selected range.
  it('aborts the previous range request', async () => {
    read.mockImplementation(() => new Promise(() => {}))
    const wrapper = mount(OpsRuntimePanel, { global: { stubs: { Select: true } } })
    const old = read.mock.calls.find((call) => call[1])?.[2] as AbortSignal
    wrapper.findComponent({ name: 'Select' }).vm.$emit('update:modelValue', '30d')
    await wrapper.vm.$nextTick()
    expect(old.aborted).toBe(true)
    expect(read.mock.calls.some((call) => call[0] === '30d' && call[1])).toBe(true)
    wrapper.unmount()
  })
})
