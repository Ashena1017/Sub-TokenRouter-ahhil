import { mount, flushPromises } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import ManagedUpdateStatus from '../ManagedUpdateStatus.vue'
import type { ManagedUpdate, MaintenanceStatus } from '@/api/admin/system'

// ManagedUpdateStatus.spec.ts exercises asynchronous program and repair observations.
// Fake APIs and timers reproduce lost connections, stale responses, and component
// cleanup without sending update or restart requests to any application service.

// Mocked status operations retain independent responses for application and parent
// observations. Each test resets timers, storage, and mock behavior before mounting.
const api = vi.hoisted(() => ({
  status: vi.fn(),
  supervisor: vi.fn(),
  pause: vi.fn(),
}))
vi.mock('@/api/admin/system', () => ({
  getMaintenanceStatus: api.status,
  getSupervisorStatus: api.supervisor,
  pauseRevenueRepair: api.pause,
}))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ locale: { value: 'zh-CN' } }) }))

/** operation creates an accepted build handoff used by the observation scenarios. */
function operation(phase = 'queued'): ManagedUpdate {
  return {
    id: 'new-operation',
    phase,
    token: 'read-capability',
    started_at: new Date().toISOString(),
    updated_at: new Date().toISOString(),
    target: { version: '0.6.7', commit: 'abcdef012345' },
    sha256: 'digest',
  }
}

/** idleStatus describes an available application with unfinished independent data repair. */
function idleStatus(): MaintenanceStatus {
  return {
    update: { ...operation('idle'), id: '', token: '' },
    process_id: 7,
    revenue: {
      phase: 'usage',
      paused: false,
      processed: 1000,
      start_at: '2026-12-31T00:00:00Z',
      end_at: '2027-01-01T00:00:00Z',
      last_error: '',
    },
  }
}

beforeEach(() => {
  vi.useFakeTimers()
  vi.clearAllMocks()
  sessionStorage.clear()
  api.status.mockResolvedValue(idleStatus())
  api.supervisor.mockRejectedValue(new Error('offline'))
})
afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('managed update observation', () => {
  // An old API request can finish after a new update was accepted. Its idle
  // response must not erase the newly followed operation or its capability.
  it('retains a handoff when an earlier idle response arrives late', async () => {
    let resolve!: (value: MaintenanceStatus) => void
    api.status.mockImplementationOnce(
      () =>
        new Promise<MaintenanceStatus>((done) => {
          resolve = done
        }),
    )
    const wrapper = mount(ManagedUpdateStatus)
    wrapper.vm.follow(operation())
    resolve(idleStatus())
    await flushPromises()
    expect(wrapper.text()).toContain('已准备，等待切换')
    expect(sessionStorage.getItem('tokenrouter:pending-update')).toContain('new-operation')
    wrapper.unmount()
  })

  // Losing both endpoints gives no evidence of success. The component must
  // preserve the last phase, explain reconnection, and stop polling after removal.
  it('keeps pending state on disconnect and releases its polling timer', async () => {
    sessionStorage.setItem('tokenrouter:pending-update', JSON.stringify(operation('starting')))
    api.status.mockRejectedValue(new Error('offline'))
    const wrapper = mount(ManagedUpdateStatus)
    await flushPromises()
    expect(wrapper.text()).toContain('启动新版并等待就绪')
    expect(wrapper.text()).toContain('正在重新连接')
    expect(wrapper.text()).not.toContain('服务已更新')
    wrapper.unmount()
    const calls = api.status.mock.calls.length
    await vi.advanceTimersByTimeAsync(30000)
    expect(api.status).toHaveBeenCalledTimes(calls)
  })

  // Program readiness and historical completion are independent facts. A ready
  // program must continue displaying the data cursor and its pause control.
  it('shows completed program and active repair independently', async () => {
    api.status.mockResolvedValue({ ...idleStatus(), update: operation('completed') })
    api.pause.mockResolvedValue({
      ...idleStatus(),
      revenue: { ...idleStatus().revenue!, paused: true },
    })
    const wrapper = mount(ManagedUpdateStatus)
    await flushPromises()
    expect(wrapper.text()).toContain('服务已更新')
    expect(wrapper.text()).toContain('后台处理中')
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(api.pause).toHaveBeenCalledWith(true)
    expect(wrapper.text()).toContain('已暂停')
    wrapper.unmount()
  })

  // A browser may refuse session storage writes. Live status observation must
  // remain usable even when navigation recovery cannot retain its capability.
  it('continues observing when browser storage is unavailable', async () => {
    const wrapper = mount(ManagedUpdateStatus)
    await flushPromises()
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('storage blocked')
    })
    expect(() => wrapper.vm.follow(operation())).not.toThrow()
    wrapper.unmount()
  })
})
