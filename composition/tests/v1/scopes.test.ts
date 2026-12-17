import { describe, expect, test } from 'vitest';
import { mergeRequiredScopesByAND } from '../../src';
import { mergeScopeRequirements, reduceScopes } from '../../src/v1/utils/scopes';

describe('reduceScopes', () => {
  test('Equivalent alternatives keep the scope order of the first occurrence', () => {
    const scopes = [new Set(['b', 'a']), new Set(['a', 'b'])];
    const result = reduceScopes(scopes, 1);
    expect(result?.map((group) => [...group])).toEqual([['b', 'a']]);
  });

  test('A later subset removes supersets before the limit applies', () => {
    const scopes = [new Set(['a', 'b']), new Set(['c', 'd']), new Set(['b', 'e']), new Set(['b'])];
    expect(reduceScopes(scopes, 2)).toEqual([scopes[1], scopes[3]]);
    expect(reduceScopes(scopes, 1)).toBeUndefined();
  });
});

describe('mergeScopeRequirements', () => {
  test('Two overlapping declarations can merge first when both exceed the limit with the first declaration', () => {
    const first = [new Set(['a']), new Set(['b'])];
    const second = [new Set(['b', 'f']), new Set(['c']), new Set(['e'])];
    const third = [new Set(['e']), new Set(['c', 'a']), new Set(['d', 'f'])];
    const merged = mergeScopeRequirements([first, second, third], 4);
    expect(new Set(merged)).toEqual(
      new Set([new Set(['a', 'e']), new Set(['a', 'c']), new Set(['b', 'e']), new Set(['b', 'd', 'f'])]),
    );
    expect(mergeScopeRequirements([second, third, first], 3)).toBeUndefined();
  });

  test('An implied declaration keeps the original scope and alternative order when the merge fits', () => {
    const pairs = [new Set(['a1', 'b1']), new Set(['a2', 'b2'])];
    const a = [new Set(['a1']), new Set(['a2'])];
    const b = [new Set(['b2']), new Set(['b1'])];
    const result = mergeScopeRequirements([pairs, a, b], 2);
    expect(result?.map((group) => [...group])).toEqual([
      ['b2', 'a2'],
      ['b1', 'a1'],
    ]);
  });
});

describe('mergeRequiredScopesByAND', () => {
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
