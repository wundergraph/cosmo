// Stands in for `composition/src` while its tests run, and answers with the engine instead of the TypeScript code.
// Everything that doesn't compose or normalize still comes from the package. Set `ENGINE` to the engine's executable.
import { spawnSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { type DirectiveDefinitionNode, Kind, buildASTSchema, parse as parseDocument, print } from 'graphql';
import * as original from '../../composition/src';

export * from '../../composition/src';

const engine = process.env.ENGINE ?? new URL('../engine/bazel-bin/cli/cli.o3', import.meta.url).pathname;
const sources = new WeakMap<object, string>();

function run(call: object) {
  const directory = mkdtempSync(join(tmpdir(), 'compose-'));
  try {
    const [input, output] = [join(directory, 'call.jsonl'), join(directory, 'result.jsonl')];
    writeFileSync(input, JSON.stringify(call) + '\n');
    const { status, stderr } = spawnSync(engine, [input, output], { encoding: 'utf8' });
    if (status !== 0) {
      throw new Error(`the engine failed: ${stderr}`);
    }
    return JSON.parse(readFileSync(output, 'utf8'));
  } finally {
    rmSync(directory, { recursive: true });
  }
}

// Undoes `plain` of `serialize.mjs`.
function revived(value: any): any {
  if (Array.isArray(value)) {
    return value.map(revived);
  }
  if (value === null || typeof value !== 'object') {
    return value;
  }
  if (value.$map) {
    return new Map(value.$map.map(([key, item]: [string, unknown]) => [key, revived(item)]));
  }
  if (value.$set) {
    return new Set(value.$set.map(revived));
  }
  return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, revived(item)]));
}

function schemaOf(sdl: string) {
  const document = parseDocument(sdl, { noLocation: true });
  const schema = buildASTSchema(document, {
    addInvalidExtensionOrphans: true,
    assumeValid: true,
    assumeValidSDL: true,
  } as object);
  return { document, schema };
}

// The package builds its nodes by hand, without the properties that the parser adds to nodes that lack them.
function handwritten(value: any, isAbsent: (item: unknown, key: string) => boolean): any {
  if (Array.isArray(value)) {
    return value.map((item) => handwritten(item, isAbsent));
  }
  if (value === null || typeof value !== 'object') {
    return value;
  }
  const entries = Object.entries(value).filter(([key, item]) => item !== undefined && !isAbsent(item, key));
  return Object.fromEntries(entries.map(([key, item]) => [key, handwritten(item, isAbsent)]));
}

const isEmptyList = (item: unknown) => Array.isArray(item) && item.length === 0;

function directivesOf(names: Array<string>, { definitions }: ReturnType<typeof schemaOf>['document']) {
  const nodes = definitions.filter((node) => node.kind === Kind.DIRECTIVE_DEFINITION) as Array<DirectiveDefinitionNode>;
  const isAbsent = (item: unknown, key: string) => isEmptyList(item) || key === 'block';
  return new Map(
    names.map((name) => [
      name,
      handwritten(
        nodes.find((node) => node.name.value === name),
        isAbsent,
      ),
    ]),
  );
}

const schemaNodeOf = (sdl: string) =>
  handwritten(
    parseDocument(sdl, { noLocation: true }).definitions[0],
    (item, key) => key === 'operationTypes' && isEmptyList(item),
  );

const warningsOf = (warnings: Array<{ message: string; subgraph: string }>) =>
  warnings.map(({ message, subgraph }) => new original.Warning({ message, subgraph: { name: subgraph } }));

const failureOf = ({ errors, warnings }: any) => ({
  errors: errors.map((message: string) => new Error(message)),
  success: false,
  warnings: warningsOf(warnings),
});

function subgraphOf({ configuration, costs, directives, isVersionTwo, schema: sdl, schemaNode }: any) {
  const { document, schema } = schemaOf(sdl);
  return {
    configurationDataByTypeName: revived(configuration),
    costs: revived(costs),
    directiveDefinitionByName: directivesOf(directives, document),
    isVersionTwo,
    schema,
    ...(schemaNode ? { schemaNode: schemaNodeOf(schemaNode) } : {}),
  };
}

function normalizationOf(result: any): any {
  if (!result.success) {
    return failureOf(result);
  }
  const subgraph = subgraphOf(result);
  return {
    ...subgraph,
    subgraphAST: parseDocument(result.schema, { noLocation: true }),
    subgraphString: result.schema,
    success: true,
    warnings: warningsOf(result.warnings),
  };
}

function federationOf(result: any): any {
  if (!result.success) {
    return failureOf(result);
  }
  const { document, schema } = schemaOf(result.routerSchema);
  return {
    directiveDefinitionByName: directivesOf(result.directives, document),
    federatedGraphAST: document,
    federatedGraphClientSchema: schemaOf(result.clientSchema).schema,
    federatedGraphSchema: schema,
    fieldConfigurations: revived(result.fieldConfigurations),
    subgraphConfigBySubgraphName: new Map(result.subgraphs.map((one: any) => [one.name, subgraphOf(one)])),
    success: true,
    warnings: warningsOf(result.warnings),
    ...(result.shouldIncludeClientSchema ? { shouldIncludeClientSchema: true } : {}),
    ...(result.contracts
      ? {
          federationResultByContractName: new Map(
            result.contracts.map((one: any) => [one.name, federationOf(one.result)]),
          ),
        }
      : {}),
  };
}

const sourcesOf = (subgraphs: Array<original.Subgraph>) =>
  subgraphs.map(({ definitions, name }) => ({ name, sdl: sources.get(definitions) ?? print(definitions) }));

const tagsOf = ({ tagNamesToExclude, tagNamesToInclude }: original.ContractTagOptions) => ({
  exclude: [...tagNamesToExclude],
  include: [...tagNamesToInclude],
});

export function parse(source: string, noLocation = true) {
  const document = original.parse(source, noLocation);
  sources.set(document, source);
  return document;
}

export function federateSubgraphs({ options, subgraphs }: Parameters<typeof original.federateSubgraphs>[0]) {
  return federationOf(run({ kind: 'federate', options, subgraphs: sourcesOf(subgraphs) }));
}

export function federateSubgraphsContract({
  contractTagOptions,
  options,
  subgraphs,
}: Parameters<typeof original.federateSubgraphsContract>[0]) {
  const contract = { name: '', ...tagsOf(contractTagOptions) };
  return federationOf(run({ contract, kind: 'contract', options, subgraphs: sourcesOf(subgraphs) }));
}

export function federateSubgraphsWithContracts({
  options,
  subgraphs,
  tagOptionsByContractName,
}: Parameters<typeof original.federateSubgraphsWithContracts>[0]) {
  const contracts = [...tagOptionsByContractName].map(([name, tags]) => ({ name, ...tagsOf(tags) }));
  return federationOf(run({ contracts, kind: 'with-contracts', options, subgraphs: sourcesOf(subgraphs) }));
}

export function normalizeSubgraph({
  document,
  options,
  subgraphName,
}: Parameters<typeof original.normalizeSubgraph>[0]) {
  const sdl = sources.get(document) ?? print(document);
  return normalizationOf(run({ kind: 'normalize', options, subgraphs: [{ name: subgraphName ?? null, sdl }] }));
}

export function normalizeSubgraphFromString({
  options,
  sdlString,
}: Parameters<typeof original.normalizeSubgraphFromString>[0]) {
  return normalizationOf(run({ kind: 'normalize', options, subgraphs: [{ name: null, sdl: sdlString }] }));
}
