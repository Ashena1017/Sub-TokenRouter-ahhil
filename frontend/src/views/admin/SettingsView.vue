<template>
  <AppLayout>
    <div class="w-full min-w-0 space-y-4">
      <form @submit.prevent="saveAllSettings" class="space-y-4" novalidate>
        <div class="settings-tabs-sticky">
          <div class="settings-tabs-shell">
            <nav
              :ref="navigation.settingsTabsScrollRef"
              class="settings-tabs-scroll"
              role="tablist"
              :aria-label="t('admin.settings.title')"
            >
              <div class="settings-tabs">
                <button
                  v-for="tab in settingsTabs"
                  :key="tab.key"
                  :id="`settings-tab-${tab.key}`"
                  type="button"
                  role="tab"
                  :aria-selected="activeTab === tab.key"
                  :disabled="loading"
                  :tabindex="activeTab === tab.key ? 0 : -1"
                  :class="['settings-tab', activeTab === tab.key && 'settings-tab-active']"
                  @click="selectSettingsTab(tab.key)"
                  @keydown="handleSettingsTabKeydown($event, tab.key)"
                >
                  <span class="settings-tab-icon">
                    <Icon :name="tab.icon" size="sm" />
                  </span>
                  <span class="settings-tab-label">
                    {{ t(`admin.settings.tabs.${tab.key}`) }}
                  </span>
                </button>
              </div>
            </nav>

            <nav
              v-if="activeTab === 'gateway'"
              :ref="navigation.gatewaySectionsScrollRef"
              class="gateway-section-tabs-scroll"
              role="tablist"
              :aria-label="t('admin.settings.gatewaySections.label')"
            >
              <div class="gateway-section-tabs">
                <button
                  v-for="section in gatewaySections"
                  :id="`gateway-section-tab-${section.key}`"
                  :key="section.key"
                  type="button"
                  role="tab"
                  :aria-selected="activeGatewaySection === section.key"
                  :disabled="loading"
                  :tabindex="activeGatewaySection === section.key ? 0 : -1"
                  :data-testid="`gateway-section-tab-${section.key}`"
                  :class="[
                    'gateway-section-tab',
                    activeGatewaySection === section.key && 'gateway-section-tab-active',
                  ]"
                  @click="selectGatewaySection(section.key)"
                  @keydown="handleGatewaySectionKeydown($event, section.key)"
                >
                  <span class="gateway-section-tab-icon">
                    <ProviderIcon
                      v-if="section.providerBrand"
                      :brand="section.providerBrand"
                      size="18px"
                      color="currentColor"
                    />
                    <Icon v-else name="cog" size="sm" />
                  </span>
                  <span class="gateway-section-tab-label">
                    {{ t(`admin.settings.gatewaySections.${section.key}`) }}
                  </span>
                </button>
              </div>
            </nav>
          </div>
        </div>

        <!-- The real navigation reserves its own height; editable panels wait for the bulk response. -->
        <SettingsSkeleton
          v-if="loading"
          :tab="activeTab"
          :gateway-section="activeGatewaySection"
          :smtp-enabled="appStore.cachedPublicSettings?.email_verify_enabled ?? null"
        />
        <template v-else>
          <div
            v-if="visitedTabs.has('gateway')"
            v-show="activeTab === 'gateway'"
            v-content-reveal="activeTab === 'gateway'"
            :ref="navigation.gatewayContentStartRef"
            class="gateway-settings-content space-y-4"
          >
            <GatewayPolicySettings
              :controller="gateway"
              :active-gateway-section="activeGatewaySection"
              :visited-gateway-sections="visitedGatewaySections"
            />
          </div>

          <div
            v-if="visitedTabs.has('security')"
            v-show="activeTab === 'security'"
            v-content-reveal="activeTab === 'security'"
            class="space-y-4"
          >
            <SecuritySettings :form="form" :controller="security" />

            <IdentitySettings :form="form" :controller="identity" />
          </div>

          <div
            v-if="visitedTabs.has('users')"
            v-show="activeTab === 'users'"
            v-content-reveal="activeTab === 'users'"
            class="space-y-4"
          >
            <UserDefaultsSettings :form="form" :controller="users" />
          </div>

          <div
            v-if="visitedTabs.has('gateway')"
            v-show="activeTab === 'gateway'"
            v-content-reveal="activeTab === 'gateway'"
            class="space-y-4"
          >
            <GatewayForwardingSettings
              :form="form"
              :controller="gateway"
              :web-search="webSearch"
              :active-gateway-section="activeGatewaySection"
              :visited-gateway-sections="visitedGatewaySections"
            />
          </div>

          <div
            v-if="visitedTabs.has('general')"
            v-show="activeTab === 'general'"
            v-content-reveal="activeTab === 'general'"
            class="space-y-4"
          >
            <GeneralSettings :form="form" :controller="general" :images-disabled="discarding" />
          </div>

          <div
            v-if="visitedTabs.has('agreement')"
            v-show="activeTab === 'agreement'"
            v-content-reveal="activeTab === 'agreement'"
            class="space-y-4"
          >
            <AgreementSettings :form="form" :controller="agreement" />
          </div>

          <div
            v-if="visitedTabs.has('features')"
            v-show="activeTab === 'features'"
            v-content-reveal="activeTab === 'features'"
            class="space-y-4"
          >
            <FeatureSettings
              :form="form"
              :controller="features"
              :preview-balance-unit-name="general.previewBalanceUnitName.value"
            />
          </div>

          <div
            v-if="visitedTabs.has('payment')"
            v-show="activeTab === 'payment'"
            v-content-reveal="activeTab === 'payment'"
            class="space-y-4"
          >
            <PaymentSettings
              :form="form"
              :controller="payment"
              :preview-balance-unit-name="general.previewBalanceUnitName.value"
            />
          </div>

          <div
            v-if="visitedTabs.has('email')"
            v-show="activeTab === 'email'"
            v-content-reveal="activeTab === 'email'"
            class="space-y-4"
          >
            <EmailSettings
              :form="form"
              :controller="email"
              :load-failed="loadFailed"
              :preview-balance-unit-symbol="general.previewBalanceUnitSymbol.value"
            />
          </div>

          <div
            v-if="visitedTabs.has('backup')"
            v-show="activeTab === 'backup'"
            v-content-reveal="activeTab === 'backup'"
          >
            <BackupSettings />
          </div>

          <SettingsSaveBar
            :visible="settingsSaveRegistry.dirty.value && !loadFailed"
            :message="t('admin.settings.unsavedChanges')"
          >
            <button
              type="button"
              :disabled="saving || discarding"
              class="btn bg-transparent text-white/70 hover:bg-white/10 hover:text-white dark:text-dark-200 dark:hover:bg-surface-hover"
              data-testid="settings-save-bar-discard"
              @click="discardAllSettings"
            >
              {{ t('admin.settings.discardChanges') }}
            </button>
            <button type="submit" :disabled="saving || discarding" class="btn btn-primary">
              <Icon
                name="loader"
                size="sm"
                :animate-on-hover="false"
                v-if="saving"
                class="h-4 w-4 animate-spin"
              />
              {{ saving ? t('admin.settings.saving') : t('admin.settings.saveSettings') }}
            </button>
          </SettingsSaveBar>
        </template>
      </form>

      <!-- Provider dialogs own nested forms, so they remain siblings of the settings form and cannot submit its drafts. -->
      <PaymentProviderDialog
        v-if="providerDialogOpened"
        :ref="payment.providerDialogRef"
        :show="showProviderDialog"
        :saving="providerSaving"
        :testing="providerTesting"
        :editing="editingProvider"
        :all-key-options="providerKeyOptions"
        :enabled-key-options="enabledProviderKeyOptions"
        :all-payment-types="allPaymentTypes"
        :redirect-label="t('admin.settings.payment.easypayRedirect')"
        @close="showProviderDialog = false"
        @save="handleSaveProvider"
        @test="handleTestProviderDraft"
      />
      <ConfirmDialog
        :show="showDeleteProviderDialog"
        :title="t('admin.settings.payment.deleteProvider')"
        :message="t('admin.settings.payment.deleteProviderConfirm')"
        :confirm-text="t('common.delete')"
        danger
        @confirm="handleDeleteProvider"
        @cancel="showDeleteProviderDialog = false"
      />
      <TotpStepUpDialog :controller="settingsStepUp" />
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { vContentReveal } from '@/directives/contentReveal'
import { defineAsyncComponent, ref, reactive, computed, onMounted, watch, nextTick } from 'vue'
import SettingsSkeleton from './settings/SettingsSkeleton.vue'
import SettingsSaveBar from '@/components/common/settings/SettingsSaveBar.vue'
import { useDirtyTracker } from '@/composables/useDirtyTracker'
import {
  provideSettingsSaveRegistry,
  type SettingsSaveTarget,
} from '@/composables/useSettingsSaveRegistry'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'
import ProviderIcon from '@/components/common/ProviderIcon.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { useAppStore } from '@/stores/app'
import { createSettingsForm } from './settings/settingsState'
import {
  useNavigationSettings,
  type SettingsTab,
  type GatewaySection,
} from './settings/useNavigationSettings'
import { useGatewaySettings } from './settings/useGatewaySettings'
import { useEmailSettings } from './settings/useEmailSettings'
import { useSecuritySettings } from './settings/useSecuritySettings'
import { useGeneralSettings } from './settings/useGeneralSettings'
import { usePaymentSettings } from './settings/usePaymentSettings'
import { useUsersSettings } from './settings/useUsersSettings'
import { useAgreementSettings } from './settings/useAgreementSettings'
import { useFeaturesSettings } from './settings/useFeaturesSettings'
import { useIdentitySettings } from './settings/useIdentitySettings'
import { useWebSearchSettings } from './settings/useWebSearchSettings'
import { createSettingsPayload } from './settings/settingsPayload'
import { createSettingsHydration } from './settings/settingsHydration'
import { useSettingsPersistence } from './settings/settingsPersistence'

/**
 * SettingsView.vue composes the administrator settings tabs and registers their
 * page-level save targets in a fixed order. One reactive bulk draft supplies all
 * domain controllers, while dedicated endpoint drafts retain independent dirty
 * snapshots. Controllers start during root setup, including feature polling for
 * an initial Features tab; editable panels mount after the bulk loader finishes.
 *
 * Tab modules load and mount on first visit, then remain mounted while hidden,
 * retaining drafts and child save registrations. Auxiliary endpoints load for
 * their visited sections and capture separate clean snapshots. The bulk target
 * includes changed search configuration and registers before the eight dedicated
 * targets and mounted child targets. Payment dialogs stay
 * outside the root form because their submissions belong to immediate provider
 * operations. The provider editor first loads on opening and remains mounted for
 * its closing transition and later resets. The page delegates bulk persistence
 * ordering to settingsPersistence.ts.
 */
// Panel modules load when their visited containers first mount; page controllers
// retain the shared drafts and register the page's save operations during setup.
const GatewayPolicySettings = defineAsyncComponent(
  () => import('./settings/GatewayPolicySettings.vue'),
)
const SecuritySettings = defineAsyncComponent(() => import('./settings/SecuritySettings.vue'))
const IdentitySettings = defineAsyncComponent(() => import('./settings/IdentitySettings.vue'))
const UserDefaultsSettings = defineAsyncComponent(
  () => import('./settings/UserDefaultsSettings.vue'),
)
const GatewayForwardingSettings = defineAsyncComponent(
  () => import('./settings/GatewayForwardingSettings.vue'),
)
const GeneralSettings = defineAsyncComponent(() => import('./settings/GeneralSettings.vue'))
const AgreementSettings = defineAsyncComponent(() => import('./settings/AgreementSettings.vue'))
const FeatureSettings = defineAsyncComponent(() => import('./settings/FeatureSettings.vue'))
const PaymentSettings = defineAsyncComponent(() => import('./settings/PaymentSettings.vue'))
const EmailSettings = defineAsyncComponent(() => import('./settings/EmailSettings.vue'))
const BackupSettings = defineAsyncComponent(() => import('./settings/BackupSettings.vue'))

// The provider editor stays outside the settings form, and its first opening
// admits the asynchronous component before the controller initializes its draft.
const PaymentProviderDialog = defineAsyncComponent(
  () => import('@/components/admin/payment/PaymentProviderDialog.vue'),
)

// Page services supply translated feedback and the shared reactive settings draft
// used by the domain controllers and their bulk persistence coordinator.
const { t } = useI18n()

const appStore = useAppStore()

const form = createSettingsForm()

/**
 * Navigation exposes the selected tabs and DOM references used to focus and scroll their buttons.
 */
const navigation = useNavigationSettings()

const {
  settingsTabs,
  activeTab,
  gatewaySections,
  activeGatewaySection,
  selectSettingsTab,
  handleSettingsTabKeydown,
  selectGatewaySection,
  handleGatewaySectionKeydown,
  scrollActiveSettingsTabIntoView,
  scrollActiveGatewaySectionIntoView,
} = navigation

// Visited panels retain their controls and drafts after first use. Separate gateway
// membership prevents unrelated protocol editors from mounting on the general tab.
const visitedTabs = reactive(new Set<SettingsTab>([activeTab.value]))
const visitedGatewaySections = reactive(new Set<GatewaySection>())
const initializedSections = new Set<string>()

// Domain controllers share selected fields of form and retain their own transient
// editor state, auxiliary loading indicators, and endpoint-specific save actions.
const general = useGeneralSettings(form)
const { tablePageSizeOptionsInput, loadHomeFeaturedModelOptions } = general

const agreement = useAgreementSettings(form)

const security = useSecuritySettings(form, (...keys) => markSettingsClean(...keys))
const {
  registrationEmailSuffixWhitelistTags,
  panelRateLimitForm,
  loadPanelRateLimitSettings,
  savePanelRateLimitSettings,
} = security

const identity = useIdentitySettings(form)

const users = useUsersSettings(form)
const { authSourceDefaults, loadSubscriptionPlans } = users

const features = useFeaturesSettings(form, activeTab)
const { loadCreativeModelCandidates } = features

const gateway = useGatewaySettings(form, (...keys) => markSettingsClean(...keys))
const {
  ollamaCloudUsageForm,
  overloadCooldownForm,
  openAI403CooldownForm,
  rateLimit429CooldownForm,
  streamTimeoutForm,
  rectifierForm,
  loadOllamaCloudUsageSettings,
  saveOllamaCloudUsageSettings,
  loadOverloadCooldownSettings,
  saveOverloadCooldownSettings,
  loadOpenAI403CooldownSettings,
  saveOpenAI403CooldownSettings,
  loadRateLimit429CooldownSettings,
  saveRateLimit429CooldownSettings,
  loadStreamTimeoutSettings,
  saveStreamTimeoutSettings,
  loadRectifierSettings,
  saveRectifierSettings,
} = gateway

const email = useEmailSettings(form)

const webSearch = useWebSearchSettings(() => markSettingsClean('webSearch'))

const { webSearchConfig, loadWebSearchConfig, saveWebSearchConfig } = webSearch

/**
 * Bulk conversion and persistence use concrete domain actions, keeping validation separate from ordered endpoint writes.
 */
const buildPayload = createSettingsPayload(form, {
  general,
  agreement,
  security,
  identity,
  users,
  features,
  gateway,
})
const hydration = createSettingsHydration(form, { general, security, users, email })
const { loading, loadFailed, settingsStepUp, loadSettings, saveSettings } = useSettingsPersistence({
  buildPayload,
  ...hydration,
  saveWebSearchConfig,
  isWebSearchDirty: () => isSettingsDirty('webSearch'),
  preparePayload: features.ensureCreativeModelCandidates,
  markSettingsClean: (...keys) => markSettingsClean(...keys),
  afterLoad: () => {
    scrollActiveSettingsTabIntoView()
    scrollActiveGatewaySectionIntoView()
  },
})
/**
 * Payment provider operations can request the completed bulk save action after their immediate provider write succeeds.
 */
const payment = usePaymentSettings(form, saveSettings)

const {
  allPaymentTypes,
  providerSaving,
  providerTesting,
  showProviderDialog,
  showDeleteProviderDialog,
  editingProvider,
  providerKeyOptions,
  enabledProviderKeyOptions,
  loadProviders,
  handleSaveProvider,
  handleTestProviderDraft,
  handleDeleteProvider,
} = payment

// providerDialogOpened retains the editor after its first opening so BaseDialog
// can finish closing and the controller can reset the same instance on reopening.
const providerDialogOpened = ref(false)
watch(showProviderDialog, (show) => {
  if (show) providerDialogOpened.value = true
})

// The first open can precede the asynchronous editor instance. Populate its draft
// when the ref arrives, using the latest requested provider if loading was delayed.
watch(payment.providerDialogRef, (dialog) => {
  if (!dialog || !showProviderDialog.value) return
  if (editingProvider.value) {
    dialog.loadProvider(editingProvider.value)
  } else {
    dialog.reset(enabledProviderKeyOptions.value[0]?.value || 'easypay')
  }
})

/**
 * Save and discard activity disable the floating controls until their corresponding registry operation finishes.
 */
const saving = ref(false)

const discarding = ref(false)

// Bulk and search drafts have separate snapshots so a successful bulk write can
// become clean when search fails. Usage resets write immediately, so quota_used
// is excluded from the search configuration snapshot.
const { isDirty: isSettingsDirty, markClean: markSettingsClean } = useDirtyTracker({
  settings: () => ({
    form,
    authSourceDefaults,
    registrationEmailSuffixWhitelist: registrationEmailSuffixWhitelistTags.value,
    tablePageSizeOptions: tablePageSizeOptionsInput.value,
  }),
  webSearch: () => ({
    enabled: webSearchConfig.enabled,
    providers: webSearchConfig.providers.map(({ quota_used: _quotaUsed, ...provider }) => provider),
  }),
  overloadCooldown: () => overloadCooldownForm,
  openAI403Cooldown: () => openAI403CooldownForm,
  rateLimit429Cooldown: () => rateLimit429CooldownForm,
  streamTimeout: () => streamTimeoutForm,
  rectifier: () => rectifierForm,
  ollamaCloudUsage: () => ollamaCloudUsageForm,
  panelRateLimit: () => panelRateLimitForm,
})

// The registry is provided during root setup, before any child settings panel
// mounts and registers its own targets. Insertion order determines save order.
const settingsSaveRegistry = provideSettingsSaveRegistry()

/**
 * Root targets register bulk with search first, followed by dedicated endpoint drafts in their established save order.
 */
const settingsSaveTargets: Array<[string, SettingsSaveTarget]> = [
  [
    'settings',
    {
      dirty: computed(() => isSettingsDirty('settings') || isSettingsDirty('webSearch')),
      save: saveSettings,
      discard: async () => {
        await loadSettings({ silent: true })
        if (visitedGatewaySections.has('anthropic')) await loadWebSearchConfig()
      },
    },
  ],
  [
    'overloadCooldown',
    {
      dirty: computed(() => isSettingsDirty('overloadCooldown')),
      save: saveOverloadCooldownSettings,
      discard: loadOverloadCooldownSettings,
    },
  ],
  [
    'openAI403Cooldown',
    {
      dirty: computed(() => isSettingsDirty('openAI403Cooldown')),
      save: saveOpenAI403CooldownSettings,
      discard: loadOpenAI403CooldownSettings,
    },
  ],
  [
    'rateLimit429Cooldown',
    {
      dirty: computed(() => isSettingsDirty('rateLimit429Cooldown')),
      save: saveRateLimit429CooldownSettings,
      discard: loadRateLimit429CooldownSettings,
    },
  ],
  [
    'streamTimeout',
    {
      dirty: computed(() => isSettingsDirty('streamTimeout')),
      save: saveStreamTimeoutSettings,
      discard: loadStreamTimeoutSettings,
    },
  ],
  [
    'rectifier',
    {
      dirty: computed(() => isSettingsDirty('rectifier')),
      save: saveRectifierSettings,
      discard: loadRectifierSettings,
    },
  ],
  [
    'ollamaCloudUsage',
    {
      dirty: computed(() => isSettingsDirty('ollamaCloudUsage')),
      save: saveOllamaCloudUsageSettings,
      discard: loadOllamaCloudUsageSettings,
    },
  ],
  [
    'panelRateLimit',
    {
      dirty: computed(() => isSettingsDirty('panelRateLimit')),
      save: savePanelRateLimitSettings,
      discard: loadPanelRateLimitSettings,
    },
  ],
]

/**
 * Register these targets before rendering children so their own registration lifecycle appends them after every root target.
 */
for (const [key, target] of settingsSaveTargets) {
  settingsSaveRegistry.registry.register(key, target)
}

/**
 * discardAllSettings reloads dirty targets through the shared save registry.
 * The activity flag disables general-panel image editors before reload starts,
 * invalidating their pending reads even when the saved image has not changed.
 * The flag remains set until the registry's aggregate promise settles.
 * Failed reloads also wait for the remaining targets before controls are enabled,
 * so no outstanding restoration can race with a newly selected image.
 */
async function discardAllSettings() {
  discarding.value = true
  try {
    // Propagate disabled state before selecting dirty targets or restoring values;
    // pending image callbacks must not overwrite the snapshot returned by this reload.
    await nextTick()
    await settingsSaveRegistry.discardDirty()
  } finally {
    discarding.value = false
  }
}

/**
 * saveAllSettings submits dirty registry targets and shows one success message
 * when every selected target succeeds. A clean form submission, including Enter
 * inside a control, still invokes the bulk and search save action.
 */
async function saveAllSettings() {
  saving.value = true
  try {
    const ok = settingsSaveRegistry.dirty.value
      ? await settingsSaveRegistry.saveDirty()
      : await saveSettings()
    if (ok) {
      appStore.showSuccess(t('admin.settings.settingsSaved'))
    }
  } finally {
    saving.value = false
  }
}

/**
 * loadActiveSettingsSection initializes the selected tab's auxiliary data once.
 * Visit markers are published before mounting its controls, and the initialization
 * set prevents navigation from replacing unsaved drafts with another server read.
 * Dedicated discard actions remain responsible for deliberate refreshes. Gateway
 * sections have independent markers because their settings use separate endpoints;
 * bulk fields already share the page's loaded draft regardless of which editor is
 * visible. The controller and visit sets live until this settings page unmounts.
 */
function loadActiveSettingsSection() {
  const tab = activeTab.value
  visitedTabs.add(tab)
  const section = activeGatewaySection.value
  if (tab === 'gateway') visitedGatewaySections.add(section)
  const key = tab === 'gateway' ? `gateway:${section}` : tab
  if (initializedSections.has(key)) return
  initializedSections.add(key)
  switch (key) {
    case 'general':
      void loadHomeFeaturedModelOptions()
      break
    case 'users':
      void loadSubscriptionPlans()
      break
    case 'security':
      void loadPanelRateLimitSettings()
      break
    case 'features':
      void loadCreativeModelCandidates()
      break
    case 'payment':
      void loadProviders()
      break
    case 'gateway:general':
      void loadOverloadCooldownSettings()
      void loadRateLimit429CooldownSettings()
      void loadStreamTimeoutSettings()
      void loadRectifierSettings()
      break
    case 'gateway:openai':
      void loadOpenAI403CooldownSettings()
      break
    case 'gateway:anthropic':
      void loadWebSearchConfig()
      break
    case 'gateway:ollamaCloud':
      void loadOllamaCloudUsageSettings()
      break
  }
}
watch([activeTab, activeGatewaySection], loadActiveSettingsSection)
// Bulk loading controls the initial skeleton; auxiliary data belongs to the active
// section so entering this page does not fetch every editor's independent settings.
onMounted(() => {
  void loadSettings()
  loadActiveSettingsSection()
})
</script>

<style scoped>
/* The sticky shell fills the gap above its tabs with page background. Its shadow
   extends beyond both rounded edges so scrolled cards stay covered underneath. */
.settings-tabs-sticky {
  @apply sticky z-20 -mx-2 px-2;
  top: calc(var(--header-h) + 1rem);
  background: var(--page-bg);
  box-shadow: 0 -1rem 0 var(--page-bg);
}

.settings-tabs-shell {
  @apply -mx-1 rounded-surface border border-gray-200 bg-surface p-1 dark:border-dark-600/70;
  /* The inset edge and lower shadow separate the floating tab shell from scrolling cards. */
  box-shadow:
    0 1px 0 rgb(255 255 255 / 0.9) inset,
    0 10px 24px -16px rgb(15 23 42 / 0.28);
}

.settings-tabs-scroll,
.gateway-section-tabs-scroll {
  @apply overflow-x-auto rounded-control;
  -ms-overflow-style: none;
  scrollbar-width: none;
  scroll-padding-inline: 0.5rem;
}

.settings-tabs-scroll::-webkit-scrollbar,
.gateway-section-tabs-scroll::-webkit-scrollbar {
  display: none;
}

/* Gateway section buttons share the sticky container with the top-level navigation row. */
.gateway-section-tabs-scroll {
  @apply mt-1 border-t border-gray-100 pt-1 dark:border-dark-700;
}

.settings-tabs,
.gateway-section-tabs {
  @apply flex min-w-max items-center gap-1;
}

/*
 * Both tab rows use the sidebar link states: a borderless control-radius item that
 * tints on hover and becomes a solid primary block when selected; a selected item
 * keeps its colors under the pointer. Icons inherit the label color so hover and
 * selection recolor them together.
 */
.settings-tab,
.gateway-section-tab {
  @apply flex h-9 shrink-0 items-center justify-center gap-1.5 whitespace-nowrap rounded-control px-3 text-sm font-medium text-ink-ui outline-none transition-colors duration-fast ease-standard;
  @apply hover:bg-surface-hover hover:text-primary-700 dark:hover:text-primary-500;
}

.settings-tab {
  @apply min-w-[6.75rem];
}

.gateway-section-tab {
  @apply min-w-[7.75rem];
}

.settings-tab:focus-visible,
.gateway-section-tab:focus-visible {
  @apply ring-2 ring-primary-500/40;
}

.settings-tab-active,
.gateway-section-tab-active {
  @apply bg-primary-100 text-primary-700 hover:bg-primary-100 dark:bg-primary-500/8 dark:text-primary-500 dark:hover:bg-primary-500/8;
}

.settings-tab-icon {
  @apply flex h-7 w-7 shrink-0 items-center justify-center;
}

.gateway-section-tab-icon {
  @apply flex h-5 w-5 shrink-0 items-center justify-center;
}

.settings-tab-label {
  @apply min-w-0 overflow-hidden text-ellipsis whitespace-nowrap leading-none;
}

.gateway-section-tab-label {
  @apply min-w-0 whitespace-nowrap leading-none;
}

@media (min-width: 768px) {
  .settings-tabs,
  .gateway-section-tabs {
    @apply min-w-full;
  }

  .settings-tab {
    @apply min-w-0 flex-1 basis-0 overflow-hidden px-2 text-[13px];
  }

  .settings-tab-icon {
    @apply h-6 w-6;
  }

  .gateway-section-tab {
    @apply min-w-0 flex-1 basis-0;
  }
}

.gateway-settings-content {
  /* The extra 9.25rem accounts for the sticky offset, both tab rows, and the
     clearance below the navigation when its first gateway card scrolls into view. */
  scroll-margin-top: calc(var(--header-h) + 9.25rem);
}
</style>

<style>
/* Global dark selectors reach the theme ancestor above this component in production builds. */
.dark .settings-tabs-shell {
  /* A brighter border separates the dark sticky shell from the cards beneath its shadow. */
  border-color: theme('borderColor.dark.500');
  box-shadow:
    0 1px 0 rgb(255 255 255 / 0.06) inset,
    0 12px 28px -14px rgb(0 0 0 / 0.8);
}
</style>
