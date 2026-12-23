// Generates supergraphs that use the federation features which are costly to check.
// Usage: node factory.mjs <subgraphs> [seed] [output.jsonl]
// The same arguments always give the same graph.
import { writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

export function randomSource(seed) {
  let state = seed >>> 0 || 1;
  const next = () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let word = Math.imul(state ^ (state >>> 15), state | 1);
    word ^= word + Math.imul(word ^ (word >>> 7), word | 61);
    return ((word ^ (word >>> 14)) >>> 0) / 4294967296;
  };
  const below = (limit) => Math.floor(next() * limit);
  return {
    below,
    chance: (probability) => next() < probability,
    pick: (items) => items[below(items.length)],
    sample(items, count) {
      const rest = [...items];
      const picked = [];
      while (picked.length < count && rest.length > 0) {
        picked.push(...rest.splice(below(rest.length), 1));
      }
      return picked;
    },
  };
}

const NOUNS = [
  'Account',
  'Invoice',
  'Product',
  'Shipment',
  'Review',
  'Ticket',
  'Campaign',
  'Device',
  'Employee',
  'Vendor',
];
const ATTRIBUTES = [
  'status',
  'label',
  'score',
  'total',
  'notes',
  'origin',
  'rank',
  'summary',
  'weight',
  'history',
  'owner',
];
const SCALARS = ['String', 'Int', 'Float', 'Boolean', 'ID', 'DateTime', 'JSON'];
const ROLES = ['admin', 'billing', 'support', 'audit', 'sales'];
const TAGS = ['public', 'internal', 'partner', 'beta'];

const IMPORTS = [
  '@authenticated',
  '@composeDirective',
  '@external',
  '@extends',
  '@inaccessible',
  '@interfaceObject',
  '@key',
  '@override',
  '@provides',
  '@requires',
  '@requiresScopes',
  '@shareable',
  '@tag',
  'FieldSet',
];

// Each key style makes the resolvability check follow a different kind of route between subgraphs.
const KEY_STYLES = ['single', 'alternate', 'composite', 'nested'];

const KEY_FIELDS = {
  alternate: { keys: ['id', 'sku region'], fields: ['id: ID!', 'sku: String!', 'region: String!'] },
  composite: { keys: ['tenant id'], fields: ['tenant: String!', 'id: ID!'] },
  nested: { keys: ['id organization { id region { code } }'], fields: ['id: ID!', 'organization: Organization!'] },
  single: { keys: ['id'], fields: ['id: ID!'] },
};

const SHARED_TYPES = {
  Address: ['street: String!', 'city: String!', 'country: CountryCode!', 'location: GeoPoint'],
  GeoPoint: ['latitude: Float!', 'longitude: Float!'],
  Money: ['amount: Float!', 'currency: Currency!'],
  Organization: ['id: ID!', 'region: Region!'],
  PageInfo: ['hasNextPage: Boolean!', 'endCursor: String'],
  Region: ['code: String!', 'name: String'],
};
const SHARED_NEEDS = { Address: ['GeoPoint'], Organization: ['Region'] };

export function generateGraph({
  subgraphCount,
  seed = 1,
  entitiesPerSubgraph = 4,
  extensionsPerSubgraph = 8,
  features = {},
}) {
  const random = randomSource(seed * 7919 + subgraphCount);
  const has = (feature) => features[feature] !== false;
  const names = Array.from({ length: subgraphCount }, (_, index) => `subgraph-${String(index).padStart(3, '0')}`);

  // Event-driven subgraphs have no resolvers, so they neither own nor extend entities.
  const isEventDriven = (index) => has('events') && index % 10 === 9;

  const entities = [];
  names.forEach((_, home) => {
    if (isEventDriven(home)) {
      return;
    }
    for (let index = 0; index < entitiesPerSubgraph; index++) {
      const style = KEY_STYLES[(home + index) % KEY_STYLES.length];
      entities.push({
        fields: [],
        home,
        name: `${NOUNS[(home * entitiesPerSubgraph + index) % NOUNS.length]}${home}x${index}`,
        style: has('keys') ? style : 'single',
        visitors: new Set(),
      });
    }
  });
  const entityInterfaces = [];
  if (has('interfaceObject')) {
    for (let home = 0; home < subgraphCount; home += 10) {
      entityInterfaces.push({
        guests: new Set(),
        home,
        name: `Media${home}`,
        types: [`Video${home}`, `Audio${home}`, `Photo${home}`],
      });
    }
  }

  const graphs = names.map((name, index) => ({
    enums: new Map(),
    index,
    inputs: new Map(),
    lines: [],
    name,
    query: [],
    mutation: [],
    subscription: [],
    shared: new Set(),
    scalars: new Set(),
    types: [],
    stubs: new Map(),
    provided: new Map(),
  }));

  function share(graph, type) {
    if (graph.shared.has(type)) {
      return;
    }
    graph.shared.add(type);
    for (const need of SHARED_NEEDS[type] ?? []) {
      share(graph, need);
    }
    if (type === 'Address') {
      graph.enums.set('CountryCode', ['DE', 'US', 'FR', 'IN']);
    }
    if (type === 'Money') {
      graph.enums.set('Currency', ['EUR', 'USD', 'INR']);
    }
  }

  function use(graph, scalar) {
    if (scalar === 'DateTime' || scalar === 'JSON') {
      graph.scalars.add(scalar);
    }
    return scalar;
  }

  function needKeyTypes(graph, entity) {
    if (entity.style === 'nested') {
      share(graph, 'Organization');
    }
  }

  // Lets a subgraph name an entity that it adds nothing to.
  function refer(graph, entity) {
    if (entity.home !== graph.index && !entity.visitors.has(graph.index) && !graph.stubs.has(entity)) {
      graph.stubs.set(entity, random.pick(KEY_FIELDS[entity.style].keys));
      needKeyTypes(graph, entity);
    }
    return entity.name;
  }

  function protection() {
    if (has('authorization') && random.chance(0.06)) {
      return random.chance(0.4)
        ? ' @authenticated'
        : ` @requiresScopes(scopes: [["read:${random.pick(ROLES)}", "read:all"], ["${random.pick(ROLES)}"]])`;
    }
    return '';
  }

  function annotations() {
    let text = '';
    if (has('tags') && random.chance(0.15)) {
      text += ` @tag(name: "${random.pick(TAGS)}")`;
    }
    if (random.chance(0.05)) {
      text += ` @deprecated(reason: "Use another field.")`;
    }
    return text + protection();
  }

  function describe(text) {
    return random.chance(0.35) ? `  """${text}"""\n` : '';
  }

  // A field's arguments, type and directives, with the types that it needs added to the subgraph.
  function fieldOf(graph, fieldName) {
    const roll = random.below(100);
    if (roll < 40) {
      const isNullLevelDeclared = has('semanticNonNull') && random.chance(0.08);
      const weight = has('cost') && random.chance(0.08) ? ` @cost(weight: ${1 + random.below(20)})` : '';
      const audit =
        has('composeDirective') && random.chance(0.06)
          ? ` @audit(level: ${random.below(5)}, by: ["${random.pick(ROLES)}"])`
          : '';
      const type = `${use(graph, random.pick(SCALARS))}${!isNullLevelDeclared && random.chance(0.3) ? '!' : ''}`;
      graph.isAudited ||= audit !== '';
      return `${fieldName}: ${type}${isNullLevelDeclared ? ' @semanticNonNull' : ''}${weight}${audit}${annotations()}`;
    }
    if (roll < 55) {
      const type = random.pick(['Address', 'Money', 'GeoPoint']);
      share(graph, type);
      return `${fieldName}: ${random.pick([type, `${type}!`, `[${type}!]!`])}${annotations()}`;
    }
    if (roll < 78) {
      const target = refer(graph, random.pick(entities));
      const type = random.pick([target, `[${target}!]!`, `[${target}]`]);
      const cost = has('cost') && type.startsWith('[') ? ' @listSize(assumedSize: 10)' : '';
      return `${fieldName}(first: Int = 10, after: String): ${type}${cost}${annotations()}`;
    }
    if (roll < 90) {
      const enumName = `State${graph.index % 7}`;
      graph.enums.set(enumName, ['OPEN', 'CLOSED', `STEP_${graph.index % 3}`]);
      return `${fieldName}: ${enumName}${annotations()}`;
    }
    const input = `${graph.lines.prefix}Filter`;
    graph.inputs.set(input, [
      'text: String',
      'limit: Int = 25',
      'ids: [ID!]',
      `nested: ${input}`,
      `since: ${use(graph, 'DateTime')}`,
    ]);
    return `${fieldName}(filter: ${input}): [String!]!${annotations()}`;
  }

  for (const graph of graphs) {
    graph.lines.prefix = `S${graph.index}`;
  }

  // Owners define their entities.
  for (const entity of entities) {
    const graph = graphs[entity.home];
    needKeyTypes(graph, entity);
    const count = 4 + random.below(4);
    for (const [index, attribute] of random.sample(ATTRIBUTES, count).entries()) {
      const name = `${attribute}${index}`;
      entity.fields.push({ name, text: fieldOf(graph, name) });
    }
    entity.fields.push({ name: 'base', text: 'base: Int!' }, { name: 'caption', text: 'caption: String' });
  }

  // Other subgraphs add fields to entities, and some need or provide a field of the owner.
  for (const graph of graphs.filter(({ index }) => !isEventDriven(index))) {
    for (const entity of random.sample(entities, Math.min(extensionsPerSubgraph, entities.length))) {
      if (entity.home === graph.index || entity.visitors.has(graph.index)) {
        continue;
      }
      entity.visitors.add(graph.index);
      graph.stubs.delete(entity);
      needKeyTypes(graph, entity);
      // With two keys, a subgraph that has only the second is reached through the owner.
      const key = random.pick(KEY_FIELDS[entity.style].keys);
      const fields = [];
      const mark = `${graph.lines.prefix.toLowerCase()}`;
      for (let index = 0, count = 2 + random.below(3); index < count; index++) {
        fields.push(fieldOf(graph, `${mark}${random.pick(ATTRIBUTES)}${index}`));
      }
      if (has('requires') && random.chance(0.35)) {
        fields.push('base: Int! @external', `${mark}Derived: Float @requires(fields: "base")`);
      }
      if (has('override') && random.chance(0.1) && !entity.overridden) {
        const moved = entity.fields.find(
          ({ text }) => /^\w+: (String|Int|Float|Boolean|ID)!?$/.test(text) && !/^(base|caption)/.test(text),
        );
        if (moved) {
          entity.overridden = true;
          fields.push(`${moved.text} @override(from: "${names[entity.home]}")`);
        }
      }
      graph.types.push({ entity, fields, key });
    }
  }

  function keyFieldLines(entity, key) {
    return KEY_FIELDS[entity.style].fields.filter((field) => key.split(/[\s{}]+/).includes(field.split(':')[0]));
  }

  for (const entityInterface of entityInterfaces) {
    const others = names
      .map((_, index) => index)
      .filter((index) => index !== entityInterface.home && !isEventDriven(index));
    for (const guest of random.sample(others, Math.min(3, others.length))) {
      entityInterface.guests.add(guest);
    }
  }

  // Subscriptions and mutations on message brokers, which only refer to entities by key.
  function eventGraph({ index, name }) {
    const prefix = `S${index}`;
    const referred = random.sample(
      entities.filter(({ style }) => style === 'single'),
      3,
    );
    const subscriptions = [];
    const mutations = [];
    const queries = [];
    for (const [position, entity] of referred.entries()) {
      const field = `${prefix.toLowerCase()}${entity.name}`;
      const filter = `@openfed__subscriptionFilter(condition: { OR: [{ IN: { fieldPath: "id", values: ["{{ args.id }}"] } }, { NOT: { IN: { fieldPath: "id", values: ["${position}", "x"] } } }] })`;
      const source =
        position % 2 === 0
          ? `@edfs__natsSubscribe(subjects: ["${entity.name}.{{ args.id }}"], providerId: "nats")`
          : `@edfs__kafkaSubscribe(topics: ["${entity.name}"], providerId: "kafka")`;
      subscriptions.push(`${field}Changed(id: ID!): ${entity.name}! ${source} ${filter}`);
      mutations.push(
        `${field}Touched(id: ID!): edfs__PublishResult! @edfs__natsPublish(subject: "${entity.name}.{{ args.id }}", providerId: "nats")`,
      );
      queries.push(
        `${field}Requested(id: ID!): ${entity.name}! @edfs__natsRequest(subject: "${entity.name}.{{ args.id }}", providerId: "nats")`,
      );
    }
    const sdl = [
      'extend schema @link(url: "https://specs.apollo.dev/federation/v2.5", import: ["@key", "@external", "@shareable"])',
      'type edfs__PublishResult @shareable {\n  success: Boolean!\n}',
      ...[
        ['Query', queries],
        ['Mutation', mutations],
        ['Subscription', subscriptions],
      ]
        .filter(([, fields]) => fields.length > 0)
        .map(([type, fields]) => `type ${type} {\n${fields.map((line) => `  ${line}\n`).join('')}}`),
      ...referred.map(
        (entity) => `type ${entity.name} @key(fields: "id", resolvable: false) {\n  id: ID! @external\n}`,
      ),
    ];
    return { name, sdl: sdl.join('\n\n') + '\n', url: '' };
  }

  return graphs.map((graph) => {
    const { index, name } = graph;
    if (isEventDriven(index)) {
      return eventGraph(graph);
    }
    const prefix = graph.lines.prefix;
    const body = [];
    const owned = entities.filter(({ home }) => home === index);

    const local = `${prefix}Auditable`;
    body.push(`interface ${local} {\n  id: ID!\n  base: Int!\n}`);
    for (const entity of owned) {
      const keys = KEY_FIELDS[entity.style].keys.map((key) => `@key(fields: "${key}")`).join(' ');
      const lines = [...KEY_FIELDS[entity.style].fields, ...entity.fields.map(({ text }) => text)];
      const tag = has('tags') && has('typeTags') && random.chance(0.2) ? ` @tag(name: "${random.pick(TAGS)}")` : '';
      const isCached = has('cacheTag') && entity.style === 'single';
      const cacheTag = isCached ? ` @cacheTag(format: "${entity.name}-{$key.id}")` : '';
      body.push(
        `"""\n${entity.name} is owned by ${name}.\n"""\ntype ${entity.name} implements ${local} ${keys}${tag}${cacheTag} {\n` +
          lines.map((line) => `${describe(`The ${line.split(/[:(]/)[0]} of ${entity.name}.`)}  ${line}\n`).join('') +
          '}',
      );
      const inputs = entity.style === 'composite' ? 'tenant: String!, id: ID!' : 'id: ID!';
      graph.query.push(
        `${entity.name[0].toLowerCase()}${entity.name.slice(1)}(${inputs}): ${entity.name}${isCached ? ` @cacheTag(format: "${entity.name}-{$args.id}")` : ''}${protection()}`,
      );
    }
    for (const { entity, fields, key } of graph.types) {
      const lines = [...keyFieldLines(entity, key), ...fields];
      body.push(`type ${entity.name} @key(fields: "${key}") {\n${lines.map((line) => `  ${line}\n`).join('')}}`);
    }

    if (has('provides')) {
      // This subgraph can give the caption of some entities, but only through this one field.
      const target = entities[(index * 3 + 1) % entities.length];
      const isFree = target.home !== index && !target.visitors.has(index);
      if (isFree) {
        const key = graph.stubs.get(target) ?? KEY_FIELDS[target.style].keys[0];
        graph.stubs.delete(target);
        target.visitors.add(index);
        needKeyTypes(graph, target);
        body.push(
          `type ${target.name} @key(fields: "${key}") {\n` +
            [...keyFieldLines(target, key), 'caption: String @external'].map((line) => `  ${line}\n`).join('') +
            '}',
        );
        graph.query.push(`${prefix.toLowerCase()}Spotlight: [${target.name}!]! @provides(fields: "caption")`);
      }
    }

    for (const { guests, home, name: interfaceName, types } of entityInterfaces) {
      if (home === index) {
        body.push(`interface ${interfaceName} @key(fields: "id") {\n  id: ID!\n  title: String!\n}`);
        types.forEach((type, position) =>
          body.push(
            `type ${type} implements ${interfaceName} @key(fields: "id") {\n  id: ID!\n  title: String!\n  size${position}: Int\n}`,
          ),
        );
        graph.query.push(`${interfaceName[0].toLowerCase()}${interfaceName.slice(1)}s: [${interfaceName}!]!`);
      }
      if (guests.has(index)) {
        body.push(
          `type ${interfaceName} @key(fields: "id") @interfaceObject {\n  id: ID!\n  ${prefix.toLowerCase()}Rating: Float${has('interfaceObjectTags') ? annotations() : protection()}\n}`,
        );
      }
    }

    const members = [...owned.map((entity) => entity.name)];
    body.push(`union ${prefix}Match = ${members.join(' | ')}`);
    body.push(`union SearchResult = ${members.slice(0, 2).join(' | ')}`);
    graph.query.push(`${prefix.toLowerCase()}Match(text: String!, limit: Int! = 5): [${prefix}Match!]!`);
    graph.query.push(`${prefix.toLowerCase()}Search(text: String!): [SearchResult!]!`);
    graph.query.push(`${prefix.toLowerCase()}Audits: [${local}!]!`);

    // Value types that only this subgraph has, in a chain that has to be walked.
    body.push(
      `type ${prefix}Report {\n  title: String!\n  sections: [${prefix}Section!]!\n  subject: ${refer(graph, random.pick(entities))}\n}`,
      `type ${prefix}Section {\n  heading: String\n  entries: [${prefix}Entry!]!\n}`,
      `type ${prefix}Entry {\n  text: String!\n  about: ${refer(graph, random.pick(entities))}\n  parent: ${prefix}Section\n}`,
    );
    graph.query.push(`${prefix.toLowerCase()}Report(id: ID!): ${prefix}Report`);

    share(graph, 'PageInfo');
    if (index % 5 === 0) {
      graph.query.push('paging: PageInfo! @shareable');
    }
    if (index % 8 < 2) {
      share(graph, 'Address');
      graph.query.push(`headquarters: Address @shareable`);
    }

    graph.inputs.set(
      'RangeInput',
      index % 4 === 0 ? ['from: Float', 'to: Float', 'unit: String'] : ['from: Float!', 'to: Float'],
    );
    graph.enums.set('SortOrder', ['ASC', 'DESC']);
    graph.enums.set('Channel', index % 6 === 0 ? ['WEB', 'STORE', 'PHONE'] : ['WEB', 'STORE']);
    graph.query.push(
      `${prefix.toLowerCase()}Range(range: RangeInput!, order: SortOrder! = ASC, channel: Channel): Int`,
    );
    graph.query.push(`${prefix.toLowerCase()}Order: SortOrder`);
    if (has('oneOf') && index % 3 === 0) {
      graph.inputs.set(`${prefix}Choice`, [
        'id: ID',
        'range: RangeInput',
        `tag: String${has('cost') ? ' @cost(weight: 2)' : ''}`,
      ]);
      graph.query.push(`${prefix.toLowerCase()}Choose(by: ${prefix}Choice!): [ID!]!`);
    }

    const [first] = owned;
    if (first) {
      graph.inputs.set(`${prefix}CreateInput`, [
        'name: String!',
        'amount: Float = 1.5',
        'range: RangeInput',
        'active: Boolean! = true',
      ]);
      graph.mutation.push(`create${first.name}(input: ${prefix}CreateInput!): ${first.name}!${protection()}`);
      graph.subscription.push(`on${first.name}(id: ID!): ${first.name}`);
    }
    if (has('inaccessible') && random.chance(0.3)) {
      graph.enums.set(`${prefix}Secret`, ['LOW', 'HIGH @inaccessible']);
      body.push(`type ${prefix}Hidden @inaccessible {\n  code: String\n}`);
      graph.query.push(
        `${prefix.toLowerCase()}Hidden: ${prefix}Hidden @inaccessible`,
        `${prefix.toLowerCase()}Secret: ${prefix}Secret`,
      );
    }

    for (const [entity, key] of graph.stubs) {
      body.push(
        `type ${entity.name} @key(fields: "${key}", resolvable: false) {\n${keyFieldLines(entity, key)
          .map((line) => `  ${line}\n`)
          .join('')}}`,
      );
    }
    for (const type of [...graph.shared].sort()) {
      body.push(`type ${type} @shareable {\n${SHARED_TYPES[type].map((line) => `  ${line}\n`).join('')}}`);
    }
    for (const [enumName, values] of graph.enums) {
      body.push(`enum ${enumName} {\n${[...values].map((value) => `  ${value}\n`).join('')}}`);
    }
    for (const [input, fields] of graph.inputs) {
      fields.filter((field) => field.includes('DateTime')).forEach(() => graph.scalars.add('DateTime'));
      body.push(
        `input ${input}${input.endsWith('Choice') ? ' @oneOf' : ''} {\n${fields.map((line) => `  ${line}\n`).join('')}}`,
      );
    }
    for (const scalar of [...graph.scalars].sort()) {
      body.push(`scalar ${scalar}`);
    }

    // Some subgraphs name their root types otherwise, and some extend them.
    const renamed = index % 7 === 3;
    const root = (type) => (renamed ? `${prefix}${type}Root` : type);
    const keyword = index % 3 === 1 && !renamed ? 'extend type' : 'type';
    for (const [type, fields] of [
      ['Query', graph.query],
      ['Mutation', graph.mutation],
      ['Subscription', graph.subscription],
    ]) {
      if (fields.length > 0) {
        body.push(`${keyword} ${root(type)} {\n${fields.map((line) => `  ${line}\n`).join('')}}`);
      }
    }
    const operations = renamed
      ? ` {\n  query: ${root('Query')}\n  mutation: ${root('Mutation')}\n  subscription: ${root('Subscription')}\n}`
      : '';
    const link = `@link(url: "https://specs.apollo.dev/federation/v2.5", import: [${IMPORTS.map((item) => `"${item}"`).join(', ')}])`;
    const audit = graph.isAudited
      ? '\n  @link(url: "https://example.com/audit/v1.0", import: ["@audit"])\n  @composeDirective(name: "@audit")'
      : '';
    if (graph.isAudited) {
      body.push('directive @audit(level: Int! = 1, by: [String!]) on FIELD_DEFINITION');
    }
    const header = `${renamed ? 'schema' : 'extend schema'}\n  ${link}${audit}${operations}`;
    return { name, sdl: [header, ...body].join('\n\n') + '\n', url: `http://${name}.example/graphql` };
  });
}

export const graphCall = (options) => ({
  kind: 'federate',
  subgraphs: generateGraph(options),
  test: `factory ${JSON.stringify(options)}`,
});

// The same graph with a contract for partners and one for the public.
export const contractCall = (options) => ({
  // Hiding a type is an error as long as anything refers to it.
  ...graphCall({ ...options, features: { typeTags: false, ...options.features } }),
  contracts: [
    { exclude: ['internal'], include: [], name: 'partners' },
    { exclude: ['internal', 'partner', 'beta'], include: [], name: 'public' },
  ],
  kind: 'with-contracts',
});

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const [count = '50', seed = '1', output] = process.argv.slice(2);
  const call = graphCall({ seed: Number(seed), subgraphCount: Number(count) });
  if (output) {
    writeFileSync(output, JSON.stringify(call) + '\n');
  }
  const bytes = call.subgraphs.reduce((sum, { sdl }) => sum + sdl.length, 0);
  const lines = call.subgraphs.reduce((sum, { sdl }) => sum + sdl.split('\n').length, 0);
  console.log({ bytes, linesPerSubgraph: Math.round(lines / call.subgraphs.length), subgraphs: call.subgraphs.length });
}
