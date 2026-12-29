import { addIterableToSet, addSets } from '../../utils/utils';
import { MAX_OR_SCOPES } from '../constants/constants';

type Alternative = { scopes: Set<string>; index: number };
type Requirement = Array<Set<string>>;
export type ScopesResult = { success: true; scopes: Requirement } | { success: false };

function scopeKey(scopes: Set<string>): string {
  return JSON.stringify([...scopes].sort());
}

// Smaller alternatives come first so the count cannot decrease after we reach the limit.
// Restore the original order to keep the router configuration stable.
function deduplicateScopes(alternatives: Iterable<Alternative>, limit: number): ScopesResult {
  const retained: Alternative[] = [];
  const visitedKeys = new Set<string>();
  let currentScopeSize = -1;
  let smallerCount = 0;
  for (const alternative of alternatives) {
    const { scopes } = alternative;
    if (scopes.size !== currentScopeSize) {
      currentScopeSize = scopes.size;
      smallerCount = retained.length;
      visitedKeys.clear();
    }
    const key = scopeKey(scopes);
    if (visitedKeys.has(key)) {
      continue;
    }
    let redundant = false;
    // A superset adds no access because anyone who satisfies it also satisfies the smaller alternative.
    for (let i = 0; i < smallerCount; i++) {
      if (retained[i].scopes.isSubsetOf(scopes)) {
        redundant = true;
        break;
      }
    }
    if (redundant) {
      continue;
    }
    if (retained.length === limit) {
      return { success: false };
    }
    visitedKeys.add(key);
    retained.push(alternative);
  }
  return { success: true, scopes: retained.sort((a, b) => a.index - b.index).map(({ scopes }) => scopes) };
}

export function reduceScopes(groups: Requirement, limit: number): ScopesResult {
  const alternatives = groups.map((scopes, index) => ({ scopes, index }));
  alternatives.sort((a, b) => a.scopes.size - b.scopes.size);
  return deduplicateScopes(alternatives, limit);
}

function isReduced(groups: Requirement): boolean {
  const result = reduceScopes(groups, groups.length);
  return result.success && result.scopes.length === groups.length;
}

function hasOverlappingScopes(target: Requirement, source: Requirement): boolean {
  const targetNames = new Set<string>();
  for (const scopes of target) {
    addIterableToSet({ source: scopes, target: targetNames });
  }
  return source.some((scopes) => !scopes.isDisjointFrom(targetNames));
}

function firstSubsetIndices(sets: Array<Set<string>>, candidates: Array<Set<string>>): number[] {
  const indices = new Map<string, number>();
  let smallestSize = Infinity;
  for (const [index, scopes] of candidates.entries()) {
    indices.set(scopeKey(scopes), index);
    smallestSize = Math.min(smallestSize, scopes.size);
  }
  return sets.map((scopes) => {
    const match = indices.get(scopeKey(scopes));
    if (match !== undefined || scopes.size <= smallestSize) {
      return match ?? -1;
    }
    return candidates.findIndex((candidate) => candidate.size < scopes.size && candidate.isSubsetOf(scopes));
  });
}

// Preserve router output order when the product fits or only one merge is needed.
// Otherwise use the shortest lists first and break ties independently of subgraph order.
function orderRequirements(groups: Requirement[], limit: number): Requirement[] {
  const requirements = groups.filter((group) => group.length);
  if (requirements.length < 3 || requirements.reduce((count, group) => count * group.length, 1) <= limit) {
    return requirements;
  }

  const ordered = requirements
    .map((group) => ({ group, key: JSON.stringify(group.map(scopeKey).sort()) }))
    .sort((a, b) => a.group.length - b.group.length || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0))
    .map(({ group }) => group);

  // A stronger declaration can make a whole product redundant. Remove one rule at
  // a time so equivalent declarations cannot eliminate each other.
  for (let i = ordered.length - 1; i >= 0; i--) {
    const implied = ordered.some(
      (other, j) => i !== j && firstSubsetIndices(other, ordered[i]).every((index) => index >= 0),
    );
    if (implied) {
      ordered.splice(i, 1);
    }
  }
  return ordered;
}

export function mergeScopeRequirements(groups: Requirement[], limit: number): ScopesResult {
  const requirements = orderRequirements(groups, limit);
  if (requirements.length < 2) {
    const scopes = requirements[0] ?? [];
    return scopes.length <= limit ? { success: true, scopes: [...scopes] } : { success: false };
  }

  let merged = requirements[0];
  for (let i = 1; i < requirements.length; i++) {
    const next = mergeRequiredScopesByAND(merged, requirements[i], { limit });
    if (!next.success) {
      // A later requirement could reduce this result below the limit.
      // Trying other merge orders can repeat the same expensive work for every starting pair, so we stop here.
      return next;
    }
    merged = next.scopes;
  }
  return { success: true, scopes: merged };
}

function partitionScopeAlternatives(target: Array<Set<string>>, source: Array<Set<string>>, reduced: boolean) {
  // A matching subset makes every other pair for that alternative redundant.
  // Unreduced inputs can produce the same union earlier with a different scope order.
  const sourceMatches = reduced ? firstSubsetIndices(source, target) : [];
  const targetMatches = reduced ? firstSubsetIndices(target, source) : [];
  const matched: Alternative[] = [];
  const unmatchedSource: Alternative[] = [];
  const unmatchedTarget: Alternative[] = [];

  for (const [index, scopes] of source.entries()) {
    const targetIndex = sourceMatches[index] ?? -1;
    if (targetIndex < 0) {
      unmatchedSource.push({ scopes, index });
      continue;
    }
    matched.push({ scopes: new Set(scopes), index: index * target.length + targetIndex });
  }
  for (const [index, scopes] of target.entries()) {
    const sourceIndex = targetMatches[index] ?? -1;
    if (sourceIndex < 0) {
      unmatchedTarget.push({ scopes, index });
      continue;
    }
    // The source loop already emitted identical sets.
    if (source[sourceIndex].size < scopes.size) {
      matched.push({ scopes: addSets(source[sourceIndex], scopes), index: sourceIndex * target.length + index });
    }
  }
  return { matched, unmatchedSource, unmatchedTarget };
}

// Counting first avoids allocating a set for every pair on every pass.
function unionSize(source: Set<string>, target: Set<string>): number {
  let size = source.size;
  for (const scope of target) {
    if (!source.has(scope)) {
      size++;
    }
  }
  return size;
}

function* scopeCombinationsBySize(
  target: Array<Set<string>>,
  source: Array<Set<string>>,
  reduced: boolean,
): Generator<Alternative> {
  const { matched, unmatchedSource, unmatchedTarget } = partitionScopeAlternatives(target, source, reduced);
  const minSize = (min: number, alternative: Alternative) => Math.min(min, alternative.scopes.size);
  const minSourceSize = unmatchedSource.reduce(minSize, Infinity);
  const minTargetSize = unmatchedTarget.reduce(minSize, Infinity);
  // After subset matching, each remaining pair adds at least one scope to the larger set.
  const minCombinationSize = Math.max(minSourceSize, minTargetSize) + (reduced ? 1 : 0);
  let size = Math.min(matched.reduce(minSize, Infinity), minCombinationSize);

  // A pass per distinct size avoids storing all scope combinations before reduction.
  while (size < Infinity) {
    let nextSize = Infinity;
    for (const alternative of matched) {
      if (alternative.scopes.size === size) {
        yield alternative;
      } else if (alternative.scopes.size > size) {
        nextSize = Math.min(nextSize, alternative.scopes.size);
      }
    }
    if (size < minCombinationSize) {
      size = Math.min(nextSize, minCombinationSize);
      continue;
    }
    for (const sourceGroup of unmatchedSource) {
      for (const targetGroup of unmatchedTarget) {
        const count = unionSize(sourceGroup.scopes, targetGroup.scopes);
        if (count === size) {
          yield {
            scopes: addSets(sourceGroup.scopes, targetGroup.scopes),
            index: sourceGroup.index * target.length + targetGroup.index,
          };
        } else if (count > size) {
          nextSize = Math.min(nextSize, count);
        }
      }
    }
    size = nextSize;
  }
}

export function mergeRequiredScopesByAND(
  target: Requirement,
  source: Requirement,
  { limit = MAX_OR_SCOPES }: { limit?: number } = {},
): ScopesResult {
  if (!target.length || !source.length) {
    if (target.length + source.length > limit) {
      return { success: false };
    }
    for (const scopes of source) {
      target.push(new Set(scopes));
    }
    return { success: true, scopes: target };
  }
  // AND requires one alternative from each list.
  // Each candidate combines the scopes from one pair in the Cartesian product of the two lists.
  const reduced = isReduced(target) && isReduced(source);
  if (!reduced || hasOverlappingScopes(target, source)) {
    return deduplicateScopes(scopeCombinationsBySize(target, source, reduced), limit);
  }
  // Disjoint, reduced inputs produce distinct alternatives with no redundant supersets.
  if (target.length * source.length > limit) {
    return { success: false };
  }
  const scopeCombinations: Requirement = [];
  for (const sourceScopes of source) {
    for (const targetScopes of target) {
      scopeCombinations.push(addSets(sourceScopes, targetScopes));
    }
  }
  return { success: true, scopes: scopeCombinations };
}
