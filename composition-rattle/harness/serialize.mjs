// Turns composition results into plain JSON, so that two engines can be compared value by value.
// Maps and Sets keep their order: `{ $map: [[key, value]] }` and `{ $set: [value] }`.
import { createRequire } from 'node:module';

const require = createRequire(new URL('../../composition/package.json', import.meta.url));
const { print, lexicographicSortSchema } = require('graphql');
const { printSchemaWithDirectives } = require('@graphql-tools/utils');

export function plain(value) {
  if (value instanceof Map) {
    return { $map: [...value].map(([key, item]) => [key, plain(item)]) };
  }
  if (value instanceof Set) {
    return { $set: [...value].map(plain) };
  }
  if (Array.isArray(value)) {
    return value.map(plain);
  }
  if (value && typeof value === 'object') {
    const output = {};
    for (const key of Object.keys(value).sort()) {
      if (value[key] !== undefined) {
        output[key] = plain(value[key]);
      }
    }
    return output;
  }
  return value;
}

export function schemaText(schema) {
  return schema ? printSchemaWithDirectives(lexicographicSortSchema(schema)) : null;
}

function serializeWarnings(warnings) {
  return (warnings ?? []).map(({ message, subgraph }) => ({ message, subgraph: subgraph.name }));
}

function serializeErrors(errors) {
  return errors.map(({ message }) => message);
}

export function serializeNormalization(result) {
  if (!result.success) {
    return { errors: serializeErrors(result.errors), success: false, warnings: serializeWarnings(result.warnings) };
  }
  return {
    configuration: plain(result.configurationDataByTypeName),
    costs: plain(result.costs),
    directives: [...result.directiveDefinitionByName.keys()],
    isVersionTwo: result.isVersionTwo,
    schema: schemaText(result.schema),
    schemaNode: result.schemaNode ? print(result.schemaNode) : null,
    success: true,
    warnings: serializeWarnings(result.warnings),
  };
}

export function serializeFederation(result) {
  if (!result.success) {
    return { errors: serializeErrors(result.errors), success: false, warnings: serializeWarnings(result.warnings) };
  }
  const output = {
    clientSchema: schemaText(result.federatedGraphClientSchema),
    directives: [...result.directiveDefinitionByName.keys()],
    fieldConfigurations: plain(result.fieldConfigurations),
    routerSchema: print(result.federatedGraphAST),
    shouldIncludeClientSchema: !!result.shouldIncludeClientSchema,
    subgraphs: [...result.subgraphConfigBySubgraphName].map(([name, config]) => ({
      configuration: plain(config.configurationDataByTypeName),
      costs: plain(config.costs),
      directives: [...config.directiveDefinitionByName.keys()],
      isVersionTwo: config.isVersionTwo,
      name,
      schema: schemaText(config.schema),
      schemaNode: config.schemaNode ? print(config.schemaNode) : null,
    })),
    success: true,
    warnings: serializeWarnings(result.warnings),
  };
  if (result.federationResultByContractName) {
    output.contracts = [...result.federationResultByContractName].map(([name, contract]) => ({
      name,
      result: serializeFederation(contract),
    }));
  }
  return output;
}
