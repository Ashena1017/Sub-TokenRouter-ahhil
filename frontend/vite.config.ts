import { defineConfig, loadEnv, type Plugin } from 'vite'
import vue from '@vitejs/plugin-vue'
import checker from 'vite-plugin-checker'
import { resolve } from 'path'
import { gzipSync } from 'node:zlib'
// Native config loading requires source extensions; tsconfig.node.json rewrites
// this extension so emitted JavaScript resolves the compiled metadata module.
import { renderSocialMetadata } from './socialMetadata.ts'

// vite.config.ts configures development proxying and the browser assets embedded
// in release builds. Development documents receive public settings and branding
// before application startup. Vendor groups isolate payment SDKs and lazy creative
// or authentication media libraries from the shared startup bundle. The build
// checks the compressed size of the static entry graph before emitting assets.

// startupBudget counts each startup script and its extracted styles once, even
// when multiple entry dependencies import the same chunk. Dynamic imports belong
// to their requesting routes and do not consume the shared entry allowance.
function startupBudget(): Plugin {
  return {
    name: 'startup-budget',
    apply: 'build',
    enforce: 'post',
    generateBundle(_options, bundle) {
      const pending = Object.values(bundle)
        .filter((file) => file.type === 'chunk' && file.isEntry)
        .map((file) => file.fileName)
      const counted = new Set<string>()
      let bytes = 0
      while (pending.length) {
        const name = pending.pop()!
        const file = bundle[name]
        if (!file || counted.has(name)) continue
        counted.add(name)
        if (file.type === 'chunk') {
          bytes += gzipSync(file.code).length
          pending.push(...file.imports, ...(file.viteMetadata?.importedCss ?? []))
        } else {
          bytes += gzipSync(file.source).length
        }
      }
      // Cap the initial compressed payload independently of the number of chunks.
      const sizeKiB = Math.ceil(bytes / 1024)
      const budgetKiB = 285
      if (sizeKiB > budgetKiB) {
        this.error(`Startup JS and CSS: ${sizeKiB} KiB gzip exceeds ${budgetKiB} KiB`)
      }
      this.info(`Startup JS and CSS: ${sizeKiB} KiB gzip`)
    },
  }
}

// escapeHtml encodes HTML-sensitive characters in injected branding text and attributes.
function escapeHtml(value: string): string {
  return value.replace(
    /[&<>"']/g,
    (character) =>
      ({
        '&': '&amp;',
        '<': '&lt;',
        '>': '&gt;',
        '"': '&quot;',
        "'": '&#39;',
      })[character] || character,
  )
}

// isSafeImageUrl recognizes the source syntax allowed for an injected site icon.
// Root-relative paths, image data URLs, and HTTP(S) URLs pass this filter. Callers
// use it for source selection; resource contents are outside this syntax check.
function isSafeImageUrl(value: string): boolean {
  const trimmed = value.trim()
  if ((trimmed.startsWith('/') && !trimmed.startsWith('//')) || /^data:image\//i.test(trimmed)) {
    return true
  }
  try {
    const parsed = new URL(trimmed)
    return parsed.protocol === 'http:' || parsed.protocol === 'https:'
  } catch {
    return false
  }
}

// injectBranding replaces existing title and icon tags using nonempty site settings.
// Text and attribute characters are escaped before insertion, and icon replacement
// requires an allowed source URL. Missing tags or unavailable settings retain the
// corresponding markup from the supplied document template.
function injectBranding(
  html: string,
  config: {
    site_name?: string // Optional title branding text.
    site_logo?: string // Optional favicon source URL.
  },
): string {
  let brandedHtml = html
  const siteName = config.site_name?.trim()
  if (siteName) {
    brandedHtml = brandedHtml.replace(
      /<title>[^<]*<\/title>/i,
      `<title>${escapeHtml(siteName)} - AI API Gateway</title>`,
    )
  }

  const siteLogo = config.site_logo?.trim()
  if (siteLogo && isSafeImageUrl(siteLogo)) {
    brandedHtml = brandedHtml.replace(
      /<link\s+rel=["']icon["'][^>]*>/i,
      `<link rel="icon" href="${escapeHtml(siteLogo)}" />`,
    )
  }
  return brandedHtml
}

// injectPublicSettings creates the development document-transform plugin for public
// settings. Its pre-transform completes before the app reads injected branding and
// access flags. Unsuccessful or unavailable configuration leaves the template intact
// so browser startup can request public settings through its normal API path.
// devOrigin supplies the local sharing destination when frontend_url is blank.
function injectPublicSettings(backendUrl: string, devOrigin: string): Plugin {
  return {
    name: 'inject-public-settings',
    apply: 'serve',
    transformIndexHtml: {
      order: 'pre',
      // handler fetches startup configuration for one development document render.
      // Only a successful API envelope is injected. A request timeout, network
      // failure, or transform error leaves the original document for client loading.
      async handler(html, context) {
        try {
          // Bound configuration loading to two seconds so a disconnected backend
          // does not indefinitely delay serving the browser's application document.
          const response = await fetch(`${backendUrl}/api/v1/settings/public`, {
            signal: AbortSignal.timeout(2000),
          })
          if (response.ok) {
            const data = await response.json()
            if (data.code === 0 && data.data) {
              const script = `<script>window.__APP_CONFIG__=${JSON.stringify(data.data)};</script>`
              const metadata = renderSocialMetadata(
                data.data,
                new URL(context.path, devOrigin).href,
              )
              return injectBranding(html, data.data).replace(
                '</head>',
                `${metadata}\n${script}\n</head>`,
              )
            }
          }
        } catch (e) {
          // The browser can fetch public settings after startup, so a failed
          // development-time injection is logged and returns the unmodified template.
          console.warn(
            '[vite] Failed to fetch public settings, the browser will request them through the API:',
            (e as Error).message,
          )
        }
        return html
      },
    },
  }
}

// resolveVendorPackageName extracts the npm package name from the last complete
// node_modules segment in id after stripping virtual NUL prefixes and query or
// hash suffixes. Checkout parent folders and application modules return null.
function resolveVendorPackageName(id: string, repoRootPrefix: string): string | null {
  const clean = id
    .replace(/^\0+/, '')
    .replace(/[?#].*$/, '')
    .replace(/\\/g, '/')
  const relative = clean.startsWith(repoRootPrefix) ? clean.slice(repoRootPrefix.length) : clean
  const marker = '/node_modules/'
  const markerIndex = relative.lastIndexOf(marker)
  let tail: string
  if (markerIndex >= 0) {
    tail = relative.slice(markerIndex + marker.length)
  } else if (relative.startsWith('node_modules/')) {
    tail = relative.slice('node_modules/'.length)
  } else {
    return null
  }
  const segments = tail.split('/')
  if (tail.startsWith('@')) {
    return segments.length >= 3 && segments[0] && segments[1]
      ? `${segments[0]}/${segments[1]}`
      : null
  }
  return segments.length >= 2 && segments[0] && !segments[0].startsWith('.') ? segments[0] : null
}

export default defineConfig(({ mode }) => {
  // Development addresses come from the selected mode environment, with local server defaults for an unconfigured checkout.
  const env = loadEnv(mode, process.cwd(), '')
  const backendUrl = env.VITE_DEV_PROXY_TARGET || 'http://localhost:8080'
  const devPort = Number(env.VITE_DEV_PORT || 3000)
  const repoRootPrefix = `${resolve(import.meta.dirname, '..').replace(/\\/g, '/')}/`

  return {
    plugins: [
      vue(),
      startupBudget(),
      checker({
        vueTsc: true,
        // The build script completes type checking before bundling; disabling the checker
        // here keeps those verification and packaging phases sequential during production builds.
        enableBuild: false,
      }),
      injectPublicSettings(backendUrl, `http://localhost:${devPort}`),
    ],
    resolve: {
      alias: {
        '@': resolve(import.meta.dirname, 'src'),
        // Host code consumes the SDK's shared error class and constants directly;
        // published plugin bundles still externalize the full SDK to host globals.
        '@tokenflux/tokenrouter-plugin-sdk': resolve(
          import.meta.dirname,
          '../plugin-sdk/web/src/types.ts',
        ),
        // Vue I18n 11 enables CSP-compatible JIT compilation by default; keep
        // the runtime distribution used by the application and component tests.
        'vue-i18n': 'vue-i18n/dist/vue-i18n.runtime.esm-bundler.js',
      },
    },
    build: {
      outDir: '../backend/internal/web/dist',
      emptyOutDir: true,
      rolldownOptions: {
        output: {
          strictExecutionOrder: true,
          codeSplitting: {
            groups: [
              {
                test: /node_modules/,
                debugName: 'feature-vendors',
                includeDependenciesRecursively: false,
                // name assigns third-party modules to vendor chunks by exact npm package identity
                // and leaves other modules with their importers. Keeping feature libraries
                // separate prevents startup clients from pulling lazy routes into the entry.
                name(id: string) {
                  const pkg = resolveVendorPackageName(id, repoRootPrefix)
                  if (!pkg) {
                    return null
                  }

                  // Vue runtime, routing, state, and compiler packages share this vendor group.
                  if (
                    pkg === 'vue' ||
                    pkg === 'vue-router' ||
                    pkg === 'pinia' ||
                    pkg.startsWith('@vue/')
                  ) {
                    return 'vendor-vue'
                  }

                  // Reused browser composition utilities share the UI vendor group.
                  if (pkg.startsWith('@vueuse/')) {
                    return 'vendor-ui'
                  }

                  // Chart rendering libraries share a group used by analytics pages.
                  if (pkg === 'chart.js' || pkg === 'vue-chartjs' || pkg === '@kurkle/color') {
                    return 'vendor-chart'
                  }

                  // Localization packages remain together with their message compiler dependencies.
                  if (pkg === 'vue-i18n' || pkg.startsWith('@intlify/')) {
                    return 'vendor-i18n'
                  }

                  // Stripe initialization follows its dynamically imported payment entry point.
                  if (pkg === '@stripe/stripe-js') {
                    return 'vendor-stripe'
                  }

                  // Airwallex prefetches payment scripts during initialization; keeping its
                  // namespace separate preserves the payment page as that load trigger.
                  if (pkg.startsWith('@airwallex/')) {
                    return 'vendor-airwallex'
                  }

                  // Keep feature libraries separate from the HTTP client used by every route.
                  const lazyPackages: Record<string, string> = {
                    marked: 'markdown',
                    dompurify: 'sanitize',
                    qrcode: 'qrcode',
                    'driver.js': 'onboarding',
                    'vue-draggable-plus': 'drag',
                    sortablejs: 'drag',
                    xlsx: 'excel',
                    'file-saver': 'download',
                    'gifuct-js': 'gif',
                    'js-binary-schema-parser': 'gif',
                    '@tanstack/vue-virtual': 'virtual',
                    '@tanstack/virtual-core': 'virtual',
                  }
                  if (lazyPackages[pkg]) return `vendor-${lazyPackages[pkg]}`

                  // Creative Studio loads Fabric on demand with its route chunk rather than at startup.
                  if (pkg === 'fabric') {
                    return 'vendor-fabric'
                  }

                  // Cropper.js and its @cropper custom-element packages stay with Creative Studio uploads.
                  if (pkg === 'cropperjs' || pkg.startsWith('@cropper/')) {
                    return 'vendor-cropper'
                  }

                  // Authentication pages dynamically import Lottie only when rendering AuthBackground.
                  if (pkg === 'lottie-web') {
                    return 'vendor-lottie'
                  }

                  // Let Rolldown share unclassified modules by actual importer. A catch-all
                  // group would make every dependency in it reachable through Axios.
                  return null
                },
              },
            ],
          },
        },
      },
    },
    server: {
      host: '0.0.0.0',
      port: devPort,
      proxy: {
        '/mcp': {
          target: backendUrl,
          changeOrigin: true,
        },
        '/api': {
          target: backendUrl,
          changeOrigin: true,
        },
        '/v1': {
          target: backendUrl,
          changeOrigin: true,
        },
        '/setup': {
          target: backendUrl,
          changeOrigin: true,
        },
        '/health': {
          target: backendUrl,
          changeOrigin: true,
        },
      },
    },
  }
})
