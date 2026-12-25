import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import UsageImageDownloads from '../UsageImageDownloads.vue'

/**
 * UsageImageDownloads.spec.ts exercises a usage row with independently expiring
 * outputs. The HTTP mock records the download address and timeout while the
 * browser mock collects the file name and the original response bytes.
 */

const { get, save, showError } = vi.hoisted(() => ({
  get: vi.fn(),
  save: vi.fn(),
  showError: vi.fn(),
}))
vi.mock('@/api/client', () => ({ apiClient: { get } }))
vi.mock('@/utils/download', () => ({ downloadBlob: save }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError }) }))
vi.mock('@/utils/format', () => ({ formatDateTimeToMinute: (date: string) => date }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

/** mountRow sets two different deadlines for the same generation. */
function mountRow() {
  return mount(UsageImageDownloads, {
    props: {
      usageId: 42,
      imageCount: 2,
      downloads: {
        1: new Date(Date.now() + 1000).toISOString(),
        2: new Date(Date.now() + 3000).toISOString(),
      },
    },
    global: { stubs: { Icon: true } },
  })
}

describe('UsageImageDownloads', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.useFakeTimers({ toFake: ['Date', 'setTimeout', 'clearTimeout'] })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  /** An expired output disappears without changing the index of the remaining file. */
  it('按到期时间逐张隐藏按钮，保留原图片编号', async () => {
    const wrapper = mountRow()
    expect(wrapper.findAll('button')).toHaveLength(2)
    await vi.advanceTimersByTimeAsync(1000)
    expect(wrapper.findAll('button')).toHaveLength(1)
    expect(wrapper.get('button').text()).toContain('2')
    await vi.advanceTimersByTimeAsync(2000)
    expect(wrapper.find('button').exists()).toBe(false)
    wrapper.unmount()
  })

  /** A slow transfer blocks repeated clicks for its output alone. */
  it('下载使用记录中的图片，不套用默认超时或重复发起请求', async () => {
    const wrapper = mountRow()
    const blob = new Blob(['jpeg'], { type: 'image/jpeg' })
    const request = Promise.withResolvers<{ data: Blob }>()
    get.mockReturnValueOnce(request.promise)
    const buttons = wrapper.findAll('button')
    await buttons[1].trigger('click')
    expect(buttons[0].element.disabled).toBe(false)
    expect(buttons[1].element.disabled).toBe(true)
    await buttons[1].trigger('click')
    expect(get).toHaveBeenCalledTimes(1)
    expect(get).toHaveBeenCalledWith('/usage/42/images/2', { responseType: 'blob', timeout: 0 })
    request.resolve({ data: blob })
    await flushPromises()
    expect(save).toHaveBeenCalledWith(blob, 'image-42-2.jpg')
    expect(buttons[1].element.disabled).toBe(false)
    wrapper.unmount()
  })

  /** A rejected download shows feedback and allows a manual retry. */
  it('下载失败时不保存错误响应', async () => {
    const wrapper = mountRow()
    get.mockRejectedValueOnce({ status: 404 })
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(save).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalledWith('usage.imageDownloadFailed')
    expect(wrapper.get('button').element.disabled).toBe(false)
    wrapper.unmount()
  })
})
