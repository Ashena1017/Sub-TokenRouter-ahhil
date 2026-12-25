import { apiClient } from '../client'

// opsRuntime.ts reads process-local runtime measurements and bounded historical
// series for the administrator panel. Live polling and historical reads use
// separate requests so chart retention does not multiply database work.

/** RuntimePoint contains nullable measurements in the version-one metric order. */
export interface RuntimePoint {
  at: string // ISO 8601 sample or bucket timestamp
  values: (number | null)[] // fixed-order measurements with explicit gaps
}

/** RuntimePerformance combines a live observation with optional history buckets. */
export interface RuntimePerformance {
  enabled: boolean // Independent runtime collection enablement.
  current: RuntimePoint | null // fresh live sample or null
  points?: RuntimePoint[] // optional ordered historical bucket observations
  bucket_seconds: number // seconds
}

/** getRuntimePerformance fetches a bounded range or a live sample. The caller
 * owns cancellation and rejects stale responses when its selected range changes. */
export async function getRuntimePerformance(
  timeRange: string,
  history: boolean,
  signal?: AbortSignal,
): Promise<RuntimePerformance> {
  const { data } = await apiClient.get<RuntimePerformance>('/admin/ops/runtime-performance', {
    params: { time_range: timeRange, history },
    signal,
  })
  return data
}
