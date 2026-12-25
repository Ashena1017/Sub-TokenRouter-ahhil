import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import OpsUpstreamHealthPanel from '../OpsUpstreamHealthPanel.vue'

// OpsUpstreamHealthPanel.spec.ts verifies the read-only diagnostics view's request
// ownership. Deferred requests expose overlap and disposal behavior while mocked
// routing and translation keep the test independent from live application services.

// The health view reads one snapshot at a time and exposes no persistence dependency.
const { read } = vi.hoisted(() => ({ read: vi.fn() }))
vi.mock('@/api/admin/slowProtection', () => ({ getSlowProtection: read }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

describe('read-only upstream diagnostics', () => {
  afterEach(() => vi.useRealTimers())

  // An unfinished read prevents overlapping polls and remains cancelable on navigation.
  // The panel offers a provider-management link but has no mode control or Save action.
  it('stops polling and aborts pending reads when unmounted', async () => {
    vi.useFakeTimers()
    read.mockReset()
    read.mockImplementation(() => new Promise(() => {}))
    const wrapper = mount(OpsUpstreamHealthPanel, { global: { stubs: { RouterLink: true } } })
    await flushPromises()
    await vi.advanceTimersByTimeAsync(30000)
    expect(read).toHaveBeenCalledTimes(1)
    expect(wrapper.find('select, input, button').exists()).toBe(false)
    const signal = read.mock.calls[0]?.[1] as AbortSignal
    wrapper.unmount()
    expect(signal.aborted).toBe(true)
    await vi.advanceTimersByTimeAsync(30000)
    expect(read).toHaveBeenCalledTimes(1)
  })
})
