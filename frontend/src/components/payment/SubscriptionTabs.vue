<template>
  <div v-segmented class="segmented gap-1" role="tablist">
    <button
      v-for="tab in ['standard', 'title'] as const"
      :key="tab"
      type="button"
      role="tab"
      :aria-selected="packs === (tab === 'title')"
      class="segmented-item flex h-8 items-center justify-center px-4 text-sm"
      :class="{ 'segmented-item-active': packs === (tab === 'title') }"
      @click="packs = tab === 'title'"
    >
      {{ t(`creditPacks.${tab}`) }}
    </button>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { vSegmented } from '@/directives/segmented'

// SubscriptionTabs.vue switches the administrator's plan editor between online
// subscriptions and balance-funded plans. Each editor manages its own sale terms.

const packs = defineModel<boolean>({ required: true })
const { t } = useI18n()
</script>
