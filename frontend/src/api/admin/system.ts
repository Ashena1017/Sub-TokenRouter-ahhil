import { apiClient } from '../client'
import { buildGatewayUrl } from '@/api/url'
import {
  executeIdempotent,
  fingerprintIdempotencyPayload,
  IDEMPOTENCY_KEY_HEADER,
} from '../idempotency'

/**
 * system.ts requests release metadata and supervised maintenance operations.
 * Update preparation uses a fifteen-minute download budget while the serving
 * process remains available. Accepted operations return persistent identities
 * and narrow status capabilities for observation through process replacement.
 *
 * The authenticated API provides program and revenue-repair state. A separate
 * proxy route can reach the supervisor during the business serving gap, and its
 * capability grants read access to one operation. Callers report completion
 * from readiness state, keep data repair progress separate, and retain failures
 * for the administrator instead of converting lost connections into success.
 */

/**
 * ReleaseInfo contains the release title, notes, publication timestamp and
 * browser URL shown by update views.
 */
export interface ReleaseInfo {
  name: string // Human-readable display name.
  body: string // Published release notes.
  published_at: string // Recorded published at.
  html_url: string // Recorded html url.
}

/**
 * VersionInfo pairs current and available versions with cached-check state and
 * optional release details or warnings.
 */
export interface VersionInfo {
  current_version: string // Recorded current version.
  current_commit?: string // Running source commit.
  target_commit?: string // Published source commit.
  latest_version: string // Recorded latest version.
  has_update: boolean // Recorded has update.
  release_info?: ReleaseInfo // Recorded release info.
  cached: boolean // Cached version-check result.
  warning?: string // Server advisory message.
  build_type: string // "source" for manual builds, "release" for CI builds
}

/**
 * checkUpdates retrieves the server version comparison and available release
 * details. The default uses ordinary checking; force true adds the string true
 * query flag to request a refreshed check.
 */
export async function checkUpdates(force = false): Promise<VersionInfo> {
  const { data } = await apiClient.get<VersionInfo>('/admin/system/check-updates', {
    params: force ? { force: 'true' } : undefined,
  })
  return data
}

/**
 * UpdateResult reports the server's binary-update message and whether a service
 * restart is required. Managed handoffs carry their durable update state.
 */
export interface UpdateResult {
  message: string // Server-provided result message.
  need_restart: boolean // Recorded need restart.
  update?: ManagedUpdate // Durable supervisor handoff.
}

/** ManagedUpdate describes one durable operation and its read-only status capability. */
export interface ManagedUpdate {
  id: string // Durable operation identity.
  phase: string // Current supervisor phase.
  started_at: string // Original acceptance timestamp.
  updated_at: string // Last transition timestamp.
  token?: string // Read-only operation capability.
  error?: string // Recorded failure description.
  target: { version: string; commit: string } // Selected build identity.
  sha256: string // Fixed executable digest.
}

/** RevenueRepair describes the independent fixed-window historical repair job. */
export interface RevenueRepair {
  phase: string // Durable processing phase.
  paused: boolean // Subsequent batches paused.
  processed: number // Committed source rows.
  start_at: string // Inclusive repair endpoint.
  end_at: string // Exclusive repair endpoint.
  last_error: string // Most recent failure.
}

/** MaintenanceStatus combines independent program and historical-data progress. */
export interface MaintenanceStatus {
  update: ManagedUpdate // Durable program operation.
  revenue?: RevenueRepair // Independent historical repair.
  process_id: number // Current serving process.
}

/** getMaintenanceStatus reads durable state through the authenticated administrator API. */
export async function getMaintenanceStatus(): Promise<MaintenanceStatus> {
  const { data } = await apiClient.get<MaintenanceStatus>('/admin/system/update-status', {
    timeout: 5000,
  })
  return data
}

/** getSupervisorStatus reads the independent updater during the business serving gap.
 * Supply the capability obtained through administrator authentication. The proxy
 * endpoint returns only this operation's redacted state and accepts no commands.
 */
export async function getSupervisorStatus(token: string): Promise<ManagedUpdate> {
  const response = await fetch(buildGatewayUrl('/__tokenrouter/update-status'), {
    headers: { 'X-Update-Token': token },
    cache: 'no-store',
    signal: AbortSignal.timeout(5000),
  })
  if (!response.ok) throw new Error('Update status is temporarily unavailable')
  return response.json()
}

/** pauseRevenueRepair changes admission for subsequent batches of the fixed repair window.
 * The active short batch may finish before pause takes effect. Resuming retains
 * the existing cursor and never expands the historical repair window.
 */
export async function pauseRevenueRepair(paused: boolean): Promise<MaintenanceStatus> {
  const { data } = await apiClient.put<MaintenanceStatus>('/admin/system/revenue-backfill', {
    paused,
  })
  return data
}

/**
 * RollbackVersionInfo describes one eligible rollback release with publication
 * time and browser URL.
 */
export interface RollbackVersionInfo {
  version: string // Reported version identifier.
  published_at: string // Recorded published at.
  html_url: string // Recorded html url.
}

/**
 * getRollbackVersions retrieves the server's allowed rollback versions preceding
 * the current release.
 */
export async function getRollbackVersions(): Promise<{
  versions: RollbackVersionInfo[] // Eligible rollback releases.
}> {
  const { data } = await apiClient.get<{
    versions: RollbackVersionInfo[] // Eligible rollback releases.
  }>('/admin/system/rollback-versions')
  return data
}

/**
 * UPDATE_REQUEST_TIMEOUT_MS allows fifteen minutes for binary downloads used by
 * update and targeted rollback requests, which can exceed the shared
 * thirty-second request budget.
 */
const UPDATE_REQUEST_TIMEOUT_MS = 15 * 60 * 1000

/**
 * performUpdate requests download and installation of the latest server
 * version. It uses the fifteen-minute update timeout and returns the result
 * message with the server's restart requirement.
 */
export async function performUpdate(): Promise<UpdateResult> {
  return executeIdempotent(
    {
      scope: 'admin:system-update',
      keyPrefix: 'system-update',
      operationKey: 'latest',
    },
    async (idempotencyKey) => {
      const { data } = await apiClient.post<UpdateResult>('/admin/system/update', undefined, {
        timeout: UPDATE_REQUEST_TIMEOUT_MS,
        headers: { [IDEMPOTENCY_KEY_HEADER]: idempotencyKey },
      })
      return data
    },
  )
}

/**
 * rollback requests restoration of a selected release or the local backup
 * binary. A nonempty version is sent as the target; omission sends no body, and
 * the request uses the fifteen-minute update download timeout.
 */
export async function rollback(version?: string): Promise<UpdateResult> {
  return executeIdempotent(
    {
      scope: 'admin:system-rollback',
      keyPrefix: 'system-rollback',
      operationKey: version ? fingerprintIdempotencyPayload(version) : 'backup',
    },
    async (idempotencyKey) => {
      const { data } = await apiClient.post<UpdateResult>(
        '/admin/system/rollback',
        version ? { version } : undefined,
        {
          timeout: UPDATE_REQUEST_TIMEOUT_MS,
          headers: { [IDEMPOTENCY_KEY_HEADER]: idempotencyKey },
        },
      )
      return data
    },
  )
}

/**
 * restartService restarts the service and returns the server result.
 */
export async function restartService(): Promise<{
  message: string // Server-provided result message.
}> {
  return executeIdempotent(
    {
      scope: 'admin:system-restart',
      keyPrefix: 'system-restart',
      operationKey: 'service',
    },
    async (idempotencyKey) => {
      const { data } = await apiClient.post<{
        message: string // Server-provided result message.
      }>('/admin/system/restart', undefined, {
        headers: { [IDEMPOTENCY_KEY_HEADER]: idempotencyKey },
      })
      return data
    },
  )
}

/**
 * probeServiceHealth sends an uncached GET probe to /health during post-update
 * or post-restart readiness polling, returning true only on a 2xx response.
 */
export async function probeServiceHealth(): Promise<boolean> {
  const response = await fetch(buildGatewayUrl('/health'), {
    method: 'GET',
    cache: 'no-cache',
  })
  return response.ok
}
