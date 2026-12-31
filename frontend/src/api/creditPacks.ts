import { apiClient } from './client'
import { executeIdempotent } from './idempotency'

// creditPacks.ts reads the buyer's offers and issued grants and submits a
// purchase against its displayed revision. Ambiguous retries reuse the same
// actor-scoped purchase ID. Manual grants identify their source without exposing
// the administrator's account to recipients.

interface CreditPackTerms {
  id: number
  name: string
  price: number
  total: number
  daily_limit: number
  monthly_limit: number
  group_ids: number[]
  group_names: string[]
}

export interface CreditPackPlan extends CreditPackTerms {
  revision: number
  validity_days: number
  purchase_limit: number
  issuance_limit: number
  issued: number
  purchased: number
  enabled: boolean
}

// CreditPack is one metered grant in the signed-in user's catalog.
export interface CreditPack extends CreditPackTerms {
  granted?: boolean // Issued by an administrator.
  revoked_at?: string // Time of manual revocation.
  plan_id: number
  starts_at: string
  expires_at: string
  used: number
  daily_used: number
  monthly_used: number
  available: number
}

export async function getCreditPacks() {
  const { data } = await apiClient.get<{ plans: CreditPackPlan[]; packs: CreditPack[] }>(
    '/subscriptions/credit-packs',
  )
  return data
}

export function purchaseCreditPack(plan: CreditPackPlan) {
  return executeIdempotent(
    { scope: 'credit-pack', operationKey: `${plan.id}:${plan.revision}` },
    async (purchaseID) => {
      const { data } = await apiClient.post<{ id: number }>(
        '/subscriptions/credit-packs/purchase',
        {
          plan_id: plan.id,
          revision: plan.revision,
          purchase_id: purchaseID,
        },
      )
      return data
    },
  )
}

export function creditPackError(error: unknown): string {
  const reason = typeof error === 'object' && error && 'reason' in error ? error.reason : ''
  switch (reason) {
    case 'CREDIT_PACK_SOLD_OUT':
      return 'creditPacks.soldOut'
    case 'CREDIT_PACK_LIMIT':
      return 'creditPacks.limitReached'
    case 'CREDIT_PACK_CHANGED':
      return 'creditPacks.changed'
    case 'CREDIT_PACK_GROUP':
      return 'creditPacks.missingGroup'
    case 'CREDIT_PACK_INVALID':
      return 'creditPacks.invalid'
    case 'INSUFFICIENT_BALANCE':
      return 'creditPacks.insufficient'
    default:
      return 'creditPacks.failed'
  }
}
