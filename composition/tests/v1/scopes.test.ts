import { assert, describe, expect, test } from 'vitest';
import { MAX_OR_SCOPES, mergeRequiredScopesByAND as publicMergeRequiredScopesByAND } from '../../src';
import { mergeRequiredScopesByAND, mergeScopeRequirements, reduceScopes } from '../../src/v1/utils/scopes';

function permutations<T>(items: readonly T[]): T[][] {
  if (items.length === 0) {
    return [[]];
  }
  return items.flatMap((item, index) => {
    const remaining = items.filter((_, otherIndex) => otherIndex !== index);
    return permutations(remaining).map((order) => [item, ...order]);
  });
}

describe('reduceScopes', () => {
  test('that an empty list succeeds at a limit of zero', () => {
    expect(reduceScopes([], 0)).toEqual({ success: true, scopes: [] });
  });

  test('Equivalent alternatives keep the scope order of the first occurrence', () => {
    const scopes = [new Set(['b', 'a']), new Set(['a', 'b'])];
    const result = reduceScopes(scopes, 1);
    assert.isTrue(result.success);
    expect(result.scopes.map((group) => [...group])).toEqual([['b', 'a']]);
  });

  test('A later subset removes supersets before the limit applies', () => {
    const scopes = [new Set(['a', 'b']), new Set(['c', 'd']), new Set(['b', 'e']), new Set(['b'])];
    expect(reduceScopes(scopes, 2)).toEqual({ success: true, scopes: [scopes[1], scopes[3]] });
    expect(reduceScopes(scopes, 1)).toEqual({ success: false });
  });
});

describe('mergeScopeRequirements', () => {
  function alternatives(...names: string[]) {
    return names.map((name) => new Set([name]));
  }

  test.each([
    { kind: 'duplicate', rule: alternatives('a', 'b') },
    { kind: 'wider', rule: alternatives('a', 'b', 'extra') },
  ])('A $kind declaration leaves the same eight alternatives and the same overflow boundary', ({ rule }) => {
    const requirements = [
      alternatives('a', 'b'),
      alternatives('a', 'c'),
      alternatives('d', 'e'),
      alternatives('f', 'g'),
      rule,
    ];
    expect(mergeScopeRequirements(requirements, 7)).toBeUndefined();
    const merged = mergeScopeRequirements(requirements, 8);
    expect(merged?.map((scopes) => [...scopes].sort().join('')).sort()).toEqual([
      'adf',
      'adg',
      'aef',
      'aeg',
      'bcdf',
      'bcdg',
      'bcef',
      'bceg',
    ]);
  });

  test('Equal-length declarations use scope names to break ties in every input order', () => {
    const requirements = [
      alternatives('a', 'd'),
      alternatives('b', 'e'),
      alternatives('d', 'e'),
      alternatives('f', 'g'),
    ];
    for (const order of permutations(requirements)) {
      const merged = mergeScopeRequirements(order, 6);
      const combinations = merged?.map((scopes) => [...scopes].sort().join('')).sort();
      expect(combinations).toEqual(['aef', 'aeg', 'bdf', 'bdg', 'def', 'deg']);
      expect(mergeScopeRequirements(order, 5)).toBeUndefined();
    }
  });

  test('A duplicate declaration leaves eight independent pairs at the limit and nine above it', () => {
    const pairs = Array.from({ length: 9 }, (_, i) => [new Set([`a${i}`]), new Set([`b${i}`])]);
    const duplicate = pairs[0].map((scopes) => new Set(scopes));
    expect(mergeScopeRequirements([...pairs.slice(0, 8), duplicate], MAX_OR_SCOPES)).toHaveLength(256);
    expect(mergeScopeRequirements([...pairs, duplicate], MAX_OR_SCOPES)).toBeUndefined();
  });

  test('The shortest declaration is merged first even when another pair would fit the limit', () => {
    const first = [new Set(['a']), new Set(['b'])];
    const second = [new Set(['b', 'f']), new Set(['c']), new Set(['e'])];
    const third = [new Set(['e']), new Set(['c', 'a']), new Set(['d', 'f'])];
    for (const order of permutations([first, second, third])) {
      expect(mergeScopeRequirements(order, 4)).toBeUndefined();
    }
  });

  test('Small products keep the original scope and alternative order even with an implied declaration', () => {
    const pairs = [new Set(['a1', 'b1']), new Set(['a2', 'b2'])];
    const a = [new Set(['a1']), new Set(['a2'])];
    const b = [new Set(['b2']), new Set(['b1'])];
    const result = mergeScopeRequirements([pairs, a, b], 8);
    expect(result?.map((group) => [...group])).toEqual([
      ['b2', 'a2'],
      ['b1', 'a1'],
    ]);
  });

  describe.each(['i', 'a'])('Overlapping declarations with scope %s', (scope) => {
    const declarations = {
      A: [['f'], [scope], ['h']],
      B: [['f', 'e', 'g'], ['c'], ['h']],
      C: [
        ['f', 'c'],
        ['g', 'e'],
        ['e', scope, 'c'],
      ],
      D: [[scope], ['g', 'h'], ['f']],
    };
    const expected = [
      new Set(['c', 'e', scope]),
      new Set(['c', 'f']),
      new Set(['e', 'f', 'g']),
      new Set(['e', 'g', 'h']),
    ];

    test.each(
      permutations(['A', 'B', 'C', 'D'] as const).map((order) => ({
        order: order.join(', '),
        requirements: order.map((name) => declarations[name].map((group) => new Set(group))),
      })),
    )(
      'An intermediate merge exceeds four alternatives before the final rule reduces them to four in order $order',
      ({ requirements }) => {
        expect(mergeScopeRequirements(requirements, 4)).toBeUndefined();
        const merged = mergeScopeRequirements(requirements, 9);
        expect(merged).toHaveLength(expected.length);
        expect(new Set(merged)).toEqual(new Set(expected));
      },
    );
  });
});

describe('mergeRequiredScopesByAND', () => {
  test('that the public two-argument merge returns an array above the composition limit', () => {
    const target = Array.from({ length: MAX_OR_SCOPES + 1 }, (_, i) => new Set([String(i)]));
    const result = publicMergeRequiredScopesByAND(target, [new Set(['shared'])]);
    expect(result).toEqual(target.map((group) => new Set(['shared', ...group])));
  });

  test('The first equivalent pair determines scope order even when an input contains a redundant set', () => {
    const target = [new Set(['a', 'b', 'c']), new Set(['c', 'a'])];
    const source = [new Set(['b'])];
    const result = mergeRequiredScopesByAND(target, source);
    expect(result.map((scopes) => [...scopes])).toEqual([['b', 'a', 'c']]);
  });

  test('A field keeps the first matching scope order when a return type already satisfies its alternatives', () => {
    const field = [new Set(['a']), new Set(['b'])];
    const type = [new Set(['b', 'a']), new Set(['a', 'c'])];
    expect(mergeRequiredScopesByAND(field, type, 2)).toEqual(type);
    const reversed = mergeRequiredScopesByAND(type, field);
    expect(reversed.map((scopes) => [...scopes])).toEqual([
      ['a', 'b'],
      ['a', 'c'],
    ]);
  });

  test('Disjoint alternatives produce every pair in source order up to the limit', () => {
    const target = [new Set(['a']), new Set(['b'])];
    const source = [new Set(['c']), new Set(['d'])];
    const result = mergeRequiredScopesByAND(target, source, 4);
    expect(result?.map((group) => [...group])).toEqual([
      ['c', 'a'],
      ['c', 'b'],
      ['d', 'a'],
      ['d', 'b'],
    ]);
    expect(mergeRequiredScopesByAND(target, source, 3)).toBeUndefined();
  });

  test('Identical lists count each shared alternative once', () => {
    const scopes = [new Set(['a']), new Set(['b'])];
    expect(mergeRequiredScopesByAND(scopes, scopes, 2)).toEqual(scopes);
  });

  test('Overlapping lists keep the original pair order across different group sizes', () => {
    const target = [new Set(['b', 'a']), new Set(['c'])];
    const source = [new Set(['d', 'e']), new Set(['a'])];
    const result = mergeRequiredScopesByAND(target, source, 3);
    expect(result?.map((group) => [...group])).toEqual([
      ['d', 'e', 'c'],
      ['a', 'b'],
      ['a', 'c'],
    ]);
    expect(mergeRequiredScopesByAND(target, source, 2)).toBeUndefined();
  });
});
