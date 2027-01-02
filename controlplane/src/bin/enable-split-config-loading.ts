import 'dotenv/config';
import process from 'node:process';
import { pino } from 'pino';
import postgres, { Sql } from 'postgres';
import { drizzle, PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import { S3Client } from '@aws-sdk/client-s3';
import { and, eq } from 'drizzle-orm';
import { validate } from 'uuid';
import Redlock from 'redlock';
import { buildDatabaseConnectionConfig } from '../core/plugins/database.js';
import { OrganizationRepository } from '../core/repositories/OrganizationRepository.js';
import * as schema from '../db/schema.js';
import { FederatedGraphRepository } from '../core/repositories/FederatedGraphRepository.js';
import { FeatureFlagRepository } from '../core/repositories/FeatureFlagRepository.js';
import { CompositionService } from '../core/services/CompositionService.js';
import { RouterConfigMapperUpdater } from '../core/services/RouterConfigMapperUpdater.js';
import { createS3ClientConfig, extractS3BucketName } from '../core/util.js';
import { DualBlobStorage, S3BlobStorage } from '../core/blobstorage/index.js';
import { createRedisConnections } from '../core/plugins/redis.js';
import { PlatformWebhookService } from '../core/webhooks/PlatformWebhookService.js';
import { getConfig } from './get-config.js';

const {
  databaseConnectionUrl,
  databaseTlsCa,
  databaseTlsCert,
  databaseTlsKey,
  s3Storage,
  s3StorageFailover,
  webhookProxyUrl,
  hubWebhookUrl,
  hubWebhookSecret,
  cdnBaseUrl,
  admissionJwtSecret,
  redis,
} = getConfig();

const organizationId = process.env.ORGANIZATION_ID || '';
if (!organizationId) {
  console.error('ORGANIZATION_ID is required');
  // eslint-disable-next-line unicorn/no-process-exit
  process.exit(1);
}

const logger = pino();
const hubWebhooks = new PlatformWebhookService(hubWebhookUrl, hubWebhookSecret, logger, webhookProxyUrl);

let queryConnection: Sql | undefined;
try {
  // Create the database connection. TLS is optional.
  const connectionConfig = await buildDatabaseConnectionConfig({
    tls:
      databaseTlsCa || databaseTlsCert || databaseTlsKey
        ? { ca: databaseTlsCa, cert: databaseTlsCert, key: databaseTlsKey }
        : undefined,
  });

  queryConnection = postgres(databaseConnectionUrl, { ...connectionConfig });
  const db = drizzle(queryConnection, { schema: { ...schema } });

  const { redisLock, lockAdapter } = await createRedisConnections({
    host: redis.host!,
    port: Number(redis.port),
    password: redis.password,
    tls: redis.tls,
  });

  await redisLock.connect();

  // Assume the given organization id is a comma-separated list of uuids and process each valid id one at a time
  for (const orgId of organizationId.split(',')) {
    if (orgId.length === 0 || !validate(orgId)) {
      // Skip invalid organization ids
      continue;
    }

    await enableFeatureForOrganization(db, lockAdapter, orgId);
  }

  await redisLock.quit();
} catch (e) {
  console.error(e);
  // eslint-disable-next-line unicorn/no-process-exit
  process.exit(1);
} finally {
  if (queryConnection) {
    await queryConnection.end({ timeout: 1 });
  }
}

function getS3Storage() {
  const bucketName = extractS3BucketName(s3Storage);
  const s3Config = createS3ClientConfig(bucketName, s3Storage);

  const s3Client = new S3Client(s3Config);
  const primaryBlobStorage = new S3BlobStorage(s3Client, bucketName, {
    useIndividualDeletes: true,
  });

  if (!s3StorageFailover?.url) {
    return primaryBlobStorage;
  }

  const failoverBucketName = extractS3BucketName(s3StorageFailover);
  const failoverS3Config = createS3ClientConfig(failoverBucketName, s3StorageFailover);
  const failoverS3Client = new S3Client(failoverS3Config);
  const failoverBlobStorage = new S3BlobStorage(failoverS3Client, failoverBucketName, {
    useIndividualDeletes: true,
  });

  return new DualBlobStorage(primaryBlobStorage, failoverBlobStorage);
}

async function enableFeatureForOrganization(
  db: PostgresJsDatabase<typeof schema>,
  lockAdapter: Redlock,
  organizationId: string,
) {
  const orgRepo = new OrganizationRepository(logger, db);

  const org = await orgRepo.byId(organizationId);
  if (!org) {
    console.log(`Organization with ID "${organizationId}" not found`);
    return;
  }

  // Ensure that the feature has not been
  const feature = await orgRepo.getEffectiveFeature({
    organizationId: org.id,
    featureId: 'split-config-loading',
  });

  if (feature.enabled) {
    console.log(`The feature has already been enabled for "${org.name}"`);
    return;
  }

  console.log(`Recomposing federated graphs using 'split-config-loading' for organization "${org.name}"`);

  const blobStorage = getS3Storage();
  const mapperUpdater = new RouterConfigMapperUpdater(db, lockAdapter, org.id, logger, blobStorage, hubWebhooks);
  await db.transaction(async (tx) => {
    // Initialize the composition service
    const compositionService = new CompositionService(
      tx,
      org.id,
      logger,
      {
        cdnBaseUrl: cdnBaseUrl ?? '',
        webhookJWTSecret: admissionJwtSecret ?? '',
      },
      blobStorage,
      undefined,
      webhookProxyUrl,
      true,
      mapperUpdater,
    );

    // Recompose all federated graphs
    console.log(`Recomposing feature flags using 'split-config-loading' for organization "${org.name}"`);

    const fedGraphRepo = new FederatedGraphRepository(logger, tx, org.id);
    const fedGraphs = await fedGraphRepo.list({ limit: 0, offset: 0 });

    for (const federatedGraph of fedGraphs) {
      const { compositionErrors } = await compositionService.composeAndDeployFederatedGraph({
        actorId: org.creatorUserId!,
        federatedGraph,
        splitConfigLoading: true,
      });

      if (compositionErrors.length > 0) {
        console.error(
          `Failed to compose and deploy federated graph ${federatedGraph.id} in namespace ${federatedGraph.namespace}: ${compositionErrors[0].message}`,
        );
      }
    }

    // Recompose all feature flags
    const featureFlagsRepo = new FeatureFlagRepository(logger, tx, org.id);
    const orgFeatureFlags = await tx
      .select({
        id: schema.featureFlags.id,
        namespaceId: schema.featureFlags.namespaceId,
      })
      .from(schema.featureFlags)
      .where(and(eq(schema.featureFlags.organizationId, org.id), eq(schema.featureFlags.isEnabled, true)))
      .execute();

    for (const { id, namespaceId } of orgFeatureFlags) {
      const featureFlag = await featureFlagsRepo.getFeatureFlagById({
        featureFlagId: id,
        namespaceId,
        includeSubgraphs: true,
      });

      if (!featureFlag) {
        continue;
      }

      const { compositionErrors } = await compositionService.composeAndDeployFeatureFlag({
        actorId: org.creatorUserId!,
        featureFlag,
        splitConfigLoading: true,
      });

      if (compositionErrors.length > 0) {
        console.error(
          `Failed to compose and deploy feature flag ${featureFlag.id} in namespace ${featureFlag.namespace}: ${compositionErrors[0].message}`,
        );
      }
    }
  });

  const mapperErrors = await mapperUpdater.flush();
  for (const { federatedGraphName, namespace, message } of mapperErrors) {
    console.error(
      `Failed to update the mapper of federated graph ${federatedGraphName} in namespace ${namespace}: ${message}`,
    );
  }

  console.log(
    `All federated graphs and feature flags recomposed using 'split-config-loading' for organization "${org.name}"`,
  );
}
