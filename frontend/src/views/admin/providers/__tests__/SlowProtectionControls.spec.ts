import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import SlowProtectionControls from '../SlowProtectionControls.vue'

// SlowProtectionControls.spec.ts exercises the single provider-list policy editor.
// Mocked persistence verifies that draft changes require Save, failed writes remain
// visible, and malformed supplier membership cannot reach the administrative endpoint.

// Each test owns fresh persistence mocks and a detached policy draft returned by load.
const { read, save } = vi.hoisted(() => ({ read: vi.fn(), save: vi.fn() }))
vi.mock('@/api/admin/slowProtection', () => ({ getSlowProtection: read, saveSlowProtection: save }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

describe('global slow protection editor', () => {
  beforeEach(() => {
    read.mockReset()
    save.mockReset()
    read.mockResolvedValue({
      config: {
        mode: 'observe',
        basic: true,
        advanced: true,
        calibrated: false,
        supplier_groups: [],
      },
    })
  })

  // Changing a mode edits only the draft until the administrator submits Save.
  // A rejected write must keep the edit available and show a visible failure.
  it('requires explicit save and keeps failed drafts', async () => {
    const wrapper = mount(SlowProtectionControls, { global: { stubs: { Select: true } } })
    await flushPromises()
    wrapper.findComponent({ name: 'Select' }).vm.$emit('update:modelValue', 'off')
    await wrapper.vm.$nextTick()
    expect(save).not.toHaveBeenCalled()
    save.mockRejectedValueOnce(new Error('storage unavailable'))
    await wrapper.find('button.btn-primary').trigger('click')
    await flushPromises()
    expect(save).toHaveBeenCalledWith(expect.objectContaining({ mode: 'off' }))
    expect(wrapper.find('[role="alert"]').text()).toBe('storage unavailable')
    expect(wrapper.findComponent({ name: 'Select' }).attributes('modelvalue')).toBe('off')
    expect(wrapper.find('[role="status"]').exists()).toBe(false)
    wrapper.unmount()
  })

  // A supplier domain needs at least two valid provider identifiers before submission.
  // Correcting the text allows one complete policy write and displays persisted success.
  it('validates domain input before publishing saved policy', async () => {
    const wrapper = mount(SlowProtectionControls, { global: { stubs: { Select: true } } })
    await flushPromises()
    await wrapper.find('button.btn-secondary').trigger('click')
    await wrapper.find('textarea').setValue('supplier: 12')
    await wrapper.find('button.btn-primary').trigger('click')
    await flushPromises()
    expect(save).not.toHaveBeenCalled()
    await wrapper.find('textarea').setValue('supplier: 12, 15')
    save.mockImplementation(async (config) => config)
    await wrapper.find('button.btn-primary').trigger('click')
    await flushPromises()
    expect(save).toHaveBeenCalledWith(
      expect.objectContaining({ supplier_groups: [{ name: 'supplier', provider_ids: [12, 15] }] }),
    )
    expect(wrapper.find('[role="status"]').exists()).toBe(true)
    wrapper.unmount()
  })
})
