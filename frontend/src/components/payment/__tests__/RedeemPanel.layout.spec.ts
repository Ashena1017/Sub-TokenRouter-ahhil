import { describe, expect, it } from 'vitest'
import ts from 'typescript'
import {
  attribute,
  classes,
  directive,
  nodes,
  parseScript,
  parseVue,
} from '@/__tests__/helpers/sourceSyntax'

// RedeemPanel.layout.spec.ts checks the order of the code form, history, and active
// subscriptions in a single column. The column fits beside online checkout and keeps
// pagination outside the scrollable history list.

// Element ownership and parsed expressions identify the rendered regions while
// allowing source formatting to change independently of responsive layout rules.
const view = parseVue('components/payment/RedeemPanel.vue')

// templateExpressions collects interpolation and directive expressions from the
// template ownership tree. Recursing through element children includes visible
// translation calls even when no directive is attached to their containing tag.
function templateExpressions(children: NonNullable<typeof view.template>['children']): string[] {
  return children.flatMap((child) => {
    if (child.type === 5 && child.content.type === 4) return [child.content.content]
    if (child.type !== 1) return []
    return [
      ...child.props.flatMap((prop) =>
        prop.type === 7 && prop.exp?.type === 4 ? [prop.exp.content] : [],
      ),
      ...templateExpressions(child.children),
    ]
  })
}

describe('RedeemPanel responsive layout', () => {
  // The combined page owns the shell and account benefits. History scrolls independently
  // on desktop, while the form and subscriptions retain their natural order.
  it('stacks the redemption cards and keeps pagination outside the history list', () => {
    expect(
      view.elements.some((element) => ['AppLayout', 'UserIdentityBenefits'].includes(element.tag)),
    ).toBe(false)
    expect(
      view.elements
        .filter((element) => element.tag === 'section')
        .map((element) => attribute(element, 'data-testid')),
    ).toEqual(['redeem-panel', 'redeem-history', 'redeem-subscriptions'])
    const history = view.elements.find(
      (element) => attribute(element, 'data-testid') === 'redeem-history',
    )!
    expect(
      history.children.some(
        (child) => child.type === 1 && classes(child).includes('lg:overflow-y-auto'),
      ),
    ).toBe(true)
    expect(history.children.some((child) => child.type === 1 && child.tag === 'Pagination')).toBe(
      true,
    )
    expect(view.elements.some((element) => classes(element).includes('mx-auto'))).toBe(false)
    const historyList = view.elements.find((element) => element.tag === 'ul')!
    const classValues = nodes(
      parseScript(directive(historyList, 'bind', 'class')!),
      ts.isStringLiteral,
    ).flatMap((node) => node.text.split(/\s+/))
    expect(classValues).toEqual(
      expect.arrayContaining(['divide-y', 'divide-black/6', 'px-4', 'sm:px-6']),
    )
  })

  // The subscription card links to the full catalog and reuses the account usage list.
  it('keeps the subscription list and link to all plans', () => {
    const subscriptions = view.elements.find(
      (element) => attribute(element, 'data-testid') === 'redeem-subscriptions',
    )!
    expect(view.elements.some((element) => attribute(element, 'to') === '/subscriptions')).toBe(
      true,
    )
    expect(
      subscriptions.children.some(
        (child) => child.type === 1 && child.tag === 'SubscriptionUsageList',
      ),
    ).toBe(true)
  })

  // Redemption guidance and contact settings are absent from the account workflow.
  // The template and script therefore contain no references that would restore those supplementary sections.
  it('omits supplementary redeem guidance', () => {
    const expressions = templateExpressions(view.template!.children)
    const literals = [
      ...nodes(view.script, ts.isStringLiteral).map((node) => node.text),
      ...expressions.flatMap((expression) =>
        nodes(parseScript(expression), ts.isStringLiteral).map((node) => node.text),
      ),
    ]
    expect(literals).not.toContain('redeem.redeemCodeHint')
    expect(literals).not.toContain('redeem.aboutCodes')
    const identifiers = nodes(view.script, ts.isIdentifier).map((node) => node.text)
    expect(identifiers).not.toContain('contactInfo')
    expect(identifiers).not.toContain('authAPI')
  })
})
