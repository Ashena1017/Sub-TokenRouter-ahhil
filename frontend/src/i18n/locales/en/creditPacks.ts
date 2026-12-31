// creditPacks.ts supplies English labels for credit pack sales, grants and usage.
// The assignment dialog distinguishes the plan's issuance limit from the buyer's
// personal allowance and explains when resets affect lifetime credit.

export default {
  standard: 'Subscriptions',
  title: 'Credit packs',
  description:
    'Automatic billing uses eligible credit before other subscriptions and your balance. Balance-only keys and keys pinned to a subscription skip this credit.',
  windows:
    'Each pack has separate limits. Packs expiring soonest are used first. Weekly usage resets every 7 days from activation or the last manual weekly reset. Daily and monthly limits reset at midnight each day and on the first of each month in the site time zone. Total credit does not reset automatically.',
  adminDescription:
    'Purchases and administrator grants count toward issuance, even after expiry or revocation. Editing or unlisting a plan leaves existing packs unchanged.',
  granted: 'Assigned by an administrator',
  issuer: 'Assigned by admin #{id}',
  paid: 'Balance purchase',
  revoked: 'Revoked',
  assignHint:
    'Grants take effect immediately and use one issuance slot. The user keeps their balance and personal purchase allowance.',
  used: 'Used',
  resetConfirm:
    'Reset daily, weekly and monthly usage for {user} on "{name}"? Lifetime usage stays unchanged by default.',
  resetTotal: 'Also clear lifetime usage and restore the full credit amount',
  chooseCard: 'Choose a reset card',
  weeklyCard: 'Weekly reset card',
  fullCard: 'Full plan reset card',
  weeklyEffect:
    'Reset weekly usage and start a new 7-day period. Daily, monthly and lifetime usage stay unchanged.',
  cardRegular: 'Reset daily, weekly and monthly usage on this subscription.',
  cardWindows:
    'Reset daily, weekly and monthly usage and keep lifetime credit pack usage unchanged.',
  cardFull: 'Reset daily, weekly, monthly and lifetime usage and restore the full credit amount.',
  useCard: 'Use reset card',
  useCardConfirm:
    'Use "{type}" for "{target}"? {effect} This spends one card and cannot be undone.',
  noUsage: 'There is no usage to reset. You can keep this card for later.',
  cardUnavailable: 'This card has already been used or has expired.',
  cardFailed: 'Could not confirm the result. Refresh to check your cards and quotas.',
  resetDone: 'Quotas reset: {subscriptions} subscriptions and {credit_packs} credit packs.',
  revokeConfirm:
    'Revoke "{name}" for {user}? This stops spending immediately. It does not refund a purchase or return issuance or purchase slots.',
  restoreConfirm: 'Restore "{name}" for {user} with its existing expiration date and usage?',
  loadFailed: 'Some plans could not load. Refresh to try again.',
  balance: 'Account balance',
  owned: 'Purchased plans',
  shop: 'Available plans',
  empty: 'No plans are on sale right now.',
  emptyAdmin: 'Create a credit pack plan to let users buy packs with their balance.',
  create: 'Create credit pack',
  edit: 'Edit credit pack',
  name: 'Plan name',
  price: 'Price',
  total: 'Total credit',
  daily: 'Daily limit',
  weekly: 'Weekly limit (7 days)',
  monthly: 'Monthly limit',
  days: 'Valid for (days)',
  validity: 'Valid for {days} days',
  purchaseLimit: 'Purchases per user',
  issuanceLimit: 'Total issuance limit',
  issued: 'Issued {count} / {total}',
  remaining: '{count} left',
  purchased: 'Purchased {count} / {total}',
  limitsHint:
    'Use 0 for no limit. Administrator grants count toward total issuance and leave personal purchase limits unchanged.',
  groups: 'Eligible groups',
  groupsHintBuyer:
    'Check that you can use an eligible group. Buying a pack does not grant access to new groups.',
  allGroups: 'All authorized groups',
  groupsHint:
    'Leave empty for all authorized groups. Purchasing a pack does not grant group access.',
  unlimited: 'Unlimited',
  enabled: 'Listed',
  disabled: 'Unlisted',
  enable: 'List for sale',
  available: 'Available now',
  cumulative: 'Lifetime quota',
  totalRemaining: 'Remaining credit',
  today: 'Used today',
  week: 'Used this week',
  weeklyReset: 'Weekly quota resets {date}',
  month: 'Used this month',
  starts: 'From {date}',
  expires: 'Expires {date}',
  expired: 'Expired',
  exhausted: 'Used up',
  capped: 'Period limit reached',
  buy: 'Buy with balance',
  confirmTitle: 'Buy this plan?',
  confirm:
    'Spend {price} from your balance to buy “{name}” with {total} in credit for {days} days. The pack takes effect immediately.',
  soldOut: 'Sold out',
  limitReached: 'Purchase limit reached',
  insufficient: 'Insufficient balance',
  changed: 'The plan has changed. Refresh and try again.',
  missingGroup: 'A selected group is unavailable. Choose another group.',
  unavailableGroup: 'Unavailable group',
  invalid:
    'Enter a name and duration. Total credit must exceed the price. Use up to eight decimal places.',
  underIssued: 'The total cannot be below the number already issued. Enter 0 to remove the cap.',
  saved: 'Credit pack saved',
  success: 'Your credit pack is active.',
  failed: 'The operation did not finish. Refresh to see the current status before retrying.',
}
