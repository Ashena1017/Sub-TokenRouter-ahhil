import { describe, expect, it } from 'vitest'
import { resolveFeatureEnabled } from '@/router/featureFlags'
import { userRoutes } from '@/router/routes/user'

// featureFlags.spec.ts checks fail-open and fail-close feature resolution when
// settings are unloaded, explicitly boolean, null, or omitted.

describe('resolveFeatureEnabled', () => {
  it('keeps creative tools available without restoring the retired batch image guide', () => {
    const paths = userRoutes.map((route) => route.path)
    expect(paths).toContain('/creative')
    expect(paths).not.toContain('/batch-image')
    expect(userRoutes.some((route) => route.name === 'BatchImageGuide')).toBe(false)
  })

  // Returns defaultWhenUnloaded whenever settings have not finished loading,
  // regardless of any residual cached value.
  it('returns defaultWhenUnloaded before settings load', () => {
    expect(resolveFeatureEnabled(false, { loaded: false, defaultWhenUnloaded: true })).toBe(true)
    expect(resolveFeatureEnabled(true, { loaded: false, defaultWhenUnloaded: false })).toBe(false)
  })

  // Honors explicit booleans once loaded and applies defaultWhenOmitted or
  // defaultWhenUnloaded for omitted or null flags.
  it('honors explicit booleans and omission defaults after loading', () => {
    expect(resolveFeatureEnabled(true, { loaded: true, defaultWhenUnloaded: false })).toBe(true)
    expect(resolveFeatureEnabled(false, { loaded: true, defaultWhenUnloaded: true })).toBe(false)
    expect(resolveFeatureEnabled(undefined, { loaded: true, defaultWhenUnloaded: true })).toBe(true)
    expect(resolveFeatureEnabled(null, { loaded: true, defaultWhenUnloaded: false })).toBe(false)
    expect(
      resolveFeatureEnabled(undefined, {
        loaded: true,
        defaultWhenUnloaded: true,
        defaultWhenOmitted: false,
      }),
    ).toBe(false)
  })
})
