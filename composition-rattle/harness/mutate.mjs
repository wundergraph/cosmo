// Writes random variations of recorded calls and of small generated graphs, most of them invalid in some way:
// node mutate.mjs <seed> <calls> <output.jsonl> <calls.jsonl>...
import { createRequire } from 'node:module';
import { readFileSync, writeFileSync } from 'node:fs';
import { contractCall, graphCall, randomSource } from './factory.mjs';

const require = createRequire(new URL('../../composition/package.json', import.meta.url));
const { parse, print, visit } = require('graphql');
const [seed, count, output, ...files] = process.argv.slice(2);
const random = randomSource(Number(seed));
const { below, chance, pick } = random;

const recorded = files.flatMap((file) =>
  readFileSync(file, 'utf8')
    .trim()
    .split('\n')
    .map((line) => JSON.parse(line)),
);
const read = (sdl) => {
  try {
    return parse(sdl, { noLocation: true });
  } catch {
    return undefined;
  }
};
const sources = recorded.filter(({ subgraphs }) => subgraphs.length > 0 && subgraphs.every(({ sdl }) => read(sdl)));

// Directives by the kind of node they were used on.
const directives = new Map();
const fieldSets = new Set();
for (const { subgraphs } of sources) {
  for (const { sdl } of subgraphs) {
    visit(read(sdl), {
      enter(node) {
        for (const directive of node.directives ?? []) {
          if (
            ['edfs__', 'openfed__', 'link', 'composeDirective'].some((prefix) =>
              directive.name.value.startsWith(prefix),
            )
          ) {
            continue;
          }
          const kind = node.kind.replace('Extension', 'Definition');
          if (!directives.has(kind)) {
            directives.set(kind, new Map());
          }
          directives.get(kind).set(print(directive), directive);
          for (const argument of directive.arguments) {
            if (argument.name.value === 'fields' && argument.value.kind === 'StringValue') {
              fieldSets.add(argument.value.value);
            }
          }
        }
      },
    });
  }
}
const directivePool = new Map(
  [...directives].map(([kind, pool]) => {
    const byName = Map.groupBy(pool.values(), ({ name }) => name.value);
    return [kind, [...byName.values()]];
  }),
);
const fieldSetPool = [...fieldSets];

const LISTS = ['definitions', 'fields', 'directives', 'arguments', 'values', 'types', 'interfaces', 'operationTypes'];

// Every list of nodes, with the node that it belongs to.
function listsOf(documents) {
  const lists = [];
  const walk = (node, document) => {
    for (const key of LISTS) {
      if (Array.isArray(node[key])) {
        lists.push({ document, key, list: node[key], node });
        node[key].forEach((child) => walk(child, document));
      }
    }
  };
  documents.forEach((document) => walk(document, document));
  return lists;
}

const copy = (value) => structuredClone(value);

function mutateType(type) {
  if (chance(0.5)) {
    return type.kind === 'NonNullType' ? type.type : { kind: 'NonNullType', type };
  }
  if (type.kind === 'NonNullType') {
    return { ...type, type: { kind: 'ListType', type: type.type } };
  }
  return type.kind === 'ListType' ? type.type : { kind: 'ListType', type };
}

function renameType(type, name) {
  return type.kind === 'NamedType'
    ? { ...type, name: { kind: 'Name', value: name } }
    : { ...type, type: renameType(type.type, name) };
}

function mutate(documents) {
  const lists = listsOf(documents).filter(({ list, key }) => list.length > 0 || key === 'directives');
  const filled = lists.filter(({ list }) => list.length > 0);
  if (filled.length === 0) {
    return;
  }
  const typeNames = [
    ...new Set(documents.flatMap(({ definitions }) => definitions.map(({ name }) => name?.value).filter(Boolean))),
    'String',
    'ID',
    'Int',
  ];
  const typed = filled.filter(
    ({ key, node }) => key === 'fields' || (key === 'arguments' && node.kind !== 'Directive'),
  );
  switch (below(11)) {
    case 0: {
      const { list } = pick(filled);
      list.splice(below(list.length), 1);
      return;
    }
    case 1:
    case 2: {
      const annotated = lists.filter(({ key }) => key === 'directives');
      if (annotated.length === 0) {
        return;
      }
      const { list, node } = pick(annotated);
      const pool = directivePool.get(node.kind.replace('Extension', 'Definition'));
      if (pool) {
        list.push(copy(pick(pick(pool))));
      }
      return;
    }
    case 3: {
      if (typed.length > 0) {
        const child = pick(pick(typed).list);
        child.type = mutateType(child.type);
      }
      return;
    }
    case 4: {
      if (typed.length > 0) {
        const child = pick(pick(typed).list);
        child.type = renameType(child.type, pick(typeNames));
      }
      return;
    }
    case 5:
    case 6: {
      // Adds a child of one list to another of the same kind, in any subgraph.
      const from = pick(filled.filter(({ key }) => key !== 'directives' && key !== 'operationTypes'));
      if (from) {
        const targets = filled.filter(
          ({ key, node }) => key === from.key && (key !== 'arguments' || node.kind === from.node.kind),
        );
        pick(targets).list.push(copy(pick(from.list)));
      }
      return;
    }
    case 7: {
      const { list } = pick(filled.filter(({ key }) => key !== 'directives'));
      const [first, second] = [pick(list), pick(list)];
      if (first.name && second.name) {
        first.name = {
          ...first.name,
          value: chance(0.2) ? `${second.name.value}x` : (pick(pick(filled).list).name?.value ?? second.name.value),
        };
      }
      return;
    }
    case 8: {
      const used = filled
        .filter(({ key, node }) => key === 'arguments' && node.kind === 'Directive')
        .flatMap(({ list }) => list);
      const sets = used.filter(({ name, value }) => name.value === 'fields' && value.kind === 'StringValue');
      if (sets.length > 0) {
        const target = pick(sets);
        const names = documents.flatMap(({ definitions }) =>
          definitions.flatMap(({ fields }) => (fields ?? []).map(({ name }) => name.value)),
        );
        const others = sets.map(({ value }) => value.value);
        const text = pick([
          pick(fieldSetPool),
          pick(others),
          pick(names),
          `${pick(names)} ${pick(names)}`,
          `${target.value.value} ${pick(names)}`,
        ]);
        target.value = { kind: 'StringValue', value: text ?? '' };
      }
      return;
    }
    case 9: {
      const keys = filled
        .filter(({ key }) => key === 'directives')
        .flatMap(({ list }) => list)
        .filter(({ name }) => name.value === 'key');
      if (keys.length > 0) {
        const key = pick(keys);
        const isPlain = !key.arguments.some(({ name }) => name.value === 'resolvable');
        key.arguments = isPlain
          ? [
              ...key.arguments,
              {
                kind: 'Argument',
                name: { kind: 'Name', value: 'resolvable' },
                value: { kind: 'BooleanValue', value: chance(0.2) },
              },
            ]
          : key.arguments.filter(({ name }) => name.value !== 'resolvable');
      }
      return;
    }
    default: {
      const { definitions } = pick(documents);
      const definition = pick(documents.flatMap((document) => document.definitions));
      if (definition) {
        definitions.push(copy(definition));
      }
    }
  }
}

const calls = [];
while (calls.length < Number(count)) {
  let source;
  if (chance(0.3)) {
    const options = {
      subgraphCount: chance(0.1) ? 10 : 2 + below(4),
      seed: below(1e6),
      entitiesPerSubgraph: 1 + below(2),
      extensionsPerSubgraph: 1 + below(3),
      features: { interfaceObjectTags: chance(0.05) },
    };
    source = chance(0.1) ? contractCall(options) : graphCall(options);
  } else {
    source = pick(sources);
  }
  const documents = source.subgraphs.map(({ sdl }) => read(sdl));
  const edits = 1 + below(chance(0.3) ? 6 : 2);
  for (let edit = 0; edit < edits; edit++) {
    mutate(documents);
  }
  const call = {
    ...source,
    subgraphs: source.subgraphs.map((subgraph, index) => ({ ...subgraph, sdl: print(documents[index]) })),
    test: `seed ${seed} call ${calls.length} from ${source.test}`,
  };
  if (call.subgraphs.length > 2 && chance(0.1)) {
    call.subgraphs.splice(below(call.subgraphs.length), 1);
  }
  if (!call.subgraphs.every(({ sdl }) => read(sdl))) {
    continue;
  }
  if (call.kind === 'federate') {
    if (chance(0.1)) {
      call.options = { [pick(['disableResolvabilityValidation', 'ignoreExternalKeys'])]: true };
    } else if (chance(0.15)) {
      const tags = [
        ...new Set(
          call.subgraphs.flatMap(({ sdl }) => [...sdl.matchAll(/@tag\(name: "([^"]+)"/g)].map(([, tag]) => tag)),
        ),
      ];
      if (tags.length > 0) {
        const isExclude = chance(0.6);
        call.kind = 'contract';
        call.contract = {
          exclude: isExclude ? random.sample(tags, 1 + below(2)) : [],
          include: isExclude ? [] : random.sample(tags, 1 + below(2)),
        };
      }
    }
  }
  calls.push(call);
}
writeFileSync(output, calls.map((call) => JSON.stringify(call)).join('\n') + '\n');
