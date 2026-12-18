import { describe, expect, test } from 'vitest';
import { excludesLoadStats } from '../src/components/playground/trace-view-utils';

describe('excludesLoadStats', () => {
  test.each([
    { 'X-Wg-Trace': 'exclude_load_stats' },
    { 'x-wg-trace': ['true', 'exclude_load_stats'] },
    { 'X-WG-TRACE': 'true', 'x-wg-trace': 'exclude_load_stats' },
  ])('finds the exact option in %j', (headers) => {
    expect(excludesLoadStats(JSON.stringify(headers))).toBe(true);
  });

  test.each([
    { 'X-Wg-Trace': 'not_exclude_load_stats' },
    { 'X-Wg-Trace': 'EXCLUDE_LOAD_STATS' },
    { 'X-Wg-Trace': true },
    { 'another-header': 'exclude_load_stats' },
    null,
  ])('ignores values that do not request the option in %j', (headers) => {
    expect(excludesLoadStats(JSON.stringify(headers))).toBe(false);
  });

  test('ignores an incomplete header editor value', () => {
    expect(excludesLoadStats('{')).toBe(false);
  });
});
