import { describe, expect, test } from 'vitest';
import { hasAcceptedFeatureTerms, promptToQueryAccess } from '@/lib/feature-terms';


const acceptedAtLocalNoon = (year: number, monthIndex: number, day: number) =>
  new Date(year, monthIndex, day, 12).toISOString();

const acceptedOnRevision = { featureId: 'prompt-to-query', lastAcceptedAt: acceptedAtLocalNoon(2026, 8, 1) };
const acceptedBeforeRevision = { featureId: 'prompt-to-query', lastAcceptedAt: acceptedAtLocalNoon(2026, 7, 31) };
const enabledFeature = { id: 'prompt-to-query', enabled: true };

describe('hasAcceptedFeatureTerms', () => {
  test('that terms accepted on the day the terms were revised count as accepted', () => {
    expect(hasAcceptedFeatureTerms({ acceptedFeatureTerms: [acceptedOnRevision] }, 'prompt-to-query')).toBe(true);
  });

  test('that terms accepted before the terms were revised do not count as accepted', () => {
    expect(hasAcceptedFeatureTerms({ acceptedFeatureTerms: [acceptedBeforeRevision] }, 'prompt-to-query')).toBe(false);
  });

  test('that terms accepted for the AI feature do not count as accepted for Prompt-to-Query', () => {
    const acceptance = { ...acceptedOnRevision, featureId: 'ai' };
    expect(hasAcceptedFeatureTerms({ acceptedFeatureTerms: [acceptance] }, 'prompt-to-query')).toBe(false);
  });

  test('that an acceptance without an acceptance date does not count as accepted', () => {
    expect(
      hasAcceptedFeatureTerms({ acceptedFeatureTerms: [{ featureId: 'prompt-to-query' }] }, 'prompt-to-query'),
    ).toBe(false);
  });

  test('that an acceptance with an acceptance date that is not a date does not count as accepted', () => {
    const acceptance = { featureId: 'prompt-to-query', lastAcceptedAt: 'not a date' };
    expect(hasAcceptedFeatureTerms({ acceptedFeatureTerms: [acceptance] }, 'prompt-to-query')).toBe(false);
  });
});

describe('promptToQueryAccess', () => {
  test('that an organization with Prompt-to-Query enabled and its current terms accepted has it available', () => {
    expect(promptToQueryAccess({ features: [enabledFeature], acceptedFeatureTerms: [acceptedOnRevision] })).toBe(
      'available',
    );
  });

  test('that an organization with Prompt-to-Query enabled but its terms not accepted needs the terms accepted', () => {
    expect(promptToQueryAccess({ features: [enabledFeature], acceptedFeatureTerms: [] })).toBe('terms-not-accepted');
  });

  test('that an organization with Prompt-to-Query enabled but only terms accepted before their revision needs the terms accepted', () => {
    expect(promptToQueryAccess({ features: [enabledFeature], acceptedFeatureTerms: [acceptedBeforeRevision] })).toBe(
      'terms-not-accepted',
    );
  });

  test('that an organization with the Prompt-to-Query terms accepted but the feature disabled does not have it available', () => {
    const features = [{ id: 'prompt-to-query', enabled: false }];
    expect(promptToQueryAccess({ features, acceptedFeatureTerms: [acceptedOnRevision] })).toBe('unavailable');
  });

  test('that an organization without the Prompt-to-Query feature does not have it available', () => {
    expect(promptToQueryAccess({ features: [], acceptedFeatureTerms: [acceptedOnRevision] })).toBe('unavailable');
  });
});
