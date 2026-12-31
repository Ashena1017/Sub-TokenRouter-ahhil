import { useI18n } from 'vue-i18n'
import { useBalanceDisplay } from '@/composables/useBalanceDisplay'

// useCreditPackDisplay.ts formats sale terms and quota counters in the configured
// balance unit. Offers and purchase confirmations preserve the plan's price precision.
// Purchased plans and administrative usage rows show up to four fractional digits.

// useCreditPackDisplay supplies localized amounts, limits and group labels to both catalogs.
export function useCreditPackDisplay() {
  const { t } = useI18n()
  const { formatBalanceAmount } = useBalanceDisplay()

  // amount keeps the precision of prices and limits shown before purchase.
  function amount(value: number) {
    return formatBalanceAmount(value, { maximumFractionDigits: 8 })
  }

  // quota rounds displayed usage, available credit and limits on issued plans.
  function quota(value: number | null | undefined) {
    return formatBalanceAmount(value, { maximumFractionDigits: 4 })
  }

  // limit displays zero as an unlimited allowance. Sale terms use the plan's
  // precision by default, while usage rows pass quota to match their counters.
  function limit(value: number, format = amount) {
    return value ? format(value) : t('creditPacks.unlimited')
  }

  // groups lists eligible names or the unrestricted group label.
  function groups(names: string[]) {
    return names.join(' / ') || t('creditPacks.allGroups')
  }

  return { amount, quota, limit, groups }
}
