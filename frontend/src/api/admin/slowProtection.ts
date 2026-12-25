import { apiClient } from '../client'

// slowProtection.ts reads and saves the global upstream protection policy.
// Configuration belongs to the provider list, while health consumers request
// bounded observations separately and own cancellation when their view closes.

/** SlowProtectionConfig describes administrator-calibrated global policy and supplier fault domains. */
export interface SlowProtectionConfig {
  mode: 'off' | 'observe' | 'automatic' // global saved intervention mode
  basic: boolean // apply policy to basic scheduling
  advanced: boolean // apply policy to advanced scheduling
  calibrated: boolean // administrator confirmed observation-based thresholds
  window_seconds: number // seconds
  min_samples: number // minimum completed comparable observations
  slow_ms: number // milliseconds
  slow_ratio: number // slow fraction from zero to one
  error_ratio: number // failure fraction from zero to one
  max_waiting: number // abnormal channel waiting concurrency
  sustain_seconds: number // seconds
  cooldown_seconds: number // seconds
  recovery_seconds: number // seconds
  max_attempts: number // total physical dispatch allowance
  wait_budget_seconds: number // seconds
  supplier_attempts: number // physical attempts per supplier domain
  extra_retries_per_minute: number // process-wide additional dispatch allowance
  // Each domain groups administrator-confirmed shared upstream infrastructure. Membership
  // identifies correlated failures while routing groups continue to determine eligibility.
  supplier_groups: {
    name: string // administrator-supplied unique domain name
    provider_ids: number[] // explicit provider domain members
  }[]
}

/** SlowCohort identifies comparable upstream observations without any request content. */
export interface SlowCohort {
  provider_id: number // selected physical provider identifier
  model: string // admitted routing model identity
  reasoning: string // observed request reasoning label
  size_band: number // body-size category zero through four
}

/** SlowHealth contains bounded scalar diagnostics for an enabled provider cohort. */
export interface SlowHealth {
  cohort: SlowCohort // comparable observed request attributes
  samples: number // completed observations within retention
  p95_ms: number | null // milliseconds or absent usable samples
  error_ratio: number // completed upstream failure fraction
  slow_ratio: number // completed slow first-output fraction
  timeout_ratio: number // timed out observation fraction
  waiting: number // active requests before useful output
  generating: number // active requests after useful output
  overdue: number // waits exceeding calibrated first-output threshold
  max_wait_ms: number // longest current first-output wait milliseconds
  max_content_gap_ms: number // accumulated physical reads between useful output
  max_network_idle_ms: number // maximum physical read milliseconds
  max_downstream_write_ms: number // maximum downstream delivery milliseconds
  original_weight: number // normalized protection multiplier baseline
  // factor describes the proposed restriction in observation mode. Automatic mode
  // applies it only to enabled strategies under their basic or advanced rules.
  factor: number // temporary relative protection multiplier
  reason: string // current health condition label
  supplier: string // explicit supplier domain name
  restricted: boolean // sustained restriction evidence currently qualified
}

/** SlowSnapshot combines one current policy with optional health and transition records. */
export interface SlowSnapshot {
  config: SlowProtectionConfig // persisted global protection policy
  health: SlowHealth[] // bounded eligible provider cohort observations
  // events contains recent transitions from the process ring, including proposed
  // observation actions. Server logging owns durable retention of those transitions.
  events: {
    at: string // ISO 8601 event timestamp
    cohort: SlowCohort // affected comparable request cohort
    mode: string // global mode when recorded
    action: string // transition category for display
    reason: string // diagnostic transition reason label
    factor: number // resulting proposed or applied multiplier
  }[]
}

/** getSlowProtection reads configuration or bounded health with caller-owned cancellation.
 * Health defaults to false for provider-list loads. A caller replacing its view
 * aborts the optional signal and rejects any stale completion after navigation. */
export async function getSlowProtection(
  health = false,
  signal?: AbortSignal,
): Promise<SlowSnapshot> {
  const { data } = await apiClient.get<SlowSnapshot>('/admin/providers/slow-protection', {
    params: { health },
    signal,
  })
  return data
}

/** saveSlowProtection persists one complete policy and returns the published configuration.
 * The editor submits its draft after explicit Save and publishes the returned policy
 * after success; validation or storage failures leave the saved server policy unchanged. */
export async function saveSlowProtection(
  config: SlowProtectionConfig,
): Promise<SlowProtectionConfig> {
  const { data } = await apiClient.put<SlowProtectionConfig>(
    '/admin/providers/slow-protection',
    config,
  )
  return data
}
