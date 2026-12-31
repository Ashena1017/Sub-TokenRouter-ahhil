import { useI18n } from 'vue-i18n'
import { useBalanceDisplay } from '@/composables/useBalanceDisplay'

// useCreditPackDisplay.ts formats the same amounts in plan listings, purchase
// confirmations and usage summaries. Counters retain two more digits than prices.

export function useCreditPackDisplay() {
  const { t } = useI18n()
  const { formatBalanceAmount } = useBalanceDisplay()

  function amount(value: number, digits = 8) {
    const fraction = value.toFixed(digits).replace(/0+$/, '').split('.')[1] ?? ''
    return formatBalanceAmount(value, { fractionDigits: Math.max(2, fraction.length) })
  }

  function limit(value: number) {
    return value ? amount(value) : t('creditPacks.unlimited')
  }

  function groups(names: string[]) {
    return names.join(' / ') || t('creditPacks.allGroups')
  }

  return { amount, limit, groups }
}
