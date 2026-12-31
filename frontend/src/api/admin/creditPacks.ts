import { apiClient } from '../client'
import type { CreditPackPlan } from '../creditPacks'

// creditPacks.ts sends editable sales terms and the revision last read by the
// administrator. Issued and purchased counts belong to the server.

const endpoint = '/admin/subscriptions/credit-packs'

export async function listCreditPackPlans() {
  const { data } = await apiClient.get<CreditPackPlan[]>(endpoint)
  return data
}

export async function saveCreditPackPlan(plan: CreditPackPlan) {
  const body = {
    name: plan.name.trim(),
    revision: plan.revision,
    price: plan.price,
    total: plan.total,
    daily_limit: plan.daily_limit,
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
