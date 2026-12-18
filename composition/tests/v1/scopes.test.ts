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

  test('that equivalent alternatives keep the scope order of the first occurrence', () => {
    const scopes = [new Set(['b', 'a']), new Set(['a', 'b'])];
    const result = reduceScopes(scopes, 1);
    assert.isTrue(result.success);
    expect(result.scopes.map((group) => [...group])).toEqual([['b', 'a']]);
  });

  test('that a later subset removes supersets before the limit applies', () => {
    const scopes = [new Set(['a', 'b']), new Set(['c', 'd']), new Set(['b', 'e']), new Set(['b'])];
    expect(reduceScopes(scopes, 2)).toMatchObject({
      success: true,
      scopes: [new Set(['c', 'd']), new Set(['b'])],
    });
    expect(reduceScopes(scopes, 1)).toEqual({ success: false });
  });

  const alternativesAtLimit = Array.from({ length: 256 }, (_, i) => [`scope${i}`, 'shared']);

  function expectAlternativesAtLimit(groups: string[][]) {
    const scopes = groups.map((group) => new Set(group));
    const result = reduceScopes(scopes, MAX_OR_SCOPES);
    assert.isTrue(result.success);
    expect(result.scopes.map((group) => [...group])).toEqual(alternativesAtLimit);
  }

  test('that 256 distinct alternatives retain their original order', () => {
    expectAlternativesAtLimit(alternativesAtLimit);
  });

  test('that a duplicate at the limit keeps the scope order of the first occurrence', () => {
    expectAlternativesAtLimit([...alternativesAtLimit, ['shared', 'scope0']]);
  });

  test('that a redundant superset at the limit leaves all 256 alternatives unchanged', () => {
    expectAlternativesAtLimit([...alternativesAtLimit, ['scope0', 'shared', 'extra']]);
  });

  test('that a 257th distinct alternative exceeds the limit', () => {
    const scopes = alternativesAtLimit.map((group) => new Set(group));
    expect(reduceScopes([...scopes, new Set(['extra', 'shared'])], MAX_OR_SCOPES)).toEqual({ success: false });
  });
});

describe('mergeScopeRequirements', () => {
  test('that no requirements succeed at a limit of zero', () => {
    expect(mergeScopeRequirements([], 0)).toEqual({ success: true, scopes: [] });
  });

  function alternatives(...names: string[]) {
    return names.map((name) => new Set([name]));
  }

  test.each([
    { kind: 'duplicate', rule: alternatives('a', 'b') },
    { kind: 'wider', rule: alternatives('a', 'b', 'extra') },
  ])('that a $kind declaration keeps the same eight alternatives and overflow boundary', ({ rule }) => {
    const requirements = [
      alternatives('a', 'b'),
      alternatives('a', 'c'),
      alternatives('d', 'e'),
      alternatives('f', 'g'),
      rule,
    ];
    expect(mergeScopeRequirements(requirements, 7)).toEqual({ success: false });
    const merged = mergeScopeRequirements(requirements, 8);
    assert.isTrue(merged.success);
    expect(merged.scopes.map((scopes) => [...scopes].sort().join('')).sort()).toEqual([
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

  test('that equal-length declarations use scope names to break ties in every input order', () => {
    const requirements = [
      alternatives('a', 'd'),
      alternatives('b', 'e'),
      alternatives('d', 'e'),
      alternatives('f', 'g'),
    ];
    for (const order of permutations(requirements)) {
      const merged = mergeScopeRequirements(order, 6);
      assert.isTrue(merged.success);
      const combinations = merged.scopes.map((scopes) => [...scopes].sort().join('')).sort();
      expect(combinations).toEqual(['aef', 'aeg', 'bdf', 'bdg', 'def', 'deg']);
      expect(mergeScopeRequirements(order, 5)).toEqual({ success: false });
    }
  });

  test('that a duplicate declaration leaves eight independent pairs at the limit and nine above it', () => {
    const pairs = Array.from({ length: 9 }, (_, i) => [new Set([`a${i}`]), new Set([`b${i}`])]);
    const duplicate = pairs[0].map((scopes) => new Set(scopes));
    const result = mergeScopeRequirements([...pairs.slice(0, 8), duplicate], MAX_OR_SCOPES);
    assert.isTrue(result.success);
    expect(result.scopes).toHaveLength(256);
    expect(mergeScopeRequirements([...pairs, duplicate], MAX_OR_SCOPES)).toEqual({ success: false });
  });

  test('that the shortest declaration merges first even when another pair would fit the limit', () => {
    const first = [new Set(['a']), new Set(['b'])];
    const second = [new Set(['b', 'f']), new Set(['c']), new Set(['e'])];
    const third = [new Set(['e']), new Set(['c', 'a']), new Set(['d', 'f'])];
    for (const order of permutations([first, second, third])) {
      expect(mergeScopeRequirements(order, 4)).toEqual({ success: false });
    }
  });

  test('that an implied declaration preserves the order of scopes and alternatives', () => {
    const pairs = [new Set(['a1', 'b1']), new Set(['a2', 'b2'])];
    const a = [new Set(['a1']), new Set(['a2'])];
    const b = [new Set(['b2']), new Set(['b1'])];
    const result = mergeScopeRequirements([pairs, a, b], 8);
    assert.isTrue(result.success);
    expect(result.scopes.map((group) => [...group])).toEqual([
      ['b2', 'a2'],
      ['b1', 'a1'],
    ]);
  });

  describe.each(['i', 'a'])('overlapping declarations with scope %s', (scope) => {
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
      'that an intermediate merge exceeds four alternatives before the final rule reduces them to four in order $order',
      ({ requirements }) => {
        expect(mergeScopeRequirements(requirements, 4)).toEqual({ success: false });
        const merged = mergeScopeRequirements(requirements, 9);
        assert.isTrue(merged.success);
        expect(merged.scopes).toHaveLength(expected.length);
        expect(new Set(merged.scopes)).toEqual(new Set(expected));
      },
    );
  });
});

describe('mergeRequiredScopesByAND', () => {
  test('that the default limit accepts 256 alternatives and rejects 257', () => {
    const target = Array.from({ length: 256 }, (_, i) => new Set([String(i)]));
    const source = [new Set(['shared'])];
    const result = mergeRequiredScopesByAND(target, source);
    assert.isTrue(result.success);
    expect(result.scopes).toHaveLength(256);
    expect(mergeRequiredScopesByAND([...target, new Set(['extra'])], source)).toEqual({ success: false });
  });

  test('that a zero limit accepts empty inputs and rejects a single alternative', () => {
    expect(mergeRequiredScopesByAND([], [], { limit: 0 })).toEqual({ success: true, scopes: [] });
    expect(mergeRequiredScopesByAND([], [new Set(['a'])], { limit: 0 })).toEqual({ success: false });
  });

  test('that the public two-argument merge returns an array above the composition limit', () => {
    const target = Array.from({ length: MAX_OR_SCOPES + 1 }, (_, i) => new Set([String(i)]));
    const result = publicMergeRequiredScopesByAND(target, [new Set(['shared'])]);
    expect(result).toEqual(target.map((group) => new Set(['shared', ...group])));
  });

  test('that the first equivalent pair determines scope order when an input contains a redundant set', () => {
    const target = [new Set(['a', 'b', 'c']), new Set(['c', 'a'])];
    const source = [new Set(['b'])];
    const result = mergeRequiredScopesByAND(target, source, { limit: 1 });
    assert.isTrue(result.success);
    expect(result.scopes.map((scopes) => [...scopes])).toEqual([['b', 'a', 'c']]);
  });

  test('that a field keeps the first matching scope order when its return type satisfies its alternatives', () => {
    const field = [new Set(['a']), new Set(['b'])];
    const type = [new Set(['b', 'a']), new Set(['a', 'c'])];
    expect(mergeRequiredScopesByAND(field, type, { limit: 2 })).toEqual({ success: true, scopes: type });
    const reversed = mergeRequiredScopesByAND(type, field, { limit: 2 });
    assert.isTrue(reversed.success);
    expect(reversed.scopes.map((scopes) => [...scopes])).toEqual([
      ['a', 'b'],
      ['a', 'c'],
    ]);
  });

  test('that disjoint alternatives produce every pair in source order up to the limit', () => {
    const target = [new Set(['a']), new Set(['b'])];
    const source = [new Set(['c']), new Set(['d'])];
    const result = mergeRequiredScopesByAND(target, source, { limit: 4 });
    assert.isTrue(result.success);
    expect(result.scopes.map((group) => [...group])).toEqual([
      ['c', 'a'],
      ['c', 'b'],
      ['d', 'a'],
      ['d', 'b'],
    ]);
    expect(mergeRequiredScopesByAND(target, source, { limit: 3 })).toEqual({ success: false });
  });

  test('that identical lists count each shared alternative once', () => {
    const scopes = [new Set(['a']), new Set(['b'])];
    expect(mergeRequiredScopesByAND(scopes, scopes, { limit: 2 })).toEqual({ success: true, scopes });
  });

  test('that overlapping lists keep the original pair order across different group sizes', () => {
    const target = [new Set(['b', 'a']), new Set(['c'])];
    const source = [new Set(['d', 'e']), new Set(['a'])];
    const result = mergeRequiredScopesByAND(target, source, { limit: 3 });
    assert.isTrue(result.success);
    expect(result.scopes.map((group) => [...group])).toEqual([
      ['d', 'e', 'c'],
      ['a', 'b'],
      ['a', 'c'],
    ]);
    expect(mergeRequiredScopesByAND(target, source, { limit: 2 })).toEqual({ success: false });
  });
});
