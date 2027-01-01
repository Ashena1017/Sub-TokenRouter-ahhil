<template>
  <div
    v-if="operation?.id || repair"
    class="mb-3 space-y-2 rounded-control border border-gray-200 p-3 text-sm dark:border-gray-700"
    aria-live="polite"
  >
    <template v-if="operation?.id">
      <p class="font-medium">{{ programLabel }}</p>
      <p class="text-xs tabular-nums"
        >{{ operation.target.version }} · {{ operation.target.commit.slice(0, 8) }}</p
      >
      <p v-if="busy" class="text-xs">{{ chinese ? '已用时' : 'Elapsed' }} {{ elapsed }}s</p>
      <p v-if="disconnected" class="text-xs">{{
        chinese ? '正在重新连接更新状态…' : 'Reconnecting to update status…'
      }}</p>
      <p v-if="operation.error" class="break-words text-xs text-red-600 dark:text-red-400">{{
        operation.error
      }}</p>
    </template>
    <template v-if="repair">
      <p>{{ chinese ? '历史数据补齐' : 'Historical repair' }}: {{ repairLabel }}</p>
      <p class="text-xs tabular-nums"
        >{{ repair.processed.toLocaleString() }} {{ chinese ? '条已处理' : 'rows processed' }}</p
      >
      <p class="text-xs">{{ formatTime(repair.start_at) }} ~ {{ formatTime(repair.end_at) }}</p>
      <p v-if="repair.last_error" class="break-words text-xs text-red-600 dark:text-red-400">{{
        repair.last_error
      }}</p>
      <button
        v-if="repair.phase !== 'done'"
        class="btn btn-secondary w-full"
        :disabled="changingRepair || busy"
        @click="toggleRepair"
      >
        {{
          repair.paused
            ? chinese
              ? '继续补齐'
              : 'Resume repair'
            : chinese
              ? '暂停补齐'
              : 'Pause repair'
        }}
      </button>
    </template>
    <p v-if="controlError" class="text-xs text-red-600 dark:text-red-400">{{ controlError }}</p>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  getMaintenanceStatus,
  getSupervisorStatus,
  pauseRevenueRepair,
  type ManagedUpdate,
  type RevenueRepair,
} from '@/api/admin/system'

// ManagedUpdateStatus.vue follows a durable program operation independently of
// historical revenue repair. The authenticated API supplies a narrow status
// capability, which the browser retains across navigation while an update is
// active. A reverse proxy can route capability reads directly to the supervisor
// during the interval when the business process is unavailable.
//
// Program completion comes from supervisor readiness, and repair progress comes
// from its separate database cursor. Network errors retain the last observed
// phase and display reconnection rather than success. One owned timer schedules
// refreshes; unmount stops future work. Completed operations clear their stored
// capability before a requested page reload, preventing repeated reloads when
// the new application's assets mount this component again.

// Component state retains the latest program and data observations independently
// so an unavailable source cannot erase successful observations from the other.
const operation = ref<ManagedUpdate>()
const repair = ref<RevenueRepair>()
const disconnected = ref(false)
const changingRepair = ref(false)
const controlError = ref('')
const now = ref(Date.now())
const { locale } = useI18n()
const chinese = computed(() => locale.value.startsWith('zh'))
const busy = computed(
  () =>
    !!operation.value &&
    ['queued', 'draining', 'preparing', 'starting', 'recovering', 'needs_attention'].includes(
      operation.value.phase,
    ),
)
const elapsed = computed(
  () =>
    Math.max(0, Math.floor((now.value - Date.parse(operation.value?.started_at || '')) / 1000)) ||
    0,
)
const repairLabel = computed(() =>
  repair.value?.paused
    ? chinese.value
      ? '已暂停'
      : 'Paused'
    : repair.value?.phase === 'done'
      ? chinese.value
        ? '已完成'
        : 'Completed'
      : chinese.value
        ? '后台处理中'
        : 'Running in background',
)
const programLabel = computed(() => {
  const labels: Record<string, string[]> = {
    queued: ['已准备，等待切换', 'Prepared, awaiting switch'],
    draining: ['等待请求与结算收尾', 'Draining requests and settlement'],
    preparing: ['准备必要数据库结构', 'Preparing required database structure'],
    starting: ['启动新版并等待就绪', 'Starting and awaiting readiness'],
    completed: ['服务已更新', 'Service updated'],
    recovering: ['恢复兼容版本', 'Recovering compatible build'],
    recovered: ['更新未完成，已恢复兼容版本', 'Update failed; compatible build restored'],
    failed: ['更新已取消，原服务继续运行', 'Update cancelled; previous service running'],
    needs_attention: ['更新需要处理', 'Update needs attention'],
  }
  return labels[operation.value?.phase || '']?.[chinese.value ? 0 : 1] || ''
})

// The pending capability is scoped to this browser tab. Timer ownership and the
// disposed flag stop late responses from restarting work after component removal.
const storageKey = 'tokenrouter:pending-update'
let timer: ReturnType<typeof setTimeout> | undefined
let disposed = false
let reloadOnCompletion = false
let refreshing = false
// generation rejects responses started before a newer handoff changed ownership.
let generation = 0

/** retainOperation keeps optional navigation recovery from interrupting live observation.
 * Browser privacy settings may reject storage access. The in-memory operation
 * remains authoritative for the mounted component when persistence is unavailable.
 */
function retainOperation(value?: ManagedUpdate) {
  try {
    if (value) sessionStorage.setItem(storageKey, JSON.stringify(value))
    else sessionStorage.removeItem(storageKey)
  } catch {
    /* Live observation remains available when browser persistence is blocked. */
  }
}

/** formatTime renders fixed repair endpoints using the administrator's local timezone. */
function formatTime(value: string): string {
  return new Date(value).toLocaleString()
}

/** follow retains a newly accepted operation before beginning progress observation.
 * Call after the update API accepts its handoff. Persistence precedes polling so
 * a page reload can recover observation if the serving connection disappears.
 */
function follow(value: ManagedUpdate) {
  generation++
  operation.value = value
  reloadOnCompletion = true
  retainOperation(value)
  if (timer) clearTimeout(timer)
  void refresh()
}

/** refresh merges independent observations and schedules the next owned poll.
 * Unmount suppresses late results. A failed network request keeps the last
 * program phase and never turns a readiness timeout into apparent success.
 *
 * The supervisor endpoint is preferred for an active capability, while the
 * authenticated API refreshes repair progress when the application is available.
 * Terminal program state clears persistence before any reload is triggered.
 * Data repair can continue after that reload using its database cursor, so its
 * completion is not a prerequisite for reporting restored service.
 */
async function refresh() {
  if (disposed || refreshing) return
  refreshing = true
  const owner = generation
  try {
    let observed = false
    const prior = operation.value
    if (prior?.token && busy.value) {
      try {
        const state = await getSupervisorStatus(prior.token)
        if (disposed || owner !== generation) return
        if (state.id === prior.id) {
          operation.value = { ...state, token: prior.token }
          observed = true
        }
      } catch {
        /* The administrator API can still supply state when this proxy route is absent. */
      }
    }
    try {
      const status = await getMaintenanceStatus()
      if (disposed || owner !== generation) return
      operation.value = status.update
      repair.value = status.revenue
      observed = true
    } catch {
      /* A serving gap leaves the independently observed program phase intact. */
    }
    if (disposed || owner !== generation) return
    disconnected.value = !observed
    now.value = Date.now()
    if (operation.value?.id && !busy.value) {
      retainOperation()
      if (reloadOnCompletion && operation.value.phase === 'completed') {
        reloadOnCompletion = false
        window.location.reload()
        return
      }
      reloadOnCompletion = false
    } else if (busy.value && operation.value?.token) {
      retainOperation(operation.value)
    }
  } finally {
    refreshing = false
    if (!disposed) timer = setTimeout(() => void refresh(), busy.value ? 2000 : 10000)
  }
}

/** toggleRepair pauses or resumes subsequent batches and displays command failures.
 * The current batch can finish before the server accepts the change. Repeated
 * clicks remain disabled until the command has returned its updated state.
 */
async function toggleRepair() {
  if (!repair.value || changingRepair.value) return
  changingRepair.value = true
  controlError.value = ''
  try {
    const status = await pauseRevenueRepair(!repair.value.paused)
    if (!disposed) repair.value = status.revenue
  } catch (error) {
    if (!disposed) controlError.value = error instanceof Error ? error.message : String(error)
  } finally {
    changingRepair.value = false
  }
}

onMounted(() => {
  try {
    const saved = sessionStorage.getItem(storageKey)
    if (saved) {
      const parsed = JSON.parse(saved) as ManagedUpdate
      if (parsed.id && parsed.token && typeof parsed.target?.commit === 'string') {
        operation.value = parsed
        reloadOnCompletion = true
      }
    }
  } catch {
    retainOperation()
  }
  void refresh()
})
onBeforeUnmount(() => {
  disposed = true
  if (timer) clearTimeout(timer)
})
defineExpose({ follow, busy })
</script>
