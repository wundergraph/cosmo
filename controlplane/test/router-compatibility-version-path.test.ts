import { describe, expect, test } from 'vitest';
import { getRouterCompatibilityVersionPath } from '../src/core/composition/composer.js';

describe('getRouterCompatibilityVersionPath', () => {
  test('that version 1 keeps the original un-versioned path', () => {
    expect(getRouterCompatibilityVersionPath('1')).toBe('');
  });

  test('that higher versions use the v-prefixed path the CDN handler and the router request', () => {
    expect(getRouterCompatibilityVersionPath('2')).toBe('v2/');
  });
});
