// Checks the paths in "unresolvable" errors against the SDL of the subgraphs, independently of both engines:
// node oracle.mjs <calls.jsonl> <results.jsonl>
// It walks one path, and keeps the set of subgraphs that have the object at hand. A key adds each subgraph that can be
// entered by it, if one of the subgraphs at hand has the fields of the key. The last field must have no resolver.
import { createRequire } from 'node:module';
import { readFileSync } from 'node:fs';

const require = createRequire(new URL('../../composition/package.json', import.meta.url));
const { parse, print } = require('graphql');
const [callsPath, resultsPath] = process.argv.slice(2);
const read = (path) =>
  readFileSync(path, 'utf8')
    .trim()
    .split('\n')
    .map((line) => JSON.parse(line));

const OPERATIONS = { mutation: 'Mutation', query: 'Query', subscription: 'Subscription' };
const argumentOf = (directive, name) => directive.arguments.find((argument) => argument.name.value === name)?.value;
const directivesOf = (node, name) => (node.directives ?? []).filter((directive) => directive.name.value === name);
const normalized = (fieldSet) => {
  const sorted = (set) =>
    set.selections
      .map((selection) =>
        selection.selectionSet
          ? `${selection.name?.value ?? print(selection.typeCondition)} { ${sorted(selection.selectionSet)} }`
          : selection.name.value,
      )
      .sort()
      .join(' ');
  return sorted(parse(`{ ${fieldSet} }`).definitions[0].selectionSet);
};
const namedType = (type) => (type.type ? namedType(type.type) : type.name.value);

function readSubgraph({ name, sdl }) {
  const renamed = new Map();
  const types = new Map();
  const { definitions } = parse(sdl);
  for (const { kind, operationTypes } of definitions) {
    if (kind.startsWith('Schema')) {
      (operationTypes ?? []).forEach(({ operation, type }) => renamed.set(type.name.value, OPERATIONS[operation]));
    }
  }
  // Fields that some @provides names. Where it applies isn't judged, so they count as available.
  const provided = new Set((sdl.match(/@provides\([^)]*\)/g) ?? []).flatMap((text) => text.match(/\w+/g)));
  const isRenamed = (type) => renamed.get(type) ?? type;
  for (const definition of definitions) {
    if (!definition.fields && !definition.types) {
      continue;
    }
    if (definition.kind.startsWith('Input')) {
      continue;
    }
    const typeName = isRenamed(definition.name.value);
    const type = types.get(typeName) ?? {
      fields: new Map(),
      interfaces: new Set(),
      isInterfaceObject: false,
      isObject: definition.kind.startsWith('Object'),
      keys: new Map(),
      members: new Set(),
    };
    types.set(typeName, type);
    definition.interfaces?.forEach((node) => type.interfaces.add(node.name.value));
    definition.types?.forEach((node) => type.members.add(node.name.value));
    type.isInterfaceObject ||= directivesOf(definition, 'interfaceObject').length > 0;
    const isExternal = directivesOf(definition, 'external').length > 0;
    type.isExtension ||= definition.kind.endsWith('Extension') || directivesOf(definition, 'extends').length > 0;
    for (const key of directivesOf(definition, 'key')) {
      type.keys.set(normalized(argumentOf(key, 'fields').value), argumentOf(key, 'resolvable')?.value !== false);
    }
    for (const field of definition.fields ?? []) {
      type.fields.set(field.name.value, {
        from: directivesOf(field, 'override').map((directive) => argumentOf(directive, 'from').value),
        isExternal: (isExternal || directivesOf(field, 'external').length > 0) && !provided.has(field.name.value),
        type: isRenamed(namedType(field.type)),
      });
    }
  }
  return { name, types };
}

class Walk {
  constructor(subgraphs) {
    this.subgraphs = subgraphs;
    this.overridden = new Set();
    for (const { types } of subgraphs) {
      for (const [typeName, { fields }] of types) {
        for (const [fieldName, { from }] of fields) {
          from.forEach((name) => this.overridden.add(`${name}/${typeName}.${fieldName}`));
        }
      }
    }
  }

  // What a subgraph knows about an object: its own definition, and interface objects that stand for it.
  *definitions(subgraph, typeName) {
    const type = subgraph.types.get(typeName);
    if (type) {
      yield [typeName, type];
    }
    for (const [name, other] of subgraph.types) {
      if (
        other.isInterfaceObject &&
        name !== typeName &&
        this.subgraphs.some(({ types }) => types.get(typeName)?.interfaces.has(name))
      ) {
        yield [name, other];
      }
    }
  }

  resolver(subgraph, typeName, fieldName) {
    for (const [name, type] of this.definitions(subgraph, typeName)) {
      const field = type.fields.get(fieldName);
      // Extensions declare the fields of their keys as external, but can resolve them.
      const isKeyOfExtension =
        type?.isExtension && [...type.keys.keys()].some((key) => key.match(/\w+/g).includes(fieldName));
      if (
        field &&
        (!field.isExternal || isKeyOfExtension) &&
        !this.overridden.has(`${subgraph.name}/${name}.${fieldName}`)
      ) {
        return field;
      }
    }
    return undefined;
  }

  has(subgraph, typeName, key) {
    const check = (type, selections) =>
      selections.every(({ name, selectionSet }) => {
        const field = this.resolver(subgraph, type, name.value);
        return field && (!selectionSet || check(field.type, selectionSet.selections));
      });
    return check(typeName, parse(`{ ${key} }`).definitions[0].selectionSet.selections);
  }

  close(typeName, atHand) {
    for (let hasGrown = true; hasGrown; ) {
      hasGrown = false;
      for (const target of this.subgraphs) {
        if (atHand.has(target)) {
          continue;
        }
        for (const [, { keys }] of this.definitions(target, typeName)) {
          for (const [key, isResolvable] of keys) {
            if (isResolvable && [...atHand].some((source) => this.has(source, typeName, key))) {
              atHand.add(target);
              hasGrown = true;
            }
          }
        }
      }
    }
  }

  canBe(subgraph, typeName, object) {
    const type = subgraph.types.get(typeName);
    return (
      typeName === object ||
      type.isInterfaceObject ||
      type.members.has(object) ||
      subgraph.types.get(object)?.interfaces.has(typeName)
    );
  }

  // The subgraphs that could resolve the last field of a path.
  resolvers(operation, steps, last) {
    let atHand = new Set(this.subgraphs);
    let typeName = OPERATIONS[operation];
    let isRoot = true;
    let returned = new Map();
    for (const step of steps) {
      if (step.startsWith('... on ')) {
        const object = step.slice('... on '.length);
        // A subgraph that returns other types there can't be asked for this one.
        atHand = new Set([...atHand].filter((subgraph) => this.canBe(subgraph, returned.get(subgraph), object)));
        typeName = object;
        continue;
      }
      if (!isRoot) {
        this.close(typeName, atHand);
      }
      isRoot = false;
      const resolving = [...atHand].filter((subgraph) => this.resolver(subgraph, typeName, step));
      if (resolving.length === 0) {
        return undefined;
      }
      const parent = typeName;
      const returnedType = (subgraph) => this.resolver(subgraph, parent, step).type;
      typeName = returnedType(resolving[0]);
      atHand = new Set(resolving);
      returned = new Map(resolving.map((subgraph) => [subgraph, returnedType(subgraph)]));
    }
    this.close(typeName, atHand);
    return [...atHand].filter((subgraph) => this.resolver(subgraph, typeName, last));
  }
}

const [calls, results] = [callsPath, resultsPath].map(read);
const counts = { truncated: 0, unresolvable: 0, wrong: 0 };
calls.forEach((call, index) => {
  const errors = (results[index].errors ?? []).filter((error) =>
    error.includes('is unresolvable at the following path'),
  );
  if (errors.length === 0) {
    return;
  }
  const walk = new Walk(call.subgraphs.map(readSubgraph));
  for (const error of errors) {
    const lines = error.split('\n').slice(1);
    const end = lines.findIndex((line) => line.includes('<--'));
    const path = lines.slice(0, end).map((line) => line.trim().replace(/ \{$/, ''));
    if (path.some((step) => step.includes('truncated'))) {
      counts.truncated++;
      continue;
    }
    const last = lines[end].trim().split(' ')[0];
    const resolvers = walk.resolvers(path[0], path.slice(1), last);
    if (resolvers === undefined || resolvers.length > 0) {
      if (counts.wrong++ < Number(process.env.SHOW ?? 8)) {
        console.log(
          `line ${index + 1}: ${path.join(' > ')} > ${last}: ${resolvers ? resolvers.map(({ name }) => name) : 'the path itself has no resolver'}`,
        );
      }
    } else {
      counts.unresolvable++;
    }
  }
});
console.log(counts);
