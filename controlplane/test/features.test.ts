import { describe, expect, test } from 'vitest';
import { effectiveFeature, featureRules } from '../src/core/features.js';
import { FeatureIds } from '../src/types/index.js';

type LimitFeatureId = {
  [K in FeatureIds]: (typeof featureRules)[K]['kind'] extends 'limit' ? K : never;
}[FeatureIds];

const unlimited = undefined;

function shown(limit: number | undefined) {
  return limit === unlimited ? 'unlimited' : String(limit);
}

/**
 * The limit every limit feature enforces in each case, written out by hand so that a mistake in one field of one
 * rule fails a test instead of being repeated in the expectation.
 */
const enforcedLimits: Record<
  LimitFeatureId,
  {
    unset: number | undefined;
    planWithoutLimit: number | undefined;
    negativeOne: number | undefined;
    zero: number | undefined;
    negativeTwo: number | undefined;
    disabledOverrideOfFive: number | undefined;
    disabledOverrideWithoutLimit: number | undefined;
    overrideOfFiveWithoutEnabled: number | undefined;
  }
> = {
  users: {
    unset: unlimited,
    planWithoutLimit: unlimited,
    negativeOne: unlimited,
    zero: unlimited,
    negativeTwo: -2,
    disabledOverrideOfFive: 5,
    disabledOverrideWithoutLimit: unlimited,
    overrideOfFiveWithoutEnabled: 5,
  },
  'federated-graphs': {
    unset: unlimited,
    planWithoutLimit: unlimited,
    negativeOne: unlimited,
    zero: unlimited,
    negativeTwo: -2,
    disabledOverrideOfFive: 5,
    disabledOverrideWithoutLimit: unlimited,
    overrideOfFiveWithoutEnabled: 5,
  },
  'feature-flags': {
    unset: unlimited,
    planWithoutLimit: unlimited,
    negativeOne: unlimited,
    zero: 0,
    negativeTwo: -2,
    disabledOverrideOfFive: 5,
    disabledOverrideWithoutLimit: unlimited,
    overrideOfFiveWithoutEnabled: 5,
  },
  plugins: {
    unset: 0,
    planWithoutLimit: 0,
    negativeOne: 0,
    zero: 0,
    negativeTwo: -2,
    disabledOverrideOfFive: 5,
    disabledOverrideWithoutLimit: 0,
    overrideOfFiveWithoutEnabled: 5,
  },
  'persisted-operations': {
    unset: 3000,
    planWithoutLimit: 3000,
    negativeOne: -1,
    zero: 0,
    negativeTwo: -2,
    disabledOverrideOfFive: 5,
    disabledOverrideWithoutLimit: 3000,
    overrideOfFiveWithoutEnabled: 5,
  },
  'analytics-retention': {
    unset: 7,
    planWithoutLimit: 7,
    negativeOne: -1,
    zero: 0,
    negativeTwo: -2,
    disabledOverrideOfFive: 5,
    disabledOverrideWithoutLimit: 7,
    overrideOfFiveWithoutEnabled: 5,
  },
  'tracing-retention': {
    unset: 7,
    planWithoutLimit: 7,
    negativeOne: -1,
    zero: 0,
    negativeTwo: -2,
    disabledOverrideOfFive: 5,
    disabledOverrideWithoutLimit: 7,
    overrideOfFiveWithoutEnabled: 5,
  },
  'changelog-retention': {
    unset: 7,
    planWithoutLimit: 7,
    negativeOne: -1,
    zero: 0,
    negativeTwo: -2,
    disabledOverrideOfFive: 5,
    disabledOverrideWithoutLimit: 7,
    overrideOfFiveWithoutEnabled: 5,
  },
  'breaking-change-retention': {
    unset: 7,
    planWithoutLimit: 7,
    negativeOne: -1,
    zero: 0,
    negativeTwo: -2,
    disabledOverrideOfFive: 5,
    disabledOverrideWithoutLimit: 7,
    overrideOfFiveWithoutEnabled: 5,
  },
  'field-pruning-grace-period': {
    unset: 0,
    planWithoutLimit: 0,
    negativeOne: -1,
    zero: 0,
    negativeTwo: -2,
    disabledOverrideOfFive: 5,
    disabledOverrideWithoutLimit: 0,
    overrideOfFiveWithoutEnabled: 5,
  },
  'trace-sampling-rate': {
    unset: 1,
    planWithoutLimit: 1,
    negativeOne: 1,
    zero: 1,
    negativeTwo: 1,
    disabledOverrideOfFive: 1,
    disabledOverrideWithoutLimit: 1,
    overrideOfFiveWithoutEnabled: 1,
  },
  'prompt-to-query': {
    unset: unlimited,
    planWithoutLimit: unlimited,
    negativeOne: 0,
    zero: 0,
    negativeTwo: 0,
    disabledOverrideOfFive: 5,
    disabledOverrideWithoutLimit: unlimited,
    overrideOfFiveWithoutEnabled: 5,
  },
  requests: {
    unset: unlimited,
    planWithoutLimit: unlimited,
    negativeOne: unlimited,
    zero: 0,
    negativeTwo: -2,
    disabledOverrideOfFive: 5,
    disabledOverrideWithoutLimit: unlimited,
    overrideOfFiveWithoutEnabled: 5,
  },
};

const limitFeatures = Object.entries(enforcedLimits).map(([id, limits]) => ({
  id: id as LimitFeatureId,
  ...limits,
}));

describe('effectiveFeature', () => {
  test('A flag feature with an enabled override is enabled by the override', () => {
    expect(effectiveFeature('rbac', { override: { enabled: true, limit: null } })).toEqual({
      id: 'rbac',
      enabled: true,
      limit: undefined,
      source: 'override',
    });
  });

  test('A flag feature with a disabled override is disabled by the override although the plan includes it', () => {
    expect(effectiveFeature('rbac', { override: { enabled: false, limit: null }, planFeature: {} })).toEqual({
      id: 'rbac',
      enabled: false,
      limit: undefined,
      source: 'override',
    });
  });

  test('A flag feature with an override whose enabled is null is disabled', () => {
    expect(effectiveFeature('rbac', { override: { enabled: null, limit: null } }).enabled).toBe(false);
  });

  test('A flag feature that the plan includes and no override sets is enabled by the plan', () => {
    expect(effectiveFeature('rbac', { planFeature: {} })).toEqual({
      id: 'rbac',
      enabled: true,
      limit: undefined,
      source: 'plan',
    });
  });

  test('A flag feature that neither an override nor the plan sets is disabled by default', () => {
    expect(effectiveFeature('rbac', {})).toEqual({
      id: 'rbac',
      enabled: false,
      limit: undefined,
      source: 'default',
    });
  });

  test('A limit feature that the plan sets and no override sets is enabled by the plan', () => {
    expect(effectiveFeature('federated-graphs', { planFeature: { limit: 5 } })).toEqual({
      id: 'federated-graphs',
      enabled: true,
      limit: 5,
      source: 'plan',
    });
  });

  test('A limit feature with an override limit takes the override limit instead of the plan limit', () => {
    expect(
      effectiveFeature('federated-graphs', { override: { enabled: true, limit: 50 }, planFeature: { limit: 5 } }),
    ).toEqual({ id: 'federated-graphs', enabled: true, limit: 50, source: 'override' });
  });

  test('A limit feature with an override whose limit is null takes the default limit instead of the plan limit', () => {
    expect(
      effectiveFeature('analytics-retention', { override: { enabled: true, limit: null }, planFeature: { limit: 30 } })
        .limit,
    ).toBe(7);
  });

  test('A limit feature that neither an override nor the plan sets is disabled by default', () => {
    expect(effectiveFeature('analytics-retention', {})).toEqual({
      id: 'analytics-retention',
      enabled: false,
      limit: 7,
      source: 'default',
    });
  });

  test('A limit feature with a disabled override is disabled by the override', () => {
    expect(effectiveFeature('users', { override: { enabled: false, limit: 3 } })).toMatchObject({
      enabled: false,
      source: 'override',
    });
  });

  test('The trace sampling rate is the rate an enabled override sets', () => {
    expect(effectiveFeature('trace-sampling-rate', { override: { enabled: true, limit: 0.5 } }).limit).toBe(0.5);
  });

  test('The trace sampling rate is the rate the plan sets', () => {
    expect(effectiveFeature('trace-sampling-rate', { planFeature: { limit: 0.1 } }).limit).toBe(0.1);
  });

  describe.each(limitFeatures)('The $id limit', (limits) => {
    test(`is ${shown(limits.unset)} when neither an override nor the plan sets it`, () => {
      expect(effectiveFeature(limits.id, {}).limit).toBe(limits.unset);
    });

    test(`is ${shown(limits.planWithoutLimit)} when the plan includes the feature without a limit`, () => {
      expect(effectiveFeature(limits.id, { planFeature: {} }).limit).toBe(limits.planWithoutLimit);
    });

    test(`is ${shown(limits.negativeOne)} when the plan sets it to -1`, () => {
      expect(effectiveFeature(limits.id, { planFeature: { limit: -1 } }).limit).toBe(limits.negativeOne);
    });

    test(`is ${shown(limits.negativeOne)} when an enabled override sets it to -1`, () => {
      expect(effectiveFeature(limits.id, { override: { enabled: true, limit: -1 } }).limit).toBe(limits.negativeOne);
    });

    test(`is ${shown(limits.zero)} when the plan sets it to 0`, () => {
      expect(effectiveFeature(limits.id, { planFeature: { limit: 0 } }).limit).toBe(limits.zero);
    });

    test(`is ${shown(limits.zero)} when an enabled override sets it to 0`, () => {
      expect(effectiveFeature(limits.id, { override: { enabled: true, limit: 0 } }).limit).toBe(limits.zero);
    });

    test(`is ${shown(limits.negativeTwo)} when the plan sets it to -2`, () => {
      expect(effectiveFeature(limits.id, { planFeature: { limit: -2 } }).limit).toBe(limits.negativeTwo);
    });

    test(`is ${shown(limits.disabledOverrideOfFive)} when a disabled override sets it to 5`, () => {
      expect(effectiveFeature(limits.id, { override: { enabled: false, limit: 5 } }).limit).toBe(
        limits.disabledOverrideOfFive,
      );
    });

    test(`is ${shown(limits.disabledOverrideWithoutLimit)} when a disabled override sets no limit`, () => {
      expect(effectiveFeature(limits.id, { override: { enabled: false, limit: null } }).limit).toBe(
        limits.disabledOverrideWithoutLimit,
      );
    });

    test(`is ${shown(limits.overrideOfFiveWithoutEnabled)} when an override whose enabled is null sets it to 5`, () => {
      expect(effectiveFeature(limits.id, { override: { enabled: null, limit: 5 } }).limit).toBe(
        limits.overrideOfFiveWithoutEnabled,
      );
    });
  });
});
