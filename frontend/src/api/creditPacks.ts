import { apiClient } from './client'
import { executeIdempotent } from './idempotency'

// creditPacks.ts reads the buyer's offers and issued grants and submits a
// purchase against its displayed revision. Ambiguous retries reuse the same
// actor-scoped purchase ID. Manual grants identify their source without exposing
// the administrator's account to recipients.

// CreditPackTerms lists the sale terms copied to each issued pack. A zero
// limit leaves that period uncapped, including the seven-day allowance.
interface CreditPackTerms {
  id: number
  name: string
  price: number
  total: number
  daily_limit: number
  weekly_limit: number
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

// CreditPack is one metered grant in the signed-in user's catalog. The next
// weekly reset appears when the grant has a weekly limit and the next period
// starts before expiry.
export interface CreditPack extends CreditPackTerms {
  granted?: boolean // Issued by an administrator.
  revoked_at?: string // Time of manual revocation.
  plan_id: number
  starts_at: string
  expires_at: string
  used: number
  daily_used: number
  weekly_used: number
  weekly_reset_at?: string
  monthly_used: number
  available: number
}

// ResetCard carries the target and deadline set at issuance. The card type
// selects the counters, and the grant kind identifies its single target catalog.
export interface ResetCard {
  id: number // Single-use card number.
  card_type: 'weekly' | 'full' // Granted period reset selection.
  kind: 'subscription' | 'credit_pack' // Target grant catalog.
  grant_id: number // Positive target grant identifier.
  plan_name: string // Displayed target label.
  reset_total: boolean // Restores lifetime credit.
  issued_at: string // Inclusive issuance timestamp.
  expires_at: string // Exclusive expiration timestamp.
}

// QuotaResetResult reports the number of updated grants from each catalog.
export interface QuotaResetResult {
  subscriptions: number // Regular subscriptions reset.
  credit_packs: number // Credit packs reset.
}

// getCreditPacks loads offers, issued packs and the account's unspent reset cards.
export async function getCreditPacks() {
  const { data } = await apiClient.get<{
    plans: CreditPackPlan[]
    packs: CreditPack[]
    reset_cards: ResetCard[]
  }>('/subscriptions/credit-packs')
  return data
}

// useResetCard confirms consumption of one card. The server resolves the recipient
// from the session and reads the target and lifetime permission from that card.
export async function useResetCard(id: number) {
  const { data } = await apiClient.post<QuotaResetResult>(`/subscriptions/reset-cards/${id}/use`, {
    confirm: true,
  })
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
