// Stands in for `composition/src` while its tests run, and records the input of every composition.
import { appendFileSync } from 'node:fs';
import { print } from 'graphql';
import { expect } from 'vitest';
import * as original from '../../composition/src';

export * from '../../composition/src';

const sources = new WeakMap<object, string>();
const file = `${process.env.CAPTURE_DIR}/capture-${process.pid}-${process.env.VITEST_POOL_ID ?? 0}.jsonl`;

function record(call: object) {
  const { currentTestName, testPath } = expect.getState();
  const test = `${(testPath ?? '').split('/tests/')[1]} > ${currentTestName ?? ''}`;
  appendFileSync(file, JSON.stringify({ ...call, test }) + '\n');
}

function sourcesOf(subgraphs: Array<original.Subgraph>) {
  return subgraphs.map(({ definitions, name, url }) => ({
    name,
    sdl: sources.get(definitions) ?? print(definitions),
    url,
  }));
}

function tagsOf({ tagNamesToExclude, tagNamesToInclude }: original.ContractTagOptions) {
  return { exclude: [...tagNamesToExclude], include: [...tagNamesToInclude] };
}

export function parse(source: string, noLocation = true) {
  const document = original.parse(source, noLocation);
  sources.set(document, source);
  return document;
}

export function federateSubgraphs(params: Parameters<typeof original.federateSubgraphs>[0]) {
  record({ kind: 'federate', options: params.options, subgraphs: sourcesOf(params.subgraphs) });
  return original.federateSubgraphs(params);
}

export function federateSubgraphsContract(params: Parameters<typeof original.federateSubgraphsContract>[0]) {
  record({
    contract: tagsOf(params.contractTagOptions),
    kind: 'contract',
    options: params.options,
    subgraphs: sourcesOf(params.subgraphs),
  });
  return original.federateSubgraphsContract(params);
}

export function federateSubgraphsWithContracts(params: Parameters<typeof original.federateSubgraphsWithContracts>[0]) {
  record({
    contracts: [...params.tagOptionsByContractName].map(([name, tags]) => ({ name, ...tagsOf(tags) })),
    kind: 'with-contracts',
    options: params.options,
    subgraphs: sourcesOf(params.subgraphs),
  });
  return original.federateSubgraphsWithContracts(params);
}

export function normalizeSubgraph(params: Parameters<typeof original.normalizeSubgraph>[0]) {
  const sdl = sources.get(params.document) ?? print(params.document);
  record({ kind: 'normalize', options: params.options, subgraphs: [{ name: params.subgraphName ?? null, sdl }] });
  return original.normalizeSubgraph(params);
}

export function normalizeSubgraphFromString(params: Parameters<typeof original.normalizeSubgraphFromString>[0]) {
  record({ kind: 'normalize', options: params.options, subgraphs: [{ name: null, sdl: params.sdlString }] });
  return original.normalizeSubgraphFromString(params);
}
