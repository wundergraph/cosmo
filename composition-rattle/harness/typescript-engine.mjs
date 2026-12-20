// Runs one recorded composition through the TypeScript package, as built in `composition/dist`.
import { createRequire } from 'node:module';
import { serializeFederation, serializeNormalization } from './serialize.mjs';

const require = createRequire(import.meta.url);
export const composition = require(process.env.COMPOSITION_DIST ?? '../../composition/dist/index.js');

const tagOptions = ({ exclude, include }) => ({
  tagNamesToExclude: new Set(exclude),
  tagNamesToInclude: new Set(include),
});

export function parseSubgraphs(call) {
  return call.subgraphs.map(({ name, sdl, url }) => ({ definitions: composition.parse(sdl), name, url: url ?? '' }));
}

export function compose(call, subgraphs) {
  const { options } = call;
  switch (call.kind) {
    case 'normalize': {
      const [{ name, sdl }] = call.subgraphs;
      return name === null
        ? composition.normalizeSubgraphFromString({ noLocation: true, options, sdlString: sdl })
        : composition.normalizeSubgraph({ document: subgraphs[0].definitions, options, subgraphName: name });
    }
    case 'contract':
      return composition.federateSubgraphsContract({
        contractTagOptions: tagOptions(call.contract),
        options,
        subgraphs,
      });
    case 'with-contracts':
      return composition.federateSubgraphsWithContracts({
        options,
        subgraphs,
        tagOptionsByContractName: new Map(call.contracts.map((contract) => [contract.name, tagOptions(contract)])),
      });
    default:
      return composition.federateSubgraphs({ options, subgraphs });
  }
}

export function run(call) {
  try {
    const needsDocuments = call.kind !== 'normalize' || call.subgraphs[0].name !== null;
    const result = compose(call, needsDocuments ? parseSubgraphs(call) : undefined);
    return call.kind === 'normalize' ? serializeNormalization(result) : serializeFederation(result);
  } catch (error) {
    return { thrown: error.message };
  }
}
