<template>
  <div v-if="available.length" class="mt-1.5 space-y-1">
    <div class="flex flex-wrap gap-1">
      <button
        v-for="image in available"
        :key="image.index"
        type="button"
        class="btn btn-secondary btn-sm"
        :title="t('usage.imageDownloadExpires', { time: formatDateTimeToMinute(image.expires) })"
        :disabled="pending.has(image.index)"
        @click.stop="download(image.index)"
      >
        <Icon name="download" size="sm" />
        {{ pending.has(image.index) ? t('usage.downloadingImage') : t('usage.downloadImage') }}
        <span v-if="imageCount > 1">{{ image.index }}</span>
      </button>
    </div>
    <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('usage.imageRetention') }}</p>
  </div>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watchEffect } from 'vue'
import { useI18n } from 'vue-i18n'
import { usageAPI } from '@/api/usage'
import Icon from '@/components/icons/Icon.vue'
import { useAppStore } from '@/stores/app'
import { downloadBlob } from '@/utils/download'
import { formatDateTimeToMinute } from '@/utils/format'

/**
 * UsageImageDownloads.vue shows saved outputs in the generating user's history.
 * Each image expires independently. The next deadline updates the row even when
 * the user leaves the table open, and the server checks access on every download.
 */

/** props carries one usage row and its server-provided image deadlines. */
const props = defineProps<{
  usageId: number
  imageCount: number
  downloads: Record<string, string>
}>()

const { t } = useI18n()
const appStore = useAppStore()
const pending = reactive(new Set<number>())
const now = ref(Date.now())

/** available keeps the original output numbers when an earlier image has expired. */
const available = computed(() =>
  Object.entries(props.downloads)
    .map(([index, expires]) => ({ index: Number(index), expires }))
    .filter((image) => Date.parse(image.expires) > now.value),
)

/** Reschedule the nearest deadline when the row changes or an image expires. */
watchEffect((cleanup) => {
  if (!available.value.length) return
  const deadline = Math.min(...available.value.map((image) => Date.parse(image.expires)))
  const timer = window.setTimeout(
    () => {
      now.value = Date.now()
    },
    Math.max(0, deadline - Date.now()),
  )
  cleanup(() => window.clearTimeout(timer))
})

/** download prevents duplicate clicks while the selected image is in flight. */
async function download(index: number) {
  if (pending.has(index)) return
  pending.add(index)
  try {
    const blob = await usageAPI.downloadImage(props.usageId, index)
    const extension = blob.type === 'image/jpeg' ? 'jpg' : blob.type.split('/')[1]
    downloadBlob(blob, `image-${props.usageId}-${index}.${extension}`)
  } catch {
    appStore.showError(t('usage.imageDownloadFailed'))
  } finally {
    pending.delete(index)
  }
}
</script>
