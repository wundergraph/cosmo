import { Feature, FeatureIds } from '../types/index.js';

/** A limit, or no limit at all. */
export type LimitValue = number | 'unlimited';

/**
 * How an on/off feature resolves.
 */
export interface FlagRule {
  kind: 'flag';
  /** Whether the feature is on when neither an override nor the plan sets it. */
  unset: boolean;
}

/**
 * How a limit feature resolves. Each field records what enforcement already did with that value before
 * these rules existed, so some combinations look odd on purpose. Nothing enforced the request limit, so its
 * rule is the only one chosen rather than recorded.
 */
export interface LimitRule {
  kind: 'limit';
  /** The limit when neither an override nor the plan sets one, or an override sets a null limit. */
  unset: LimitValue;
  /** What a limit of -1 means. `as-is` keeps -1 as an ordinary number. */
  negativeOne: LimitValue | 'as-is';
  /** What a limit of 0 means. */
  zero: LimitValue;
  /** What a negative limit other than -1 means. `as-is` keeps it as an ordinary number. */
  otherNegative: LimitValue | 'as-is';
  /** Whether a disabled override keeps its limit, or falls back to the unset limit. */
  disabledOverride: 'keeps-limit' | 'unset';
}

export type FeatureRule = FlagRule | LimitRule;

const flag = { kind: 'flag', unset: false } as const satisfies FlagRule;

const retention = {
  kind: 'limit',
  unset: 7,
  negativeOne: 'as-is',
  zero: 0,
  otherNegative: 'as-is',
  disabledOverride: 'keeps-limit',
} as const satisfies LimitRule;

/**
 * The rule for every feature. Enforcement reads a feature only through these rules, so a feature without
 * a rule does not compile.
 */
export const featureRules = {
  users: {
    kind: 'limit',
    unset: 'unlimited',
    negativeOne: 'unlimited',
    zero: 'unlimited',
    otherNegative: 'as-is',
    disabledOverride: 'keeps-limit',
  },
  'federated-graphs': {
    kind: 'limit',
    unset: 'unlimited',
    negativeOne: 'unlimited',
    zero: 'unlimited',
    otherNegative: 'as-is',
    disabledOverride: 'keeps-limit',
  },
  'feature-flags': {
    kind: 'limit',
    unset: 'unlimited',
    negativeOne: 'unlimited',
    zero: 0,
    otherNegative: 'as-is',
    disabledOverride: 'keeps-limit',
  },
  plugins: {
    kind: 'limit',
    unset: 0,
    negativeOne: 0,
    zero: 0,
    otherNegative: 'as-is',
    disabledOverride: 'keeps-limit',
  },
  'persisted-operations': {
    kind: 'limit',
    unset: 3000,
    negativeOne: 'as-is',
    zero: 0,
    otherNegative: 'as-is',
    disabledOverride: 'keeps-limit',
  },
  'analytics-retention': retention,
  'tracing-retention': retention,
  'changelog-retention': retention,
  'breaking-change-retention': retention,
  /** Graph pruning is available while the grace period is anything but 0 days. */
  'field-pruning-grace-period': {
    kind: 'limit',
    unset: 0,
    negativeOne: 'as-is',
    zero: 0,
    otherNegative: 'as-is',
    disabledOverride: 'keeps-limit',
  },
  'trace-sampling-rate': {
    kind: 'limit',
    unset: 1,
    negativeOne: 1,
    zero: 1,
    otherNegative: 1,
    disabledOverride: 'unset',
  },
  /** Nothing enforces the request limit in the control plane. */
  requests: {
    kind: 'limit',
    unset: 'unlimited',
    negativeOne: 'unlimited',
    zero: 0,
    otherNegative: 'as-is',
    disabledOverride: 'keeps-limit',
  },
  'prompt-to-query': {
    kind: 'limit',
    unset: 'unlimited',
    negativeOne: 0,
    zero: 0,
    otherNegative: 0,
    disabledOverride: 'keeps-limit',
  },
  ai: flag,
  'audit-log-streaming': flag,
  'cache-warmer': flag,
  'composition-ignore-external-keys': flag,
  'login-method-restrictions': flag,
  oidc: flag,
  proposals: flag,
  rbac: flag,
  scim: flag,
  security: flag,
  sso: flag,
  'subgraph-check-extensions': flag,
  support: flag,
  'split-config-loading': flag,
} as const satisfies { [K in FeatureIds]: FeatureRule };

export const featureIds = Object.keys(featureRules) as FeatureIds[];

type Rules = typeof featureRules;

/** The limit a feature can resolve to: a number for limit features its rule never makes unlimited. */
type EffectiveLimit<R extends FeatureRule> = R extends LimitRule
  ? 'unlimited' extends R['unset'] | R['negativeOne'] | R['zero'] | R['otherNegative']
    ? number | undefined
    : number
  : undefined;

/**
 * A feature as enforced for one organization.
 */
export interface EffectiveFeature<K extends FeatureIds = FeatureIds> {
  id: K;
  /**
   * Whether an override or the plan turns the feature on. Limit features are enforced by `limit` alone,
   * since a disabled override's limit still applies to most of them.
   */
  enabled: boolean;
  /** The enforced limit; `undefined` means unlimited. Always `undefined` for flag features. */
  limit: EffectiveLimit<Rules[K]>;
  source: 'override' | 'plan' | 'default';
}

export type EffectiveFeatures = { [K in FeatureIds]: EffectiveFeature<K> };

/** A row of `organization_features`. */
export interface FeatureOverride {
  enabled: boolean | null;
  limit: number | null;
}

/** `undefined` stands for no limit in an effective feature. */
function asEffectiveLimit(value: LimitValue): number | undefined {
  return value === 'unlimited' ? undefined : value;
}

function enforcedLimit(rule: LimitRule, limit: number | null | undefined): number | undefined {
  if (limit === null || limit === undefined) {
    return asEffectiveLimit(rule.unset);
  }
  if (limit === -1) {
    return rule.negativeOne === 'as-is' ? limit : asEffectiveLimit(rule.negativeOne);
  }
  if (limit === 0) {
    return asEffectiveLimit(rule.zero);
  }
  if (limit < 0) {
    return rule.otherNegative === 'as-is' ? limit : asEffectiveLimit(rule.otherNegative);
  }
  return limit;
}

/**
 * Resolves a feature from the organization's override and its plan's entry. An override replaces the plan's
 * entry entirely, so an override with a null limit falls back to the rule's unset limit, not to the plan's.
 */
export function effectiveFeature<K extends FeatureIds>(
  id: K,
  sources: { override?: FeatureOverride; planFeature?: Pick<Feature, 'limit'> },
): EffectiveFeature<K> {
  return untypedEffectiveFeature(id, sources) as EffectiveFeature<K>;
}

function untypedEffectiveFeature(
  id: FeatureIds,
  sources: { override?: FeatureOverride; planFeature?: Pick<Feature, 'limit'> },
): { id: FeatureIds; enabled: boolean; limit: number | undefined; source: EffectiveFeature['source'] } {
  const rule: FeatureRule = featureRules[id];
  const { override, planFeature } = sources;

  if (rule.kind === 'flag') {
    if (override) {
      return { id, enabled: override.enabled === true, limit: undefined, source: 'override' };
    }
    if (planFeature) {
      return { id, enabled: true, limit: undefined, source: 'plan' };
    }
    return { id, enabled: rule.unset, limit: undefined, source: 'default' };
  }

  if (override) {
    const enabled = override.enabled === true;
    const limit =
      !enabled && rule.disabledOverride === 'unset'
        ? asEffectiveLimit(rule.unset)
        : enforcedLimit(rule, override.limit);
    return { id, enabled, limit, source: 'override' };
  }
  if (planFeature) {
    return { id, enabled: true, limit: enforcedLimit(rule, planFeature.limit), source: 'plan' };
  }
  return { id, enabled: false, limit: asEffectiveLimit(rule.unset), source: 'default' };
}

/** Every feature, resolved from the organization's overrides and its plan's entries. See {@link effectiveFeature}. */
export function effectiveFeatures(
  planFeatures: Map<string, Pick<Feature, 'limit'>>,
  overrides: Map<string, FeatureOverride>,
): EffectiveFeatures {
  return Object.fromEntries(
    featureIds.map((id) => [
      id,
      effectiveFeature(id, { override: overrides.get(id), planFeature: planFeatures.get(id) }),
    ]),
  ) as EffectiveFeatures;
}
