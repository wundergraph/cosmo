import fs from 'node:fs';
import { join } from 'node:path';
import { afterAll, beforeAll, describe, expect, onTestFinished, test } from 'vitest';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { and, eq, isNotNull } from 'drizzle-orm';
import { afterAllSetup, beforeAllSetup, genID } from '../../src/core/test-util.js';
import { routerConfigHash } from '../../src/db/schema.js';
import {
  assertMapperContentIsCorrect,
  createFeatureFlag,
  createNamespace,
  DEFAULT_NAMESPACE,
  deleteFeatureFlag,
  featureFlagIntegrationTestSetUp,
  SetupTest,
  readBlob,
  toggleFeatureFlag,
} from '../test-util.js';

let dbname = '';
beforeAll(async () => {
  dbname = await beforeAllSetup();
});
afterAll(() => afterAllSetup(dbname));

async function setupGraphsWithSameNamedFlags() {
  const { client, server, blobStorage } = await SetupTest({
    dbname,
    enabledFeatures: ['split-config-loading'],
  });
  onTestFinished(() => server.close());

  const name = genID('flag');
  const labels = [{ key: 'team', value: 'A' }];
  const createGraphWithFlag = async (namespace: string) => {
    const { graph } = await featureFlagIntegrationTestSetUp(
      client,
      [
        { name: 'users', hasFeatureSubgraph: true },
        { name: 'products', hasFeatureSubgraph: true },
      ],
      genID('graph'),
      labels,
      namespace,
    );
    await createFeatureFlag(client, name, labels, ['users-feature', 'products-feature'], namespace, true);
    const { featureFlags } = await client.getFeatureFlags({ namespace, limit: 0, offset: 0 });
    expect(featureFlags).toHaveLength(1);
    const graphId = graph!.id;
    const featureFlagId = featureFlags[0].id;
    const flagHashes = () =>
      server.db
        .select({ featureFlagId: routerConfigHash.featureFlagId, hash: routerConfigHash.hash })
        .from(routerConfigHash)
        .where(and(eq(routerConfigHash.federatedGraphId, graphId), isNotNull(routerConfigHash.featureFlagId)));
    const initialHashes = await flagHashes();
    expect(initialHashes).toEqual([{ featureFlagId, hash: expect.any(String) }]);
    return { graphId, featureFlagId, initialHashes, flagHashes };
  };

  const original = await createGraphWithFlag(DEFAULT_NAMESPACE);
  const namespace = await createNamespace(client, genID('namespace'));
  const target = await createGraphWithFlag(namespace);
  const addForeignHash = (hash: string) =>
    server.db.insert(routerConfigHash).values({
      federatedGraphId: target.graphId,
      featureFlagId: original.featureFlagId,
      hash,
    });
  return { client, db: server.db, blobStorage, name, labels, namespace, original, target, addForeignHash };
}

describe('Feature flags with the same name in two namespaces', () => {
  test.each([
    { action: 'Recomposing a feature flag', batch: false },
    { action: 'Publishing a feature subgraph in a batch', batch: true },
  ])('$action removes a stale hash for the other namespace and preserves its graph', async ({ batch }) => {
    const { client, blobStorage, name, namespace, original, target, addForeignHash } =
      await setupGraphsWithSameNamedFlags();
    await addForeignHash('stale');
    const response = batch
      ? await client.publishFederatedSubgraphs({
          namespace,
          subgraphs: [
            {
              name: 'users-feature',
              schema:
                fs.readFileSync(join(process.cwd(), 'test/test-data/feature-flags/users-feature.graphql'), 'utf8') +
                '\nextend type Query { newField: Boolean }',
            },
          ],
        })
      : await client.recomposeFeatureFlag({ name, namespace });
    expect(response.response?.code).toBe(EnumStatusCode.OK);
    const updatedHashes = await target.flagHashes();
    expect(updatedHashes).toEqual([{ featureFlagId: target.featureFlagId, hash: expect.any(String) }]);
    expect(updatedHashes[0].hash).not.toBe(target.initialHashes[0].hash);
    expect(await original.flagHashes()).toEqual(original.initialHashes);
    await assertMapperContentIsCorrect(blobStorage, 2);
  });

  test('Recomposing a feature flag replaces a hash stored only under the other namespace’s flag', async () => {
    const { client, db, blobStorage, name, namespace, original, target } = await setupGraphsWithSameNamedFlags();
    await db
      .update(routerConfigHash)
      .set({ featureFlagId: original.featureFlagId })
      .where(eq(routerConfigHash.featureFlagId, target.featureFlagId));

    const response = await client.recomposeFeatureFlag({ name, namespace });
    expect(response.response?.code).toBe(EnumStatusCode.OK);
    expect(await target.flagHashes()).toEqual([{ featureFlagId: target.featureFlagId, hash: expect.any(String) }]);
    expect(await original.flagHashes()).toEqual(original.initialHashes);
    await assertMapperContentIsCorrect(blobStorage, 2);
  });

  test.each(['Disabling', 'Deleting'])(
    '%s a feature flag removes both hashes from its graph and preserves the other namespace’s flag',
    async (action) => {
      const { client, blobStorage, name, namespace, original, target, addForeignHash } =
        await setupGraphsWithSameNamedFlags();
      await addForeignHash('stale');
      if (action === 'Disabling') {
        await toggleFeatureFlag(client, name, false, namespace);
      } else {
        await deleteFeatureFlag(client, name, namespace);
      }
      expect(await target.flagHashes()).toEqual([]);
      expect(await original.flagHashes()).toEqual(original.initialHashes);
      await assertMapperContentIsCorrect(blobStorage, 2, -1);
    },
  );

  test('Rebuilding the mapper without recomposing a feature flag keeps the hash of the flag in the graph’s own namespace', async () => {
    const { client, blobStorage, name, labels, namespace, target, addForeignHash } =
      await setupGraphsWithSameNamedFlags();

    // A second flag on the same graph: deleting it rebuilds the graph's mapper without recomposing the first flag.
    const otherName = genID('flag');
    await createFeatureFlag(client, otherName, labels, ['users-feature', 'products-feature'], namespace, true);
    const [ownHash] = await target
      .flagHashes()
      .then((hashes) => hashes.filter((hash) => hash.featureFlagId === target.featureFlagId));
    expect(ownHash).toEqual({ featureFlagId: target.featureFlagId, hash: expect.any(String) });

    // Saved last, so without the namespace filter the stale row would be read last and win.
    await addForeignHash('stale');
    await deleteFeatureFlag(client, otherName, namespace);

    const mapperKey = blobStorage.keys().find((key) => key.endsWith(`/${target.graphId}/manifest/mapper.json`));
    expect(mapperKey).toBeDefined();
    const mapper = JSON.parse(await readBlob(blobStorage, mapperKey!));
    expect(mapper).toStrictEqual({ '': expect.any(String), [name]: ownHash.hash });
  });
});
