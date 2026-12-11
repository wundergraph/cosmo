export function normalizationFailureError(objectName: string): Error {
  return new Error(`Normalization failed to return a ${objectName}.`);
}

export function invalidRouterCompatibilityVersion(version: string): Error {
  return new Error(`Invalid router compatibility version "${version}".`);
}

export function contextMetadataRouterCompatibilityVersionError(
  subgraphName: string,
  version: string,
  minimumVersion: number,
): Error {
  return new Error(
    `The subgraph "${subgraphName}" carries context metadata, which requires router compatibility version` +
      ` ${minimumVersion} or higher, but the router compatibility version is "${version}".`,
  );
}
