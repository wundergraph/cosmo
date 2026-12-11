import { Kind, parse, type SelectionSetNode } from 'graphql';
import { contextRouterCompatibilityVersionMessage } from '../errors/errors';
import {
  isRouterCompatibilityVersionAtLeast,
  ROUTER_COMPATIBILITY_VERSION_THREE,
} from '../router-compatibility-version/router-compatibility-version';
import { type RootTypeName } from '../utils/types';
import { type InternalSubgraph } from '../subgraph/types';
import { getValueOrDefault } from '../utils/utils';
import { type Graph } from './graph';
import { type Edge, type GraphNode } from './graph-nodes';

type ProvidedField = {
  id: number;
  subgraph: string;
  typeName: string;
  fieldName: string;
  next?: ProvidedField;
};

// A binding names its context as "<subgraph>.<context>", because context names are local to a subgraph.
type Binding = { id: number; context: string; selection: SelectionSetNode };

// A requirement describes the contextual argument of one resolver for path errors.
type Requirement = { binding: Binding; description: string };

function parseSelection(source: string): SelectionSetNode {
  const definition = parse(source).definitions[0];
  if (definition.kind !== Kind.OPERATION_DEFINITION) throw new Error('Expected a normalized field selection.');
  return definition.selectionSet;
}

type Candidate = { subgraph: string; edge: Edge };
type SelectionState = {
  typeName: string;
  nodes: Set<GraphNode>;
  contexts: Set<Binding>;
  provided: Set<ProvidedField>;
};

type State = SelectionState & { path: string; blockedRoute?: string };

// Index the normalized @provides paths. A subgraph can supply an external field on that path,
// even when the ordinary resolver for the field requires a context that is unavailable.
function indexProvisions(subgraphs: Map<string, InternalSubgraph>) {
  const provisions = new Map<string, ProvidedField[]>();
  let id = 0;
  for (const subgraph of subgraphs.values()) {
    for (const [field, conditions] of subgraph.conditionalFieldDataByCoords) {
      for (const { fieldCoordinatesPath } of conditions.providedBy) {
        let next: ProvidedField | undefined;
        for (let i = fieldCoordinatesPath.length - 1; i > 0; i--) {
          // Abstract selections may have a more specific terminal coordinate on the implementation.
          const coord = i === fieldCoordinatesPath.length - 1 ? field : fieldCoordinatesPath[i];
          const [typeName, fieldName] = coord.split('.');
          next = { id: id++, subgraph: subgraph.name, typeName, fieldName, next };
        }
        if (next) getValueOrDefault(provisions, `${subgraph.name}.${fieldCoordinatesPath[0]}`, () => []).push(next);
      }
    }
  }
  return provisions;
}

// Ordinary resolvability can reuse results across paths reaching the same entity. For contexts,
// each distinct set of strict ancestors and available subgraph resolvers must be checked.
export function validateContextPaths(
  graph: Graph,
  subgraphs: Map<string, InternalSubgraph>,
  concreteTypes: Map<string, Set<string>>,
  version: string,
): Error[] {
  // The scalar engine plans a contextual field only when its contextual resolver is the only choice on a path.
  const allowOwnerChoice = isRouterCompatibilityVersionAtLeast(version, ROUTER_COMPATIBILITY_VERSION_THREE);
  const requirements = new Map<string, Requirement[]>();
  let nextBindingID = 0;
  const bindingsByName = new Map<string, Map<string, Binding>>();
  const providers = new Map<string, Set<string>>();
  const fieldSets = new Map<string, SelectionSetNode>();
  for (const subgraph of subgraphs.values()) {
    for (const config of subgraph.configurationDataByTypeName.values()) {
      for (const arg of config.contextArguments ?? []) {
        if (!config.fieldNames.has(arg.fieldName)) continue;
        const context = `${subgraph.name}.${arg.contextName}`;
        const selections = getValueOrDefault(bindingsByName, context, () => new Map<string, Binding>());
        const binding = getValueOrDefault(selections, arg.contextSelection, () => ({
          id: nextBindingID++,
          context,
          selection: parseSelection(arg.contextSelection),
        }));
        getValueOrDefault(requirements, `${subgraph.name}.${arg.typeName}.${arg.fieldName}`, () => []).push({
          binding,
          description:
            `the context "${arg.contextName}" for the argument` +
            ` "${arg.typeName}.${arg.fieldName}(${arg.argumentName}: ...)" in subgraph "${subgraph.name}"`,
        });
      }
      for (const provider of config.contextProviders ?? []) {
        for (const type of concreteTypes.get(provider.typeName) ?? [provider.typeName]) {
          getValueOrDefault(providers, type, () => new Set()).add(`${subgraph.name}.${provider.contextName}`);
        }
      }
    }
  }
  if (!requirements.size) return [];
  for (const subgraph of subgraphs.values()) {
    for (const [typeName, config] of subgraph.configurationDataByTypeName) {
      for (const requirement of config.requires ?? []) {
        fieldSets.set(
          `${subgraph.name}.${typeName}.${requirement.fieldName}`,
          parseSelection(`{ ${requirement.selectionSet} }`),
        );
      }
    }
  }

  const provisions = indexProvisions(subgraphs);
  const pending: State[] = [];
  const visited = new Map<string, Set<Binding>[]>();
  const errors = new Map<string, Error>();
  // A state fixes the reachable nodes, provisions and ancestor bindings. Cache successful
  // selections only: an active cycle may have temporarily ruled out an alternative resolver.
  const selectionChecks = new WeakMap<
    SelectionState,
    { active: Set<SelectionSetNode>; verified: Set<SelectionSetNode> }
  >();
  const bindingInProgress = new Map<SelectionState, Set<Binding>>();
  const nestedStates = new Map<string, SelectionState>();

  function expandEntityNodes(nodes: Set<GraphNode>) {
    // getAllAccessibleEntityNodeNames is already transitive, so the loop reads a copy of the start nodes.
    for (const node of [...nodes]) {
      for (const name of node.getAllAccessibleEntityNodeNames()) nodes.add(graph.nodeByNodeName.get(name)!);
    }
  }

  function resolverStateKey(nodes: Set<GraphNode>, provided: Set<ProvidedField>, blocked: boolean) {
    return JSON.stringify([
      [...nodes].map((node) => node.nodeName).sort(),
      [...provided].map((p) => p.id).sort(),
      blocked,
    ]);
  }

  function nestedState(typeName: string, nodes: Set<GraphNode>, provided: Set<ProvidedField>, contexts: Set<Binding>) {
    // Equivalent inputs give the same answer, even if a recursive selection reached them at a new depth.
    const bindings = [...contexts]
      .map((binding) => binding.id)
      .sort()
      .join(',');
    const key = resolverStateKey(nodes, provided, false) + ':' + bindings;
    return getValueOrDefault(nestedStates, key, () => ({ typeName, nodes, provided, contexts }));
  }

  function candidatesFor(state: SelectionState, field: string): Candidate[] {
    if (!state.nodes.size) {
      const edges =
        graph.rootNodeByTypeName.get(state.typeName as RootTypeName)?.headToSharedTailEdges.get(field) ?? [];
      return edges.map((edge) => ({ edge, subgraph: edge.node.subgraphName }));
    }
    const candidates: Candidate[] = [];
    for (const node of state.nodes) {
      const edge = node.headToTailEdges.get(field);
      if (edge) candidates.push({ edge, subgraph: node.subgraphName });
    }
    return candidates;
  }

  function canProject(state: SelectionState, binding: Binding): boolean {
    // A root-specific projection can override the common projection of an interface it implements.
    const exact = binding.selection.selections.find(
      (s) => s.kind === Kind.INLINE_FRAGMENT && s.typeCondition?.name.value === state.typeName,
    );
    const set = exact?.kind === Kind.INLINE_FRAGMENT ? exact.selectionSet : binding.selection;
    return canSelect(state, set);
  }

  // Bind each projection independently. An ancestor can supply its public id even if a hidden
  // projection needs a resolver or an earlier context that is unavailable on this path.
  function bindContexts(state: SelectionState): Set<Binding> {
    const names = providers.get(state.typeName);
    if (!names) return state.contexts;
    const inProgress = bindingInProgress.get(state);
    if (inProgress) return inProgress;

    // A projection can read a descendant field that itself needs another binding from this
    // provider. Such a read may use only bindings already proved here, including on a retry.
    let available = new Set([...state.contexts].filter((binding) => !names.has(binding.context)));
    for (;;) {
      bindingInProgress.set(state, available);
      const next = new Set(available);
      for (const name of names) {
        for (const binding of bindingsByName.get(name)?.values() ?? []) {
          if (!available.has(binding) && canProject(state, binding)) next.add(binding);
        }
      }
      if (next.size === available.size) break;
      available = next;
    }
    bindingInProgress.delete(state);
    return available;
  }

  function canSelect(state: SelectionState, set: SelectionSetNode, missing?: Set<string>): boolean {
    let checks = selectionChecks.get(state);
    if (!checks) {
      checks = { active: new Set(), verified: new Set() };
      selectionChecks.set(state, checks);
    }
    const { active, verified } = checks;
    if (verified.has(set)) return true;
    if (active.has(set)) return false;
    active.add(set);
    const resolved = canSelectFields(state, set, missing);
    active.delete(set);
    if (resolved) verified.add(set);
    return resolved;
  }

  // A prerequisite may be inaccessible to clients. Fetch its fields using the same resolver
  // choices, entity transitions and @provides paths as an ordinary field.
  function canSelectFields(state: SelectionState, set: SelectionSetNode, missing?: Set<string>): boolean {
    for (const selection of set.selections) {
      if (selection.kind === Kind.INLINE_FRAGMENT) {
        const condition = selection.typeCondition?.name.value;
        if (condition && condition !== state.typeName && !concreteTypes.get(condition)?.has(state.typeName)) continue;
        if (!canSelect(state, selection.selectionSet, missing)) return false;
        continue;
      }
      if (selection.kind !== Kind.FIELD) return false;
      const field = selection.name.value;
      if (field === '__typename') continue;
      const result = resolveField(state, field, true);
      if (!result.resolved) {
        for (const context of result.missing) missing?.add(context);
        return false;
      }
      if (!selection.selectionSet) continue;
      for (const [typeName, nodes] of result.nextNodes) {
        expandEntityNodes(nodes);
        const child = nestedState(typeName, nodes, result.nextProvisions, bindContexts(state));
        if (!canSelect(child, selection.selectionSet, missing)) return false;
      }
    }
    return true;
  }

  function resolveField(state: SelectionState, field: string, internal: boolean) {
    const { typeName, provided } = state;
    const coord = `${typeName}.${field}`;
    const nextNodes = new Map<string, Set<GraphNode>>();
    const nextProvisions = new Set<ProvidedField>();
    const missing = new Set<string>();
    let resolved = false;
    let abstract = false;
    let plainOwners = 0;
    let plainResolved = false;
    let contextualResolved = false;
    for (const { edge, subgraph } of candidatesFor(state, field)) {
      if (!internal && edge.isEdgeInaccessible()) continue;
      const owner = `${subgraph}.${coord}`;
      const matches = [...provided].filter(
        (p) =>
          subgraph === p.subgraph &&
          field === p.fieldName &&
          (typeName === p.typeName || concreteTypes.get(p.typeName)?.has(typeName)),
      );
      const supplied = matches.some((p) => !p.next);
      const config = subgraphs.get(subgraph)?.configurationDataByTypeName.get(typeName);
      if (!supplied && !config?.fieldNames.has(field)) continue;
      const contextual = !supplied && requirements.has(owner);
      if (!contextual) plainOwners++;
      if (!supplied) {
        const unmet = (requirements.get(owner) ?? []).filter(({ binding }) => !state.contexts.has(binding));
        if (unmet.length) {
          for (const { description } of unmet) missing.add(description);
          continue;
        }
        const required = fieldSets.get(owner);
        if (required) {
          // A public alternative can satisfy the path only if its own prerequisites
          // are reachable, including those with no context dependencies.
          const unavailable = new Set<string>();
          if (!canSelect(state, required, unavailable)) {
            for (const context of unavailable) missing.add(context);
            continue;
          }
        }
      }
      resolved = true;
      if (contextual) contextualResolved = true;
      else plainResolved = true;
      if (edge.node.isLeaf) continue;
      for (const p of matches) {
        if (p.next) nextProvisions.add(p.next);
      }
      for (const p of provisions.get(owner) ?? []) nextProvisions.add(p);
      if (edge.node.isAbstract) {
        abstract = true;
        for (const impl of edge.node.headToTailEdges.values()) {
          if (internal || !impl.isEdgeInaccessible())
            getValueOrDefault(nextNodes, impl.node.typeName, () => new Set()).add(impl.node);
        }
      } else {
        getValueOrDefault(nextNodes, edge.node.typeName, () => new Set()).add(edge.node);
      }
    }
    // The planner chooses the contextual owner here only because another owner of the field cannot resolve it.
    const needsOwnerChoice = contextualResolved && !plainResolved && plainOwners > 0;
    if (needsOwnerChoice && !allowOwnerChoice) {
      return { resolved: false, missing, nextNodes: new Map(), nextProvisions, abstract, needsOwnerChoice };
    }
    return { resolved, missing, nextNodes, nextProvisions, abstract, needsOwnerChoice };
  }

  function advance(state: State, fields: Iterable<string>) {
    nestedStates.clear();
    // Normalization rejects a context on the mutation and subscription roots, so every root field
    // of an operation shares the bindings of its root type.
    let contexts: Set<Binding> | undefined;
    for (const field of fields) {
      const path = `${state.path}.${field}`;
      const coord = `${state.typeName}.${field}`;
      const { resolved, missing, nextNodes, nextProvisions, abstract, needsOwnerChoice } = resolveField(
        state,
        field,
        false,
      );
      if (needsOwnerChoice && !allowOwnerChoice && !errors.has(coord)) {
        errors.set(
          coord,
          new Error(
            `The path "${path}" needs the contextual resolver of "${coord}" because no other resolver of the field` +
              ` can resolve it there. ` +
              contextRouterCompatibilityVersionMessage(
                'A choice between contextual and other resolvers',
                ROUTER_COMPATIBILITY_VERSION_THREE,
                version,
              ),
          ),
        );
        continue;
      }
      const blockedRoute = missing.size
        ? `A resolver for "${coord}" requires an ancestor that provides ${[...missing].join(', ')}.`
        : state.blockedRoute;
      if (!resolved && blockedRoute && !errors.has(coord)) {
        errors.set(coord, new Error(`The path "${path}" cannot be satisfied. ${blockedRoute}`));
      }
      if (!nextNodes.size) continue;
      contexts ??= bindContexts(state);
      for (const [typeName, nodes] of nextNodes) {
        pending.push({
          typeName,
          nodes,
          contexts,
          provided: nextProvisions,
          path: abstract ? `${path} ... on ${typeName}` : path,
          blockedRoute,
        });
      }
    }
  }

  for (const root of graph.rootNodeByTypeName.values()) {
    const state: State = {
      typeName: root.typeName,
      nodes: new Set(),
      contexts: new Set(),
      provided: new Set(),
      path: root.typeName,
    };
    advance(state, root.fieldDataByName.keys());
  }
  for (let i = 0; i < pending.length; i++) {
    const state = pending[i];
    expandEntityNodes(state.nodes);
    const key = resolverStateKey(state.nodes, state.provided, !!state.blockedRoute);
    // A path that works with fewer contexts can use the same resolvers with additional contexts.
    const checked = getValueOrDefault(visited, key, () => []);
    if (checked.some((contexts) => contexts.isSubsetOf(state.contexts))) continue;
    checked.push(state.contexts);
    const fields = new Set<string>();
    for (const node of state.nodes) {
      for (const field of node.fieldDataByName.keys()) fields.add(field);
    }
    advance(state, fields);
  }
  return [...errors.values()];
}
