import { addSets } from '../../utils/utils';

type Alternative = { scopes: Set<string>; index: number };
type Requirement = Array<Set<string>>;

function scopeKey(scopes: Set<string>): string {
  return JSON.stringify([...scopes].sort());
}

// Smaller alternatives come first so the count cannot decrease after we reach the limit.
// Restore the original order to keep the router configuration stable.
function reduceBySize(alternatives: Iterable<Alternative>, limit: number): Array<Set<string>> | undefined {
  const retained: Alternative[] = [];
  const keys = new Set<string>();
  let currentSize = -1;
  let smallerCount = 0;
  for (const alternative of alternatives) {
    const { scopes } = alternative;
    if (scopes.size !== currentSize) {
      currentSize = scopes.size;
      smallerCount = retained.length;
      keys.clear();
    }
    const key = scopeKey(scopes);
    if (keys.has(key)) {
      continue;
    }
    let redundant = false;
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
      return undefined;
    }
    keys.add(key);
    retained.push(alternative);
  }
  return retained.sort((a, b) => a.index - b.index).map(({ scopes }) => scopes);
}

export function reduceScopes(groups: Array<Set<string>>, limit: number): Array<Set<string>> | undefined {
  const alternatives = groups.map((scopes, index) => ({ scopes, index }));
  alternatives.sort((a, b) => a.scopes.size - b.scopes.size);
  return reduceBySize(alternatives, limit);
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

function mergeNextPair(pending: Requirement[], limit: number): boolean {
  for (let i = 0; i < pending.length - 1; i++) {
    for (let j = i + 1; j < pending.length; j++) {
      const merged = mergeRequiredScopesByAND(pending[i], pending[j], limit);
      if (merged) {
        pending[i] = merged;
        pending.splice(j, 1);
        return true;
      }
    }
  }
  return false;
}

function mergeWithinLimit(requirements: Requirement[], limit: number): Requirement | undefined {
  const pending = [...requirements];
  // A different pair can narrow the rule enough for a previously oversized merge to fit.
  while (pending.length > 1) {
    if (!mergeNextPair(pending, limit)) {
      return undefined;
    }
  }
  return pending[0] ?? [];
}

export function mergeScopeRequirements(groups: Requirement[], limit: number): Requirement | undefined {
  const requirements = groups.filter((group) => group.length);
  if (requirements.length === 1) {
    return requirements[0].length <= limit ? [...requirements[0]] : undefined;
  }
  if (requirements.length < 3 || requirements.reduce((count, group) => count * group.length, 1) <= limit) {
    return mergeWithinLimit(requirements, limit);
  }

  // A later declaration can imply both sides of an oversized intermediate product.
  // Start with the shortest lists and break ties independently of subgraph order.
  const ordered = requirements
    .map((group) => ({ group, key: JSON.stringify(group.map(scopeKey).sort()) }))
    .sort((a, b) => a.group.length - b.group.length || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0))
    .map(({ group }) => group);
  for (let i = ordered.length - 1; i >= 0; i--) {
    const implied = ordered.some(
      (other, j) => i !== j && firstSubsetIndices(other, ordered[i]).every((index) => index >= 0),
    );
    if (implied) {
      ordered.splice(i, 1);
    }
  }

  const merged = mergeWithinLimit(ordered, limit);
  if (!merged || requirements.every((group, index) => ordered[index] === group)) {
    return merged;
  }
  // Preserve the router's existing alternative and scope order whenever that merge fits.
  return mergeWithinLimit(requirements, limit) ?? merged;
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

function* scopeProductsBySize(
  target: Array<Set<string>>,
  source: Array<Set<string>>,
  reduced: boolean,
): Generator<Alternative> {
  const { matched, unmatchedSource, unmatchedTarget } = partitionScopeAlternatives(target, source, reduced);
  const minSize = (min: number, alternative: Alternative) => Math.min(min, alternative.scopes.size);
  const minSourceSize = unmatchedSource.reduce(minSize, Infinity);
  const minTargetSize = unmatchedTarget.reduce(minSize, Infinity);
  // After subset matching, each remaining pair adds at least one scope to the larger set.
  const minProductSize = Math.max(minSourceSize, minTargetSize) + (reduced ? 1 : 0);
  let size = Math.min(matched.reduce(minSize, Infinity), minProductSize);

  // A pass per distinct size avoids storing the full product before reduction.
  while (size < Infinity) {
    let nextSize = Infinity;
    for (const alternative of matched) {
      if (alternative.scopes.size === size) {
        yield alternative;
      } else if (alternative.scopes.size > size) {
        nextSize = Math.min(nextSize, alternative.scopes.size);
      }
    }
    if (size < minProductSize) {
      size = Math.min(nextSize, minProductSize);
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

export function mergeRequiredScopesByAND(target: Array<Set<string>>, source: Array<Set<string>>): Array<Set<string>>;
export function mergeRequiredScopesByAND(
  target: Array<Set<string>>,
  source: Array<Set<string>>,
  limit: number,
): Array<Set<string>> | undefined;
export function mergeRequiredScopesByAND(
  target: Array<Set<string>>,
  source: Array<Set<string>>,
  limit = Infinity,
): Array<Set<string>> | undefined {
  if (!target.length || !source.length) {
    if (target.length + source.length > limit) {
      return undefined;
    }
    for (const scopes of source) {
      target.push(new Set(scopes));
    }
    return target;
  }
  const reduced =
    reduceScopes(target, target.length)?.length === target.length &&
    reduceScopes(source, source.length)?.length === source.length;
  const names = new Set<string>();
  for (const scopes of target) {
    for (const name of scopes) {
      names.add(name);
    }
  }
  if (!reduced || source.some((scopes) => !scopes.isDisjointFrom(names))) {
    return reduceBySize(scopeProductsBySize(target, source, reduced), limit);
  }
  // Disjoint, reduced inputs produce distinct alternatives with no redundant supersets.
  if (target.length * source.length > limit) {
    return undefined;
  }
  const products: Array<Set<string>> = [];
  for (const sourceScopes of source) {
    for (const targetScopes of target) {
      products.push(addSets(sourceScopes, targetScopes));
    }
  }
  return products;
}
