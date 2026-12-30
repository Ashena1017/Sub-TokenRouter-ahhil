import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

// index.spec.ts tests locale catalog deduplication during cold-start initialization and
// concurrent language loads. Fresh module instances isolate loadedLocales and pending
// loader maps so assertions verify single English catalog installation and shared
// in-flight promises without suppressing locale-changed notifications.

describe('i18n catalog loading deduplication', () => {
  beforeEach(() => {
    vi.resetModules()
    localStorage.clear()
    document.cookie = 'tokenrouter_locale=; Max-Age=0; Path=/'
  })

  afterEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
  })

  // English cold start sets current locale equal to DEFAULT_LOCALE. Document setup
  // makes no import, and the admitted login route installs the English catalog once.
  it('waits for the admitted route before installing the English catalog once', async () => {
    localStorage.setItem('tokenrouter_locale', 'en')
    const mod = await import('../index')
    const mergeLocaleMessageSpy = vi.spyOn(mod.i18n.global, 'mergeLocaleMessage')

    mod.initI18n()
    expect(mergeLocaleMessageSpy).not.toHaveBeenCalled()
    await mod.loadRouteLocaleMessages('/login')

    expect(mergeLocaleMessageSpy).toHaveBeenCalledTimes(1)
    expect(mergeLocaleMessageSpy.mock.calls[0]?.[0]).toBe('en')
    expect(document.documentElement.lang).toBe('en')
  })

  // Concurrent loadLocaleMessages calls for the same unloaded locale share one active
  // import promise and install that catalog once, while subsequent calls reuse completion.
  it('deduplicates concurrent loadLocaleMessages calls for the same locale', async () => {
    localStorage.setItem('tokenrouter_locale', 'en')
    const mod = await import('../index')
    const mergeLocaleMessageSpy = vi.spyOn(mod.i18n.global, 'mergeLocaleMessage')

    await Promise.all([
      mod.loadLocaleMessages('zh-Hans'),
      mod.loadLocaleMessages('zh-Hans'),
      mod.loadLocaleMessages('zh-Hans'),
    ])
    await mod.loadLocaleMessages('zh-Hans')

    const zhInstalls = mergeLocaleMessageSpy.mock.calls.filter(([code]) => code === 'zh-Hans')
    expect(zhInstalls).toHaveLength(1)
  })

  // setLocale fetches unloaded admin settings for administrators and writes the
  // updated preferred_locale back into auth_user after the PUT succeeds.
  it('fetches unloaded admin settings for admins and persists preferred_locale to auth_user', async () => {
    const adminFetch = vi.fn().mockResolvedValue(undefined)
    const putMock = vi.fn().mockResolvedValue({ data: {} })
    const user = { id: 7, preferred_locale: 'en' }

    vi.doMock('@/router', () => ({
      default: { currentRoute: { value: { name: 'Dashboard', params: {}, meta: {} } } },
    }))
    vi.doMock('@/router/title', () => ({
      resolveRouteDocumentTitle: () => 'Dashboard - TokenRouter',
      applyDocumentTitle: () => 'Dashboard - TokenRouter',
    }))
    vi.doMock('@/stores/app', () => ({
      useAppStore: () => ({ siteName: 'TokenRouter', cachedPublicSettings: null }),
    }))
    vi.doMock('@/stores/auth', () => ({
      useAuthStore: () => ({ isAuthenticated: true, isAdmin: true, user }),
    }))
    vi.doMock('@/stores/adminSettings', () => ({
      useAdminSettingsStore: () => ({ loaded: false, customMenuItems: [], fetch: adminFetch }),
    }))
    vi.doMock('@/stores/plugins', () => ({
      usePluginsStore: () => ({ plugins: [] }),
    }))
    vi.doMock('@/api/client', () => ({
      apiClient: { put: putMock },
    }))

    localStorage.setItem('tokenrouter_locale', 'en')
    localStorage.setItem('auth_user', JSON.stringify(user))
    const mod = await import('../index')

    await mod.setLocale('zh-Hans', true)

    expect(adminFetch).toHaveBeenCalledTimes(1)
    expect(putMock).toHaveBeenCalledWith('/user', { preferred_locale: 'zh-Hans' })
    expect(user.preferred_locale).toBe('zh-Hans')
    expect(JSON.parse(localStorage.getItem('auth_user')!)).toEqual({
      id: 7,
      preferred_locale: 'zh-Hans',
    })
  })
})
