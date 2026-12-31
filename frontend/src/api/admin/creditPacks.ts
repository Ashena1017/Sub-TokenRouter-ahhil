import { apiClient } from '../client'
import type { CreditPackPlan, QuotaResetResult, ResetCard } from '../creditPacks'
import {
  executeIdempotent,
  fingerprintIdempotencyPayload,
  IDEMPOTENCY_KEY_HEADER,
} from '../idempotency'
import type { PaginatedResponse } from '../common.types'
import type { UserSubscription } from '../subscriptions.types'

// creditPacks.ts sends editable sales terms and the revision last read by the
// administrator. The combined grant list identifies each record's source so the
// page can route updates even when different tables reuse the same numeric ID.
// The server controls issuance and purchase counts.

// The administrator pack endpoints distinguish plan editing from individual grant commands.
const endpoint = '/admin/subscriptions/credit-packs'

// SubscriptionRecord identifies a grant from either subscription system in the admin table.
export interface SubscriptionRecord extends UserSubscription {
  kind: 'subscription' | 'credit_pack' // Grant and plan namespace.
  plan_name: string // Issued pack or current subscription name.
  email: string // Current recipient email.
  username: string // Current recipient username.
  assigned_by: number | null // Issuing administrator when recorded.
  total: number // Lifetime pack credit.
  used: number // Consumed lifetime credit.
  available: number // Currently usable credit.
}

// PackChange pairs each action with the fields accepted by the pack endpoint.
type PackChange =
  | { action: 'reset'; reset_total: boolean }
  | { action: 'validity'; days: number }
  | { action: 'revoke' | 'restore' }

// listSubscriptionRecords requests a single sorted page across both grant sources.
// A plan filter always includes its namespace. The caller can abort this request
// when a later filter or page selection supersedes it.
export async function listSubscriptionRecords(
  params: {
    page: number
    page_size: number
    status?: string
    user_id?: number
    kind?: SubscriptionRecord['kind']
    plan_id?: number
    sort_by: string
    sort_order: 'asc' | 'desc'
  },
  signal: AbortSignal,
) {
  const { data } = await apiClient.get<PaginatedResponse<SubscriptionRecord>>(
    '/admin/subscriptions/records',
    { params, signal },
  )
  return data
}

// assignCreditPack sends the selected revision and duration. Retrying an ambiguous
// response reuses the same command key for that exact recipient and grant.
export function assignCreditPack(userID: number, plan: CreditPackPlan, days: number) {
  const body = { user_id: userID, plan_id: plan.id, revision: plan.revision, validity_days: days }
  return submitPackCommand('assign', body)
}

// manageCreditPack sends the issued pack ID rather than the plan ID.
export function manageCreditPack(id: number, change: PackChange) {
  return submitPackCommand(`${id}/manage`, change)
}

// resetAllQuotas sends a confirmed site-wide command independent of the table filters.
// A retry of the same reset mode reuses its pending operation key.
export function resetAllQuotas(resetTotal: boolean) {
  return executeIdempotent(
    { scope: 'admin:subscriptions:reset-all', operationKey: resetTotal ? 'full' : 'windows' },
    async (key) => {
      const { data } = await apiClient.post<QuotaResetResult>(
        '/admin/subscriptions/reset-all-quotas',
        { confirm: true, reset_total: resetTotal },
        { headers: { [IDEMPOTENCY_KEY_HEADER]: key } },
      )
      return data
    },
  )
}

// issueResetCards requires an explicit site-wide selection or a source-qualified
// grant. Each target, card type and lifetime permission has a distinct retry
// identity so an interrupted submission cannot redirect a later grant.
export function issueResetCards(
  target: 'all' | Pick<SubscriptionRecord, 'kind' | 'id'>,
  cardType: ResetCard['card_type'],
  resetTotal: boolean,
) {
  const body = {
    confirm: true,
    ...(target === 'all' ? { kind: 'all' } : { kind: target.kind, grant_id: target.id }),
    card_type: cardType,
    reset_total: cardType === 'full' && resetTotal,
  }
  return executeIdempotent(
    { scope: 'admin:subscriptions:issue-cards', operationKey: fingerprintIdempotencyPayload(body) },
    async (key) => {
      const { data } = await apiClient.post<{ issued: number }>(
        '/admin/subscriptions/reset-cards',
        body,
        {
          headers: { [IDEMPOTENCY_KEY_HEADER]: key },
        },
      )
      return data
    },
  )
}

// submitPackCommand includes the target path in the pending command identity.
// Equal changes on different grants therefore receive independent retry keys.
function submitPackCommand(path: string, body: object) {
  return executeIdempotent(
    { scope: 'admin:credit-pack', operationKey: fingerprintIdempotencyPayload({ path, body }) },
    (key) =>
      apiClient.post(`${endpoint}/${path}`, body, { headers: { [IDEMPOTENCY_KEY_HEADER]: key } }),
  )
}

export async function listCreditPackPlans() {
  const { data } = await apiClient.get<CreditPackPlan[]>(endpoint)
  return data
}

// saveCreditPackPlan sends the editable terms of one revision. The server
// maintains the issue and purchase counts and snapshots the period limits when
// a buyer or administrator obtains a grant.
export async function saveCreditPackPlan(plan: CreditPackPlan) {
  const body = {
    name: plan.name.trim(),
    revision: plan.revision,
    price: plan.price,
    total: plan.total,
    daily_limit: plan.daily_limit,
    weekly_limit: plan.weekly_limit,
    monthly_limit: plan.monthly_limit,
    validity_days: plan.validity_days,
    purchase_limit: plan.purchase_limit,
    issuance_limit: plan.issuance_limit,
    group_ids: plan.group_ids,
    enabled: plan.enabled,
  }
  if (plan.id) return apiClient.put(`${endpoint}/${plan.id}`, body)
  return apiClient.post(endpoint, body)
}
