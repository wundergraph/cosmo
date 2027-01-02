import { create } from '@bufbuild/protobuf';
import { buildASTSchema } from '@wundergraph/composition';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';

import {
  CompositionError,
  CompositionWarning,
  GraphPruningIssueSchema,
  LintIssueSchema,
  LintSeverity,
  ProposalSubgraph,
  SchemaChangeSchema,
  VCSContext,
  type GraphPruningIssue,
  type LintIssue,
  type SchemaChange,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';

import { joinLabel, splitLabel } from '@wundergraph/cosmo-shared';
import { and, eq, ilike, inArray, or, SQL, sql } from 'drizzle-orm';
import { PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import { FastifyBaseLogger } from 'fastify';
import { GraphQLSchema, parse } from 'graphql';
import { cloneDeep } from 'lodash-es';
import pLimit from 'p-limit';
import { NewSchemaChangeOperationUsage, ProposalMatch, SchemaCheckChangeAction } from '../../db/models.js';
import * as schema from '../../db/schema.js';
import {
  schemaCheckChangeAction,
  schemaCheckChangeActionOperationUsage,
  schemaCheckComposition,
  schemaChecks,
} from '../../db/schema.js';
import {
  CheckedSubgraphDTO,
  COMPOSITION_IGNORE_EXTERNAL_KEYS_FEATURE_ID,
  FederatedGraphDTO,
  Label,
  NamespaceDTO,
  SchemaGraphPruningIssues,
  SchemaLintIssues,
  SubgraphDTO,
  PlainMessage,
} from '../../types/index.js';
import { ClickHouseClient } from '../clickhouse/index.js';
import { CheckSubgraph, Composer } from '../composition/composer.js';
import { DeserializedComposedGraph } from '../composition/composeGraphs.pool.js';
import { buildSchema } from '../composition/composition.js';
import { changesNeedClientSchemaDiff, getDiffBetweenGraphs, SchemaDiff } from '../composition/schemaCheck.js';
import { hideUnreadableGraphs, type ResultsOfGraphs } from '../services/HiddenGraphsOfCheck.js';
import type { RBACEvaluator } from '../services/RBACEvaluator.js';
import {
  collectOperationUsageStats,
  InspectorOperationResult,
  InspectorSchemaChange,
  SchemaUsageTrafficInspector,
} from '../services/SchemaUsageTrafficInspector.js';
import {
  clamp,
  createBatches,
  getFederatedGraphRouterCompatibilityVersion,
  isCheckSuccessful,
  normalizeLabels,
} from '../util.js';
import { OrganizationWebhookService } from '../webhooks/OrganizationWebhookService.js';
import { BlobStorage } from '../blobstorage/index.js';
import { traced } from '../tracing.js';
import { FederatedGraphConfig, FederatedGraphRepository } from './FederatedGraphRepository.js';
import { OrganizationRepository } from './OrganizationRepository.js';
import { ProposalRepository } from './ProposalRepository.js';
import { SchemaGraphPruningRepository } from './SchemaGraphPruningRepository.js';
import { SchemaLintRepository } from './SchemaLintRepository.js';
import { SubgraphRepository } from './SubgraphRepository.js';
import { NamespaceRepository } from './NamespaceRepository.js';

@traced
export class SchemaCheckRepository {
  constructor(private db: PostgresJsDatabase<typeof schema>) {}

  public async create(data: {
    targetId?: string;
    isComposable?: boolean;
    // TODO: remove proposedSubgraphSchemaSDL as we will be storing those in the schema_check_subgraphs table
    proposedSubgraphSchemaSDL: string;
    trafficCheckSkipped?: boolean;
    lintSkipped?: boolean;
    graphPruningSkipped?: boolean;
    vcsContext?: VCSContext;
  }): Promise<string> {
    const insertedSchemaCheck = await this.db
      .insert(schemaChecks)
      .values({
        targetId: data.targetId,
        isComposable: data.isComposable,
        isDeleted: null,
        proposedSubgraphSchemaSDL: data.proposedSubgraphSchemaSDL,
        clientTrafficCheckSkipped: data.trafficCheckSkipped || false,
        lintSkipped: data.lintSkipped || false,
        graphPruningSkipped: data.graphPruningSkipped || false,
        vcsContext: data.vcsContext
          ? {
              author: data.vcsContext.author,
              commitSha: data.vcsContext.commitSha,
              branch: data.vcsContext.branch,
            }
          : null,
      })
      .returning()
      .execute();
    return insertedSchemaCheck[0].id;
  }

  public async update(data: {
    schemaCheckID: string;
    isComposable?: boolean;
    hasClientTraffic?: boolean;
    hasBreakingChanges?: boolean;
    hasLintErrors?: boolean;
    hasGraphPruningErrors?: boolean;
    proposalMatch?: ProposalMatch;
    lintSkipped?: boolean;
    graphPruningSkipped?: boolean;
    trafficCheckSkipped?: boolean;
    compositionSkipped?: boolean;
    breakingChangesSkipped?: boolean;
    errorMessage?: string;
    checkExtensionDeliveryId?: string;
    checkExtensionErrorMessage?: string;
  }): Promise<string | undefined> {
    const updatedSchemaCheck = await this.db
      .update(schemaChecks)
      .set({
        isComposable: data.isComposable,
        hasBreakingChanges: data.hasBreakingChanges,
        hasClientTraffic: data.hasClientTraffic,
        hasLintErrors: data.hasLintErrors,
        hasGraphPruningErrors: data.hasGraphPruningErrors,
        proposalMatch: data.proposalMatch,
        lintSkipped: data.lintSkipped,
        graphPruningSkipped: data.graphPruningSkipped,
        clientTrafficCheckSkipped: data.trafficCheckSkipped,
        compositionSkipped: data.compositionSkipped,
        breakingChangesSkipped: data.breakingChangesSkipped,
        errorMessage: data.errorMessage,
        checkExtensionErrorMessage: data.checkExtensionErrorMessage,
        checkExtensionDeliveryId: data.checkExtensionDeliveryId,
      })
      .where(eq(schemaChecks.id, data.schemaCheckID))
      .returning()
      .execute();
    return updatedSchemaCheck[0].id;
  }

  public createSchemaCheckChanges(data: {
    schemaCheckID: string;
    changes: SchemaDiff[];
    schemaCheckSubgraphId?: string;
    isFedGraphChange?: boolean;
  }) {
    if (data.changes.length === 0) {
      return [];
    }
    return this.db
      .insert(schemaCheckChangeAction)
      .values(
        data.changes.map((change) => ({
          schemaCheckId: data.schemaCheckID,
          changeType: change.changeType,
          changeMessage: change.message,
          path: change.path,
          isBreaking: change.isBreaking,
          schemaCheckSubgraphId: data.schemaCheckSubgraphId,
          isFedGraphChange: data.isFedGraphChange ?? false,
        })),
      )
      .returning();
  }

  public createFederatedGraphSchemaChanges(data: {
    schemaCheckId: string;
    schemaCheckFederatedGraphId: string;
    changes: SchemaDiff[];
    featureFlagId: string | null;
  }) {
    if (data.changes.length === 0) {
      return [];
    }

    return this.db.transaction(async (tx) => {
      // Insert changes into schemaCheckChangeAction with isFedGraphChange: true
      const insertedChanges = await tx
        .insert(schemaCheckChangeAction)
        .values(
          data.changes.map((change) => ({
            schemaCheckId: data.schemaCheckId,
            changeType: change.changeType,
            changeMessage: change.message,
            path: change.path,
            isBreaking: change.isBreaking,
            isFedGraphChange: true,
          })),
        )
        .returning();

      // Create mappings to link changes to the federated graph
      await tx.insert(schema.schemaCheckFederatedGraphChanges).values(
        insertedChanges.map((change) => ({
          schemaCheckFederatedGraphId: data.schemaCheckFederatedGraphId,
          schemaCheckChangeActionId: change.id,
          featureFlagId: data.featureFlagId,
        })),
      );

      return insertedChanges;
    });
  }

  public async getFederatedGraphSchemaChanges(data: { schemaCheckId: string; federatedGraphId: string }): Promise<
    Array<{
      id: string;
      changeType: string;
      changeMessage: string | null;
      path: string | null;
      isBreaking: boolean;
      featureFlagName: string;
    }>
  > {
    const changes = await this.db
      .select({
        id: schema.schemaCheckChangeAction.id,
        changeType: schema.schemaCheckChangeAction.changeType,
        changeMessage: schema.schemaCheckChangeAction.changeMessage,
        path: schema.schemaCheckChangeAction.path,
        isBreaking: schema.schemaCheckChangeAction.isBreaking,
        featureFlagId: schema.schemaCheckFederatedGraphChanges.featureFlagId,
        featureFlagName: schema.featureFlags.name,
      })
      .from(schema.schemaCheckFederatedGraphChanges)
      .innerJoin(
        schema.schemaCheckChangeAction,
        eq(schema.schemaCheckFederatedGraphChanges.schemaCheckChangeActionId, schema.schemaCheckChangeAction.id),
      )
      .innerJoin(
        schema.schemaCheckFederatedGraphs,
        eq(schema.schemaCheckFederatedGraphChanges.schemaCheckFederatedGraphId, schema.schemaCheckFederatedGraphs.id),
      )
      .leftJoin(schema.featureFlags, eq(schema.featureFlags.id, schema.schemaCheckFederatedGraphChanges.featureFlagId))
      .where(
        and(
          eq(schema.schemaCheckFederatedGraphs.checkId, data.schemaCheckId),
          eq(schema.schemaCheckFederatedGraphs.federatedGraphId, data.federatedGraphId),
        ),
      );

    return changes.map((change) => ({
      id: change.id,
      changeType: change.changeType || '',
      changeMessage: change.changeMessage,
      path: change.path,
      isBreaking: change.isBreaking || false,
      featureFlagName: change.featureFlagName ?? '',
    }));
  }

  public async createOperationUsage(
    schemaCheckActionOperations: Map<string, InspectorOperationResult[]>,
    federatedGraphId: string,
  ) {
    const values: NewSchemaChangeOperationUsage[] = [];
    const limit = pLimit(10);

    for (const [schemaCheckChangeActionId, operations] of schemaCheckActionOperations.entries()) {
      values.push(
        ...operations.map(
          (op) =>
            ({
              schemaCheckChangeActionId,
              name: op.name,
              type: op.type,
              hash: op.hash,
              firstSeenAt: op.firstSeenAt,
              lastSeenAt: op.lastSeenAt,
              federatedGraphId,
              isSafeOverride: op.isSafeOverride,
            }) as NewSchemaChangeOperationUsage,
        ),
      );
    }

    if (values.length === 0) {
      return;
    }

    const arrayOfValues: NewSchemaChangeOperationUsage[][] = createBatches<NewSchemaChangeOperationUsage>(values, 1000);
    const promises = [];

    for (const values of arrayOfValues) {
      promises.push(limit(() => this.db.insert(schemaCheckChangeActionOperationUsage).values(values).execute()));
    }

    await Promise.all(promises);
  }

  private mapChangesFromDriverValue(val: any) {
    if (typeof val === 'string' && val.length > 0 && val !== '{}') {
      const pairs = val.slice(2, -2).split('","');

      return pairs.map((pair) => {
        const [changeType, path] = pair.slice(1, -1).split(',');
        return { changeType, path };
      });
    }
    return [];
  }

  public async checkClientTrafficAgainstOverrides(data: {
    changes: { id: string; changeType: string | null; path: string | null }[];
    inspectorResultsByChangeId: Map<string, InspectorOperationResult[]>;
    namespaceId: string;
  }) {
    let hasUnsafeClientTraffic = false;

    const result = cloneDeep(data.inspectorResultsByChangeId);

    const changeActionsByOperationHash: Map<string, typeof data.changes> = new Map();

    for (const [schemaCheckChangeId, operationResults] of result.entries()) {
      for (const operationResult of operationResults) {
        const { hash } = operationResult;
        if (!changeActionsByOperationHash.has(hash)) {
          changeActionsByOperationHash.set(hash, []);
        }

        const change = data.changes.find((c) => c.id === schemaCheckChangeId);
        if (change) {
          changeActionsByOperationHash.get(hash)?.push(change);
        }
      }
    }

    for (const [hash, changes] of changeActionsByOperationHash) {
      const incomingChanges = `array[${changes.map((c) => `('${c.changeType}'::schema_change_type, '${c.path}'::text)`)}]`;
      const storedChanges = `array_agg(distinct (${schema.operationChangeOverrides.changeType.name}, ${schema.operationChangeOverrides.path.name}))`;

      // Incoming changes are new breaking changes detected in the current check run
      // Stored changes are a list of changes that have been marked as safe (override) by the user
      // Here except tells us the incoming changes that are not safe and an intersection tells us the incoming changes that are safe
      const res = await this.db
        .select({
          unsafeChanges: sql
            .raw(`array(select unnest(${incomingChanges}) except select unnest(${storedChanges}))`)
            .mapWith({
              mapFromDriverValue: this.mapChangesFromDriverValue,
            }),
          safeChanges: sql
            .raw(`array(select unnest(${incomingChanges}) intersect select unnest(${storedChanges}))`)
            .mapWith({
              mapFromDriverValue: this.mapChangesFromDriverValue,
            }),
        })
        .from(schema.operationChangeOverrides)
        .where(
          and(
            eq(schema.operationChangeOverrides.hash, hash),
            eq(schema.operationChangeOverrides.namespaceId, data.namespaceId),
          ),
        )
        .groupBy(schema.operationChangeOverrides.hash);

      const ignoreAll = await this.db.query.operationIgnoreAllOverrides.findFirst({
        where: and(
          eq(schema.operationIgnoreAllOverrides.hash, hash),
          eq(schema.operationIgnoreAllOverrides.namespaceId, data.namespaceId),
        ),
      });

      if (res.length === 0 && !ignoreAll) {
        // If no safe overrides are found, then mark traffic as unsafe
        hasUnsafeClientTraffic = true;
        continue;
      }

      const safeChanges = ignoreAll ? changes : res[0].safeChanges;

      for (const safeChange of safeChanges) {
        const change = changes.find((c) => c.changeType === safeChange.changeType && c.path === safeChange.path);
        if (!change) {
          continue;
        }

        const op = result.get(change.id)?.find((c) => c.hash === hash);
        if (!op) {
          continue;
        }

        op.isSafeOverride = true;
      }

      if (!ignoreAll && res[0].unsafeChanges.length > 0) {
        hasUnsafeClientTraffic = true;
      }
    }

    return { hasUnsafeClientTraffic, result };
  }

  public async createCheckedFederatedGraph(schemaCheckId: string, federatedGraphId: string, trafficCheckDays: number) {
    const existing = await this.db.query.schemaCheckFederatedGraphs.findFirst({
      where: and(
        eq(schema.schemaCheckFederatedGraphs.checkId, schemaCheckId),
        eq(schema.schemaCheckFederatedGraphs.federatedGraphId, federatedGraphId),
      ),
    });

    if (existing) {
      return existing.id;
    }

    const result = await this.db
      .insert(schema.schemaCheckFederatedGraphs)
      .values({
        checkId: schemaCheckId,
        federatedGraphId,
        trafficCheckDays,
      })
      .returning();

    return result[0].id;
  }

  public async getAffectedOperationsByCheckId({
    checkId,
    limit,
    offset,
    search,
  }: {
    checkId: string;
    limit?: number;
    offset?: number;
    search?: string;
  }) {
    const changeActionIds = (
      await this.db.query.schemaCheckChangeAction.findMany({
        where: and(
          eq(schema.schemaCheckChangeAction.schemaCheckId, checkId),
          eq(schema.schemaCheckChangeAction.isBreaking, true),
        ),
        columns: {
          id: true,
        },
      })
    ).map((r) => r.id);

    if (changeActionIds.length > 0) {
      const conditions: (SQL<unknown> | undefined)[] = [];

      if (search) {
        conditions.push(
          or(
            ilike(schema.schemaCheckChangeActionOperationUsage.name, `%${search}%`),
            ilike(schema.schemaCheckChangeActionOperationUsage.hash, `%${search}%`),
          ),
        );
      }

      const dbQuery = this.db
        .selectDistinctOn([schema.schemaCheckChangeActionOperationUsage.hash], {
          hash: schema.schemaCheckChangeActionOperationUsage.hash,
          name: schema.schemaCheckChangeActionOperationUsage.name,
          type: schema.schemaCheckChangeActionOperationUsage.type,
          firstSeenAt: sql`min(${schema.schemaCheckChangeActionOperationUsage.firstSeenAt})`.mapWith({
            mapFromDriverValue: (value) => new Date(value).toUTCString(),
          }),
          lastSeenAt: sql`max(${schema.schemaCheckChangeActionOperationUsage.lastSeenAt})`.mapWith({
            mapFromDriverValue: (value) => new Date(value).toUTCString(),
          }),
          schemaChangeIds: sql<
            string[]
          >`array_agg(${schema.schemaCheckChangeActionOperationUsage.schemaCheckChangeActionId})`,
          isSafe: sql<boolean>`true = all(array_agg(${schema.schemaCheckChangeActionOperationUsage.isSafeOverride}))`,
        })
        .from(schema.schemaCheckChangeActionOperationUsage)
        .where(
          and(
            inArray(schema.schemaCheckChangeActionOperationUsage.schemaCheckChangeActionId, changeActionIds),
            ...conditions,
          ),
        )
        .groupBy(({ hash, name, type }) => [hash, name, type]);

      if (limit) {
        dbQuery.limit(limit);
      }

      if (offset) {
        dbQuery.offset(offset);
      }

      return await dbQuery.execute();
    }

    return [];
  }

  public async getAffectedOperationsCountByCheckId({ checkId, search }: { checkId: string; search?: string }) {
    const changeActionIds = (
      await this.db.query.schemaCheckChangeAction.findMany({
        where: and(
          eq(schema.schemaCheckChangeAction.schemaCheckId, checkId),
          eq(schema.schemaCheckChangeAction.isBreaking, true),
        ),
        columns: {
          id: true,
        },
      })
    ).map((r) => r.id);

    if (changeActionIds.length > 0) {
      const conditions: (SQL<unknown> | undefined)[] = [];

      if (search) {
        conditions.push(
          or(
            ilike(schema.schemaCheckChangeActionOperationUsage.name, `%${search}%`),
            ilike(schema.schemaCheckChangeActionOperationUsage.hash, `%${search}%`),
          ),
        );
      }

      const result = await this.db
        .selectDistinctOn([schema.schemaCheckChangeActionOperationUsage.hash], {
          hash: schema.schemaCheckChangeActionOperationUsage.hash,
          name: schema.schemaCheckChangeActionOperationUsage.name,
          type: schema.schemaCheckChangeActionOperationUsage.type,
        })
        .from(schema.schemaCheckChangeActionOperationUsage)
        .where(
          and(
            inArray(schema.schemaCheckChangeActionOperationUsage.schemaCheckChangeActionId, changeActionIds),
            ...conditions,
          ),
        )
        .groupBy(({ hash, name, type }) => [hash, name, type])
        .execute();

      return result.length;
    }

    return 0;
  }

  public createSchemaCheckCompositions(data: { schemaCheckID: string; compositions: DeserializedComposedGraph[] }) {
    if (data.compositions.length === 0) {
      return;
    }

    return this.db.transaction(async (tx) => {
      // let's check if the subgraph change has produced any composition error.
      // In that case, we will mark all checks as not composable
      const hasCompositionErrors = data.compositions.some((composition) => composition.errors.length > 0);

      await tx
        .insert(schemaCheckComposition)
        .values(
          data.compositions.map((composition) => ({
            federatedTargetId: composition.targetID,
            schemaCheckId: data.schemaCheckID,
            composedSchemaSDL: composition.composedSchema,
            clientSchema: composition.federatedClientSchema,
            compositionErrors: composition.errors?.map((e) => e.toString()).join('\n'),
            compositionWarnings: composition.warnings?.map((w) => w.toString()).join('\n'),
            featureFlagId: composition.featureFlagId || null,
          })),
        )
        .execute();

      // update the isComposable column in schema_checks table
      await tx
        .update(schemaChecks)
        .set({
          isComposable: !hasCompositionErrors,
        })
        .where(eq(schemaChecks.id, data.schemaCheckID))
        .returning()
        .execute();
    });
  }

  public async getFederatedGraphConfigForCheckId(
    checkId: string,
    federatedGraphId: string,
  ): Promise<FederatedGraphConfig> {
    const result = await this.db.query.schemaCheckFederatedGraphs.findFirst({
      where: and(
        eq(schema.schemaCheckFederatedGraphs.checkId, checkId),
        eq(schema.schemaCheckFederatedGraphs.federatedGraphId, federatedGraphId),
      ),
    });

    return {
      trafficCheckDays: result?.trafficCheckDays ?? 7,
    };
  }

  public async createSchemaCheckSubgraph({
    data,
  }: {
    data: {
      schemaCheckId: string;
      subgraphId?: string;
      subgraphName: string;
      proposedSubgraphSchemaSDL: string;
      isDeleted: boolean;
      isNew: boolean;
      namespaceId: string;
      labels?: Label[];
      isFeatureSubgraph?: boolean;
    };
  }) {
    const schemaCheckSubgraph = await this.db
      .insert(schema.schemaCheckSubgraphs)
      .values({
        ...data,
        labels: data.isNew && data.labels ? normalizeLabels(data.labels).map((l) => joinLabel(l)) : undefined,
        isFeatureSubgraph: data.isFeatureSubgraph ?? false,
      })
      .returning();
    return schemaCheckSubgraph[0].id;
  }

  public async getCheckedSubgraphsForCheckIdAndFederatedGraphId({
    checkId,
    federatedGraphId,
  }: {
    checkId: string;
    federatedGraphId: string;
  }): Promise<CheckedSubgraphDTO[]> {
    const result = await this.db
      .select({
        id: schema.schemaCheckSubgraphs.id,
        subgraphId: schema.schemaCheckSubgraphs.subgraphId,
        subgraphName: schema.schemaCheckSubgraphs.subgraphName,
        isDeleted: schema.schemaCheckSubgraphs.isDeleted,
        isNew: schema.schemaCheckSubgraphs.isNew,
        isFeatureSubgraph: schema.schemaCheckSubgraphs.isFeatureSubgraph,
        labels: schema.schemaCheckSubgraphs.labels,
      })
      .from(schema.schemaCheckFederatedGraphs)
      .innerJoin(
        schema.schemaCheckSubgraphsFederatedGraphs,
        eq(
          schema.schemaCheckFederatedGraphs.id,
          schema.schemaCheckSubgraphsFederatedGraphs.schemaCheckFederatedGraphId,
        ),
      )
      .innerJoin(
        schema.schemaCheckSubgraphs,
        eq(schema.schemaCheckSubgraphsFederatedGraphs.schemaCheckSubgraphId, schema.schemaCheckSubgraphs.id),
      )
      .where(
        and(
          eq(schema.schemaCheckFederatedGraphs.checkId, checkId),
          eq(schema.schemaCheckFederatedGraphs.federatedGraphId, federatedGraphId),
        ),
      );

    return result.map((subgraph) => ({
      id: subgraph.id,
      subgraphId: subgraph.subgraphId || undefined,
      subgraphName: subgraph.subgraphName,
      isDeleted: subgraph.isDeleted,
      isNew: subgraph.isNew,
      isFeatureSubgraph: subgraph.isFeatureSubgraph,
      labels: subgraph.labels ? subgraph.labels.map((l) => splitLabel(l)) : [],
    }));
  }

  /**
   * Returns `null` for every checked subgraph that did not exist when the check ran.
   */
  public async getCheckedSubgraphTargets({
    checkId,
  }: {
    checkId: string;
  }): Promise<({ targetId: string; namespaceId: string } | null)[]> {
    const checkedSubgraphs = await this.db
      .select({
        isNew: schema.schemaCheckSubgraphs.isNew,
        targetId: schema.targets.id,
        namespaceId: schema.targets.namespaceId,
      })
      .from(schema.schemaCheckSubgraphs)
      .leftJoin(schema.subgraphs, eq(schema.subgraphs.id, schema.schemaCheckSubgraphs.subgraphId))
      .leftJoin(schema.targets, eq(schema.targets.id, schema.subgraphs.targetId))
      .where(eq(schema.schemaCheckSubgraphs.schemaCheckId, checkId));

    return checkedSubgraphs.map(({ isNew, targetId, namespaceId }) =>
      !isNew && targetId && namespaceId ? { targetId, namespaceId } : null,
    );
  }

  public getBreakingChangesOfOperation({ checkId, operationHash }: { checkId: string; operationHash: string }) {
    return this.db
      .selectDistinct({
        changeType: schema.schemaCheckChangeAction.changeType,
        path: schema.schemaCheckChangeAction.path,
      })
      .from(schema.schemaCheckChangeActionOperationUsage)
      .innerJoin(
        schema.schemaCheckChangeAction,
        eq(schema.schemaCheckChangeAction.id, schema.schemaCheckChangeActionOperationUsage.schemaCheckChangeActionId),
      )
      .where(
        and(
          eq(schema.schemaCheckChangeAction.schemaCheckId, checkId),
          eq(schema.schemaCheckChangeAction.isBreaking, true),
          eq(schema.schemaCheckChangeActionOperationUsage.hash, operationHash),
        ),
      );
  }

  public getProposedSchemaOfCheckedSubgraph({
    checkId,
    checkedSubgraphId,
    subgraphId,
  }: {
    checkId: string;
    checkedSubgraphId: string;
    subgraphId: string;
  }) {
    return this.db.query.schemaCheckSubgraphs.findFirst({
      where: and(
        eq(schema.schemaCheckSubgraphs.schemaCheckId, checkId),
        eq(schema.schemaCheckSubgraphs.id, checkedSubgraphId),
        eq(schema.schemaCheckSubgraphs.subgraphId, subgraphId),
      ),
      columns: {
        proposedSubgraphSchemaSDL: true,
      },
    });
  }

  public async createSchemaCheckSubgraphFederatedGraphs({
    schemaCheckFederatedGraphId,
    checkSubgraphIds,
  }: {
    schemaCheckFederatedGraphId: string;
    checkSubgraphIds: string[];
  }) {
    await this.db
      .insert(schema.schemaCheckSubgraphsFederatedGraphs)
      .values(
        checkSubgraphIds.map((checkSubgraphId) => ({
          schemaCheckFederatedGraphId,
          schemaCheckSubgraphId: checkSubgraphId,
        })),
      )
      .execute();
  }

  public async checkMultipleSchemas({
    actorId,
    blobStorage,
    admissionConfig,
    organizationId,
    organizationSlug,
    subgraphs,
    namespace,
    orgRepo,
    subgraphRepo,
    fedGraphRepo,
    schemaLintRepo,
    schemaGraphPruningRepo,
    proposalRepo,
    composer,
    trafficInspector,
    logger,
    vcsContext,
    chClient,
    skipProposalMatchCheck,
    webhookService,
    webhookProxyUrl,
    reader,
  }: {
    actorId: string;
    blobStorage: BlobStorage;
    admissionConfig: { jwtSecret: string; cdnBaseUrl: string };
    organizationId: string;
    organizationSlug: string;
    orgRepo: OrganizationRepository;
    subgraphRepo: SubgraphRepository;
    fedGraphRepo: FederatedGraphRepository;
    schemaLintRepo: SchemaLintRepository;
    schemaGraphPruningRepo: SchemaGraphPruningRepository;
    proposalRepo: ProposalRepository;
    trafficInspector: SchemaUsageTrafficInspector;
    composer: Composer;
    // proposal subgraphs do not contain feature subgraphs
    subgraphs: ProposalSubgraph[];
    namespace: NamespaceDTO;
    logger: FastifyBaseLogger;
    vcsContext?: VCSContext;
    chClient?: ClickHouseClient;
    skipProposalMatchCheck: boolean;
    webhookService: OrganizationWebhookService;
    webhookProxyUrl?: string;
    // Results of graphs that the reader may not read are returned without their name and details.
    reader?: RBACEvaluator;
  }) {
    const breakingChanges: SchemaChange[] = [];
    const nonBreakingChanges: SchemaChange[] = [];
    const lintWarnings: LintIssue[] = [];
    const lintErrors: LintIssue[] = [];
    const graphPruneWarnings: ResultsOfGraphs['graphPruneWarnings'] = [];
    const graphPruneErrors: ResultsOfGraphs['graphPruneErrors'] = [];
    const operationsByGraphId: ResultsOfGraphs['operationsByGraphId'] = new Map();
    const compositionErrors: ResultsOfGraphs['compositionErrors'] = [];
    const compositionWarnings: ResultsOfGraphs['compositionWarnings'] = [];

    type ExtendedCheckSubgraph = CheckSubgraph & {
      lintIssues: SchemaLintIssues;
      pruneIssues: SchemaGraphPruningIssues;
    };

    const federatedGraphs: FederatedGraphDTO[] = [];
    const checkSubgraphs: Map<string, ExtendedCheckSubgraph> = new Map();
    const fedGraphIdToCheckFedGraphId = new Map<string, string>();

    const changeRetention = await orgRepo.getEffectiveFeature({
      organizationId,
      featureId: 'breaking-change-retention',
    });
    const ignoreExternalKeys = (
      await orgRepo.getEffectiveFeature({
        organizationId,
        featureId: COMPOSITION_IGNORE_EXTERNAL_KEYS_FEATURE_ID,
      })
    ).enabled;

    const limit = changeRetention.limit;

    const schemaCheckID = await this.create({
      proposedSubgraphSchemaSDL: '',
      lintSkipped: !namespace.enableLinting,
      graphPruningSkipped: !namespace.enableGraphPruning,
      vcsContext,
    });

    const linkedSubgraphs: {
      id: string;
      name: string;
      namespace: string;
      baseSubgraphName: string;
    }[] = [];

    // Record every checked subgraph before linking the check to a federated graph. Check approvers can only find the
    // check through a federated graph, so they always see the complete set of subgraphs, even if the check stops early.
    const recordedSubgraphs = [];
    for (const s of subgraphs) {
      const subgraph = await subgraphRepo.byName(s.name, namespace.name);
      const newSchemaSDL = s.isDeleted ? '' : s.schemaSDL;
      const schemaCheckSubgraphId = await this.createSchemaCheckSubgraph({
        data: {
          schemaCheckId: schemaCheckID,
          subgraphId: subgraph?.id,
          subgraphName: s.name,
          proposedSubgraphSchemaSDL: newSchemaSDL,
          isDeleted: newSchemaSDL === '',
          isNew: !subgraph,
          namespaceId: namespace.id,
          labels: subgraph ? undefined : s.labels,
          isFeatureSubgraph: subgraph?.isFeatureSubgraph ?? false,
        },
      });
      recordedSubgraphs.push({ s, subgraph, newSchemaSDL, schemaCheckSubgraphId });
    }

    for (const { s, subgraph, newSchemaSDL, schemaCheckSubgraphId } of recordedSubgraphs) {
      const graphs = await fedGraphRepo.bySubgraphLabels({
        labels: subgraph?.labels || s.labels,
        namespaceId: namespace.id,
      });

      const routerCompatibilityVersion = getFederatedGraphRouterCompatibilityVersion(graphs);

      if (subgraph) {
        const linkedSubgraph = await subgraphRepo.getLinkedSubgraph({ sourceSubgraphId: subgraph.id });
        if (linkedSubgraph) {
          linkedSubgraphs.push({
            id: linkedSubgraph.targetSubgraphId,
            name: linkedSubgraph.targetSubgraphName,
            namespace: linkedSubgraph.targetSubgraphNamespace,
            baseSubgraphName: s.name,
          });
        }
      }

      for (const graph of graphs) {
        // if the check federated graph already exists, we don't need to create a new one
        const checkFederatedGraphId = await this.createCheckedFederatedGraph(schemaCheckID, graph.id, limit);
        fedGraphIdToCheckFedGraphId.set(graph.id, checkFederatedGraphId);
        await this.createSchemaCheckSubgraphFederatedGraphs({
          schemaCheckFederatedGraphId: checkFederatedGraphId,
          checkSubgraphIds: [schemaCheckSubgraphId],
        });
      }

      federatedGraphs.push(...graphs.filter((g) => !federatedGraphs.some((fg) => fg.id === g.id)));

      let newGraphQLSchema: GraphQLSchema | undefined;
      if (newSchemaSDL) {
        try {
          /* Here we check if the schema is valid as a subgraph SDL
           * `buildSchema` only calls normalization in isolation.
           * The `disableResolvabilityChecks` flag is only used in the federation step.
           * The `ignoreExternalKeys` flag is propagated in normalization but only used in the federation step.
           * Consequently, there is currently no reason to propagate the options within `buildSchema`.
           */
          const result = buildSchema(newSchemaSDL, true, routerCompatibilityVersion);
          if (!result.success) {
            await this.update({
              schemaCheckID,
              compositionSkipped: true,
              breakingChangesSkipped: true,
              trafficCheckSkipped: true,
              graphPruningSkipped: true,
              lintSkipped: true,
              errorMessage: `Invalid schema of subgraph '${s.name}'`,
            });

            return {
              response: {
                code: EnumStatusCode.ERR_INVALID_SUBGRAPH_SCHEMA,
                details: result.errors.map((e) => e.toString()).join('\n'),
              },
              breakingChanges: [],
              nonBreakingChanges: [],
              composedSchemaBreakingChanges: [],
              compositionErrors: [],
              checkId: schemaCheckID,
              lintWarnings: [],
              lintErrors: [],
              graphPruneWarnings: [],
              graphPruneErrors: [],
              compositionWarnings: [],
            };
          }
          if (namespace.enableGraphPruning) {
            const parsedSchema = parse(newSchemaSDL);
            // this new GraphQL schema contains the location info
            newGraphQLSchema = buildASTSchema(parsedSchema, { assumeValid: true, assumeValidSDL: true });
          }
        } catch (e: any) {
          await this.update({
            schemaCheckID,
            compositionSkipped: true,
            breakingChangesSkipped: true,
            trafficCheckSkipped: true,
            graphPruningSkipped: true,
            lintSkipped: true,
            errorMessage: `Invalid schema of subgraph '${s.name}'`,
          });

          return {
            response: {
              code: EnumStatusCode.ERR_INVALID_SUBGRAPH_SCHEMA,
              details: e.message,
            },
            breakingChanges: [],
            nonBreakingChanges: [],
            composedSchemaBreakingChanges: [],
            compositionErrors: [],
            checkId: schemaCheckID,
            lintWarnings: [],
            lintErrors: [],
            graphPruneWarnings: [],
            graphPruneErrors: [],
            compositionWarnings: [],
          };
        }
      }

      const schemaChanges = await getDiffBetweenGraphs(
        subgraph?.schemaSDL || '',
        newSchemaSDL,
        routerCompatibilityVersion,
      );
      if (schemaChanges.kind === 'failure') {
        logger.warn(`Error finding diff between graphs of the subgraph ${s.name}: ${schemaChanges.error}`);

        await this.update({
          schemaCheckID,
          compositionSkipped: true,
          breakingChangesSkipped: true,
          trafficCheckSkipped: true,
          graphPruningSkipped: true,
          lintSkipped: true,
          errorMessage: `Breaking change detection failed for the subgraph '${s.name}'`,
        });

        return {
          response: {
            code: schemaChanges.errorCode,
            details: schemaChanges.errorMessage,
          },
          breakingChanges: [],
          nonBreakingChanges: [],
          composedSchemaBreakingChanges: [],
          compositionErrors: [],
          checkId: schemaCheckID,
          lintWarnings: [],
          lintErrors: [],
          graphPruneWarnings: [],
          graphPruneErrors: [],
          compositionWarnings: [],
        };
      }

      checkSubgraphs.set(s.name, {
        subgraph,
        newSchemaSDL,
        newGraphQLSchema,
        schemaChanges,
        inspectorChanges: [],
        storedBreakingChanges: [],
        checkSubgraphId: schemaCheckSubgraphId,
        routerCompatibilityVersion,
        labels: s.isNew ? s.labels : undefined,
        lintIssues: { warnings: [], errors: [] },
        pruneIssues: { warnings: [], errors: [] },
      });
    }

    let proposalMatchMessage = '';
    for (const [subgraphName, checkSubgraph] of checkSubgraphs.entries()) {
      const {
        subgraph,
        newSchemaSDL,
        newGraphQLSchema,
        schemaChanges,
        routerCompatibilityVersion,
        checkSubgraphId: schemaCheckSubgraphId,
      } = checkSubgraph;
      if (namespace.enableProposals && !skipProposalMatchCheck) {
        const proposalConfig = await proposalRepo.getProposalConfig({ namespaceId: namespace.id });
        // currently matching only with the subgraph that is already present in the namespace
        if (proposalConfig) {
          const matches = await proposalRepo.matchSchemaWithProposals({
            subgraphName,
            namespaceId: namespace.id,
            schemaSDL: newSchemaSDL,
            routerCompatibilityVersion,
            schemaCheckId: schemaCheckID,
            isDeleted: newSchemaSDL === '',
          });

          await this.update({
            schemaCheckID,
            proposalMatch:
              matches.length > 0 ? 'success' : proposalConfig.checkSeverityLevel === 'warn' ? 'warn' : 'error',
          });

          if (matches.length === 0) {
            if (proposalConfig.checkSeverityLevel === 'warn') {
              proposalMatchMessage += `The subgraph ${subgraphName}'s schema does not match to this subgraph's schema in any approved or draft proposals.\n`;
            } else {
              await this.update({
                schemaCheckID,
                compositionSkipped: true,
                breakingChangesSkipped: true,
                trafficCheckSkipped: true,
                graphPruningSkipped: true,
                lintSkipped: true,
              });

              return {
                response: {
                  code: EnumStatusCode.ERR_SCHEMA_MISMATCH_WITH_APPROVED_PROPOSAL,
                  details: `The subgraph ${subgraphName}'s schema does not match to this subgraph's schema in any approved or draft proposals.`,
                },
                breakingChanges: [],
                nonBreakingChanges: [],
                composedSchemaBreakingChanges: [],
                compositionErrors: [],
                checkId: schemaCheckID,
                lintWarnings: [],
                lintErrors: [],
                graphPruneWarnings: [],
                graphPruneErrors: [],
                compositionWarnings: [],
                proposalMatchMessage: `The subgraph ${subgraphName}'s schema does not match to this subgraph's schema in any approved or draft proposals.`,
              };
            }
          }
        }
      }

      await this.createSchemaCheckChanges({
        changes: schemaChanges.nonBreakingChanges,
        schemaCheckID,
        schemaCheckSubgraphId,
      });

      const storedBreakingChanges = await this.createSchemaCheckChanges({
        changes: schemaChanges.breakingChanges,
        schemaCheckID,
        schemaCheckSubgraphId,
      });

      let inspectorChanges: InspectorSchemaChange[] = [];
      // For operations checks we only consider breaking changes
      inspectorChanges = trafficInspector.schemaChangesToInspectorChanges(
        schemaChanges.breakingChanges,
        storedBreakingChanges,
      );

      const lintIssues: SchemaLintIssues = await schemaLintRepo.performSchemaLintCheck({
        schemaCheckID,
        newSchemaSDL,
        namespaceId: namespace.id,
        isLintingEnabled: namespace.enableLinting,
        schemaCheckSubgraphId,
      });

      let graphPruningIssues: SchemaGraphPruningIssues = {
        warnings: [],
        errors: [],
      };
      if (subgraph) {
        graphPruningIssues = await schemaGraphPruningRepo.performSchemaGraphPruningCheck({
          newGraphQLSchema,
          schemaCheckID,
          subgraph,
          namespaceID: namespace.id,
          organizationID: organizationId,
          isGraphPruningEnabled: namespace.enableGraphPruning,
          schemaChanges,
          chClient,
          fedGraphRepo,
          subgraphRepo,
          rangeInDays: limit,
          schemaCheckSubgraphId,
        });
      }

      breakingChanges.push(
        ...schemaChanges.breakingChanges.map((c) =>
          create(SchemaChangeSchema, {
            ...c,
            subgraphName,
          }),
        ),
      );
      nonBreakingChanges.push(
        ...schemaChanges.nonBreakingChanges.map((c) =>
          create(SchemaChangeSchema, {
            ...c,
            subgraphName,
          }),
        ),
      );
      lintErrors.push(
        ...lintIssues.errors.map((e) =>
          create(LintIssueSchema, {
            ...e,
            subgraphName,
          }),
        ),
      );
      lintWarnings.push(
        ...lintIssues.warnings.map((w) =>
          create(LintIssueSchema, {
            ...w,
            subgraphName,
          }),
        ),
      );
      graphPruneErrors.push(
        ...graphPruningIssues.errors.map((e) => ({
          ...create(GraphPruningIssueSchema, {
            ...e,
            subgraphName,
          }),
          federatedGraphId: e.federatedGraphId,
        })),
      );
      graphPruneWarnings.push(
        ...graphPruningIssues.warnings.map((w) => ({
          ...create(GraphPruningIssueSchema, {
            ...w,
            subgraphName,
          }),
          federatedGraphId: w.federatedGraphId,
        })),
      );

      checkSubgraphs.set(subgraphName, {
        ...checkSubgraph,
        inspectorChanges,
        storedBreakingChanges,
        checkSubgraphId: schemaCheckSubgraphId,
        lintIssues,
        pruneIssues: graphPruningIssues,
      });
    }

    // Build a per-federated-graph base composition plan. Proposals never include feature
    // subgraphs, so each fed graph gets a single base-only entry. For each fed graph, swap the
    // proposed SDL into existing matching subgraphs and append synthetic DTOs for new ones whose
    // labels match.
    const subgraphsToComposeByFedGraphId = new Map<
      string,
      Array<{
        subgraphs: SubgraphDTO[];
        isFeatureFlagComposition: boolean;
        featureFlagName: string;
        featureFlagId: string;
        checkSubgraphIds: string[];
      }>
    >();

    for (const graph of federatedGraphs.filter((g) => !g.contract)) {
      const subgraphsOfFedGraph = await subgraphRepo.listByFederatedGraph({
        federatedGraphTargetId: graph.targetId,
      });

      const subgraphsToSend: SubgraphDTO[] = [];
      const checkSubgraphIds: string[] = [];

      for (const s of subgraphsOfFedGraph) {
        const inputSubgraph = checkSubgraphs.get(s.name);
        if (inputSubgraph) {
          checkSubgraphIds.push(inputSubgraph.checkSubgraphId);
          if (inputSubgraph.newSchemaSDL === '') {
            continue;
          }
          subgraphsToSend.push({ ...s, schemaSDL: inputSubgraph.newSchemaSDL });
        } else if (s.schemaSDL !== '') {
          subgraphsToSend.push(s);
        }
      }

      // Handle new subgraphs (not yet present in this fed graph).
      for (const [subgraphName, inputSubgraph] of checkSubgraphs.entries()) {
        if (inputSubgraph.subgraph || inputSubgraph.newSchemaSDL === '') {
          continue;
        }
        const fedGraphsOfNewSubgraphs = await fedGraphRepo.bySubgraphLabels({
          labels: inputSubgraph.labels || [],
          namespaceId: graph.namespaceId,
          excludeContracts: true,
        });
        if (!fedGraphsOfNewSubgraphs.some((fg) => fg.id === graph.id)) {
          continue;
        }
        checkSubgraphIds.push(inputSubgraph.checkSubgraphId);
        subgraphsToSend.push({
          id: '',
          name: subgraphName,
          targetId: '',
          routingUrl: '',
          schemaSDL: inputSubgraph.newSchemaSDL,
          schemaVersionId: '',
          isFeatureSubgraph: false,
          subscriptionUrl: '',
          subscriptionProtocol: 'ws',
          namespace: graph.namespace,
          namespaceId: graph.namespaceId,
          type: 'standard',
          labels: inputSubgraph.labels || [],
          lastUpdatedAt: '',
          isEventDrivenGraph: false,
        } as SubgraphDTO);
      }

      subgraphsToComposeByFedGraphId.set(graph.id, [
        {
          subgraphs: subgraphsToSend,
          isFeatureFlagComposition: false,
          featureFlagName: '',
          featureFlagId: '',
          checkSubgraphIds,
        },
      ]);
    }

    const { composedGraphs } = await composer.composeWithProposedSchemas({
      compositionOptions: {
        disableResolvabilityValidation: false,
        ignoreExternalKeys,
      },
      graphs: federatedGraphs.filter((g) => !g.contract),
      subgraphsToComposeByFedGraphId,
    });

    await this.createSchemaCheckCompositions({
      schemaCheckID,
      compositions: composedGraphs,
    });

    let hasClientTraffic = false;

    const needsClientSchemaDiff = [...checkSubgraphs.values()].some((checkSubgraph) => {
      const isNewSubgraph = !checkSubgraph.subgraph?.schemaSDL;
      return isNewSubgraph || changesNeedClientSchemaDiff(checkSubgraph.schemaChanges);
    });
    // Collect all subgraph-level breaking changes (path + message) to avoid duplicating in federated graph changes
    const subgraphBreakingChangeKeys = new Set<string>();
    for (const checkSubgraph of checkSubgraphs.values()) {
      // Collect breaking change keys (path + message combination)
      for (const change of checkSubgraph.schemaChanges.breakingChanges) {
        const key = `${change.path ?? ''}::${change.message ?? ''}`;
        subgraphBreakingChangeKeys.add(key);
      }
    }

    const composedSchemaBreakingChanges: ResultsOfGraphs['composedSchemaBreakingChanges'] = [];
    const routerCompatibilityVersion = getFederatedGraphRouterCompatibilityVersion(federatedGraphs);

    for (const composition of composedGraphs) {
      const compositionFeatureFlagName = composition.featureFlagName ?? '';
      const operationsOfGraph = operationsByGraphId.get(composition.id) ?? [];
      operationsByGraphId.set(composition.id, operationsOfGraph);
      for (const error of composition.errors) {
        compositionErrors.push({
          message: error.message,
          federatedGraphId: composition.id,
          federatedGraphName: composition.name,
          namespace: composition.namespace,
          featureFlag: compositionFeatureFlagName,
        });
      }

      for (const warning of composition.warnings) {
        compositionWarnings.push({
          message: warning.message,
          federatedGraphId: composition.id,
          federatedGraphName: composition.name,
          namespace: composition.namespace,
          featureFlag: compositionFeatureFlagName,
        });
      }

      // Compute federated graph schema changes
      let fedGraphInspectorChanges: InspectorSchemaChange[] = [];
      let storedFedGraphBreakingChanges: SchemaCheckChangeAction[] = [];

      if (needsClientSchemaDiff && composition.errors.length === 0 && composition.federatedClientSchema) {
        // Get the old client schema for this federated graph
        const oldSchemaVersion = await fedGraphRepo.getLatestValidSchemaVersion({
          targetId: composition.targetID,
        });

        if (oldSchemaVersion?.clientSchema) {
          // Diff the old vs new federated client schemas
          const federatedSchemaDiff = await getDiffBetweenGraphs(
            oldSchemaVersion.clientSchema,
            composition.federatedClientSchema,
            routerCompatibilityVersion,
          );

          if (federatedSchemaDiff.kind === 'success' && federatedSchemaDiff.breakingChanges.length > 0) {
            // Filter out changes that already exist at the subgraph level (avoid duplicates by path + message)
            const uniqueFedGraphBreakingChanges = federatedSchemaDiff.breakingChanges.filter((change) => {
              const changeKey = `${change.path ?? ''}::${change.message ?? ''}`;
              return !subgraphBreakingChangeKeys.has(changeKey);
            });

            // Only process if there are unique federated graph breaking changes
            if (uniqueFedGraphBreakingChanges.length > 0) {
              // Store federated graph breaking changes
              const schemaCheckFederatedGraphId = fedGraphIdToCheckFedGraphId.get(composition.id);
              if (schemaCheckFederatedGraphId) {
                storedFedGraphBreakingChanges = await this.createFederatedGraphSchemaChanges({
                  schemaCheckId: schemaCheckID,
                  schemaCheckFederatedGraphId,
                  changes: uniqueFedGraphBreakingChanges,
                  featureFlagId: composition.featureFlagId || null,
                });

                // Convert federated graph changes to inspector changes
                fedGraphInspectorChanges = trafficInspector.schemaChangesToInspectorChanges(
                  uniqueFedGraphBreakingChanges,
                  storedFedGraphBreakingChanges,
                );
              }

              // Add each breaking change with the federated graph name
              for (const change of uniqueFedGraphBreakingChanges) {
                composedSchemaBreakingChanges.push({
                  ...change,
                  federatedGraphId: composition.id,
                  federatedGraphName: composition.name,
                  featureFlag: compositionFeatureFlagName,
                });
              }
            }
          }
        }
      }

      /*
        We don't collect operation usage when
        1. we have composition errors
        2. when we don't have any inspectable changes.
        3. When user wants to skip the traffic check altogether
        That means any breaking change is really breaking
        */

      // First, handle federated graph-level changes ONCE per composition (not per subgraph)
      if (composition.errors.length === 0 && fedGraphInspectorChanges.length > 0) {
        const fedResult = await trafficInspector.inspect(fedGraphInspectorChanges, {
          daysToConsider: limit,
          federatedGraphId: composition.id,
          organizationId,
        });

        if (fedResult.size > 0) {
          const fedOverrideCheck = await this.checkClientTrafficAgainstOverrides({
            changes: storedFedGraphBreakingChanges,
            inspectorResultsByChangeId: fedResult,
            namespaceId: namespace.id,
          });

          hasClientTraffic = hasClientTraffic || fedOverrideCheck.hasUnsafeClientTraffic;

          // Store operation usage for federated graph-level changes once
          await this.createOperationUsage(fedOverrideCheck.result, composition.id);

          // Collect inspected operations for later aggregation
          for (const resultElement of fedOverrideCheck.result.values()) {
            operationsOfGraph.push(...resultElement);
          }
        }
      }

      // Then, handle subgraph-specific changes
      for (const [, checkSubgraph] of checkSubgraphs.entries()) {
        // Only process subgraph-specific inspector changes
        if (composition.errors.length > 0 || checkSubgraph.inspectorChanges.length === 0) {
          continue;
        }

        // Skip if subgraph doesn't exist (new subgraphs have no subgraph-specific traffic to inspect)
        if (!checkSubgraph.subgraph) {
          continue;
        }

        // Inspect subgraph-specific changes with subgraph filter
        const result = await trafficInspector.inspect(checkSubgraph.inspectorChanges, {
          daysToConsider: limit,
          federatedGraphId: composition.id,
          organizationId,
          subgraphId: checkSubgraph.subgraph.id,
        });

        if (result.size === 0) {
          continue;
        }

        const overrideCheck = await this.checkClientTrafficAgainstOverrides({
          changes: checkSubgraph.storedBreakingChanges,
          inspectorResultsByChangeId: result,
          namespaceId: namespace.id,
        });

        hasClientTraffic = hasClientTraffic || overrideCheck.hasUnsafeClientTraffic;

        // Store operation usage for subgraph-level changes
        await this.createOperationUsage(overrideCheck.result, composition.id);

        // Collect all inspected operations for later aggregation
        for (const resultElement of overrideCheck.result.values()) {
          operationsOfGraph.push(...resultElement);
        }
      }
    }

    // Execute the subgraph check extension webhook
    const sceResult = await webhookService.sendSubgraphCheckExtension({
      actorId,
      schemaCheckID,
      blobStorage,
      admissionConfig,
      organization: { id: organizationId, slug: organizationSlug },
      namespace,
      vcsContext,
      subgraphs: [...checkSubgraphs.entries()].map(([subgraphName, { subgraph, ...check }]) => ({
        id: subgraph?.id ?? '',
        name: subgraphName,
        labels: subgraph?.labels ?? check.labels ?? [],
        schemaSDL: subgraph?.schemaSDL ?? '',
        schemaChanges: check.schemaChanges,
        lintIssues: check.lintIssues,
        pruneIssues: check.pruneIssues,
        newSchemaSDL: check.newSchemaSDL,
        isDeleted: check.newSchemaSDL === '',
      })),
      affectedGraphs: federatedGraphs,
      composedGraphs,
      inspectedOperations: [...operationsByGraphId.values()].flat(),
    });

    if (sceResult?.lintIssuesBySubgraph) {
      for (const [subgraphName, check] of checkSubgraphs.entries()) {
        const sceLintIssues = sceResult.lintIssuesBySubgraph.get(subgraphName);
        if (sceLintIssues && sceLintIssues.length > 0) {
          const sceLintWarnings = sceLintIssues.filter((issue) => issue.severity === LintSeverity.warn);
          const sceLintErrors = sceLintIssues.filter((issue) => issue.severity === LintSeverity.error);

          check.lintIssues.warnings.push(...sceLintIssues.filter((issue) => issue.severity === LintSeverity.warn));
          check.lintIssues.errors.push(...sceLintIssues.filter((issue) => issue.severity === LintSeverity.error));

          lintWarnings.push(...sceLintWarnings.map((issue) => create(LintIssueSchema, { ...issue, subgraphName })));
          lintErrors.push(...sceLintErrors.map((issue) => create(LintIssueSchema, { ...issue, subgraphName })));

          // Then, we need to add the overwritten lint issues
          await schemaLintRepo.addSchemaCheckLintIssues({
            schemaCheckId: schemaCheckID,
            lintIssues: sceLintIssues,
            schemaCheckSubgraphId: check.checkSubgraphId,
          });
        }
      }
    }

    // Update the overall schema check with the results
    await this.update({
      schemaCheckID,
      hasClientTraffic,
      hasBreakingChanges: breakingChanges.length > 0 || composedSchemaBreakingChanges.length > 0,
      hasLintErrors: lintErrors.length > 0,
      hasGraphPruningErrors: graphPruneErrors.length > 0,
      checkExtensionDeliveryId: sceResult?.deliveryInfo?.id,
      checkExtensionErrorMessage: sceResult?.deliveryInfo?.errorMessage ?? undefined,
    });

    let isLinkedTrafficCheckFailed = false;
    let isLinkedPruningCheckFailed = false;

    for (const linkedSubgraph of linkedSubgraphs) {
      const targetSubgraph = await subgraphRepo.byName(linkedSubgraph.name, linkedSubgraph.namespace);
      if (!targetSubgraph) {
        continue;
      }

      const targetFederatedGraphs = await fedGraphRepo.bySubgraphLabels({
        labels: targetSubgraph.labels,
        namespaceId: targetSubgraph.namespaceId,
      });

      const namespaceRepo = new NamespaceRepository(this.db, organizationId);
      const targetNamespace = await namespaceRepo.byId(targetSubgraph.namespaceId);
      if (!targetNamespace) {
        continue;
      }

      let targetLimit = changeRetention.limit;
      targetLimit = clamp(targetNamespace?.checksTimeframeInDays ?? targetLimit, 1, targetLimit);

      const baseCheckSubgraph = checkSubgraphs.get(linkedSubgraph.baseSubgraphName);
      if (!baseCheckSubgraph) {
        continue;
      }

      const newSchemaSDL = baseCheckSubgraph.newSchemaSDL;
      let targetNewGraphQLSchema = baseCheckSubgraph.newGraphQLSchema;
      // If the graph pruning is disabled in the source namespace, the graphql schema is not computed,
      // so here we need to check if the target subgraph has graph pruning enabled and if so, we need to compute the graphql schema
      if (!targetNewGraphQLSchema && targetNamespace.enableGraphPruning && newSchemaSDL) {
        const parsedSchema = parse(newSchemaSDL);
        // this new GraphQL schema contains the location info
        targetNewGraphQLSchema = buildASTSchema(parsedSchema, { assumeValid: true, assumeValidSDL: true });
      }

      const targetCheckResult = await subgraphRepo.performSchemaCheck({
        actorId,
        blobStorage,
        admissionConfig,
        organizationSlug,
        namespace: targetNamespace,
        subgraphName: targetSubgraph.name,
        newSchemaSDL,
        subgraph: targetSubgraph,
        federatedGraphs: targetFederatedGraphs,
        skipTrafficCheck: false,
        isDeleted: !baseCheckSubgraph.newSchemaSDL,
        isTargetCheck: true,
        limit: targetLimit,
        chClient,
        newGraphQLSchema: targetNewGraphQLSchema,
        compositionOptions: {
          disableResolvabilityValidation: false,
          ignoreExternalKeys,
        },
        webhookService,
        webhookProxyUrl,
      });

      await this.addLinkedSchemaCheck({
        schemaCheckID,
        linkedSchemaCheckID: targetCheckResult.checkId,
      });

      isLinkedTrafficCheckFailed = isLinkedTrafficCheckFailed || targetCheckResult.hasClientTraffic;
      isLinkedPruningCheckFailed = isLinkedPruningCheckFailed || targetCheckResult.graphPruneErrors.length > 0;
    }

    const resultsOfGraphs = {
      compositionErrors,
      compositionWarnings,
      composedSchemaBreakingChanges,
      graphPruneErrors,
      graphPruneWarnings,
    };
    const shown = reader
      ? hideUnreadableGraphs(
          reader,
          [
            ...federatedGraphs,
            ...composedGraphs.map(({ id, targetID, namespaceId }) => ({ id, targetId: targetID, namespaceId })),
          ],
          { ...resultsOfGraphs, operationsByGraphId },
        )
      : {
          ...resultsOfGraphs,
          operationUsageStats: collectOperationUsageStats([...operationsByGraphId.values()].flat()),
        };

    return {
      response: {
        code: EnumStatusCode.OK,
      },
      breakingChanges,
      nonBreakingChanges,
      checkId: schemaCheckID,
      lintWarnings,
      lintErrors,
      proposalMatchMessage: proposalMatchMessage || undefined,
      isLinkedTrafficCheckFailed,
      isLinkedPruningCheckFailed,
      compositionErrors: shown.compositionErrors,
      compositionWarnings: shown.compositionWarnings,
      composedSchemaBreakingChanges: shown.composedSchemaBreakingChanges,
      graphPruneErrors: shown.graphPruneErrors,
      graphPruneWarnings: shown.graphPruneWarnings,
      operationUsageStats: shown.operationUsageStats,
    };
  }

  public async createSchemaCheckProposal({ schemaCheckID, proposalID }: { schemaCheckID: string; proposalID: string }) {
    await this.db.insert(schema.proposalChecks).values({
      schemaCheckId: schemaCheckID,
      proposalId: proposalID,
    });
  }

  public async addLinkedSchemaCheck(data: { schemaCheckID: string; linkedSchemaCheckID: string }) {
    if (data.schemaCheckID === data.linkedSchemaCheckID) {
      throw new Error('schemaCheckID and linkedSchemaCheckID must differ');
    }

    await this.db
      .insert(schema.linkedSchemaChecks)
      .values({
        schemaCheckId: data.schemaCheckID,
        linkedSchemaCheckId: data.linkedSchemaCheckID,
      })
      .onConflictDoNothing()
      .execute();
  }

  public async getLinkedSchemaChecks({
    schemaCheckID,
    organizationId,
  }: {
    schemaCheckID: string;
    organizationId: string;
  }) {
    const linkedSchemaChecks = await this.db
      .select({
        linkedSchemaCheckId: schema.linkedSchemaChecks.linkedSchemaCheckId,
      })
      .from(schema.linkedSchemaChecks)
      .where(eq(schema.linkedSchemaChecks.schemaCheckId, schemaCheckID));
    if (linkedSchemaChecks.length === 0) {
      return [];
    }

    const checks = await this.db.query.schemaChecks.findMany({
      where: inArray(
        schema.schemaChecks.id,
        linkedSchemaChecks.map((l) => l.linkedSchemaCheckId),
      ),
      with: {
        affectedGraphs: {
          with: {
            federatedGraph: {
              with: {
                target: {
                  columns: {
                    name: true,
                  },
                },
              },
            },
          },
        },
        subgraphs: {
          columns: {
            subgraphName: true,
          },
          with: {
            namespace: {
              columns: {
                name: true,
                organizationId: true,
              },
            },
          },
        },
      },
    });

    const linkedChecks = [];

    for (const check of checks) {
      if (!check || check.subgraphs.length === 0 || !check.subgraphs[0].namespace) {
        continue;
      }

      // Validate that the check belongs to the correct organization
      if (check.subgraphs[0].namespace.organizationId !== organizationId) {
        continue;
      }

      linkedChecks.push({
        id: check.id,
        affectedGraphNames: check.affectedGraphs.map(({ federatedGraph }) => federatedGraph.target.name),
        subgraphNames: check.subgraphs.map(({ subgraphName }) => subgraphName),
        namespace: check.subgraphs[0].namespace.name,
        hasClientTraffic: check.hasClientTraffic ?? false,
        hasGraphPruningErrors: check.hasGraphPruningErrors ?? false,
        isCheckSuccessful: isCheckSuccessful({
          isComposable: !!check.isComposable,
          isBreaking: !!check.hasBreakingChanges,
          hasClientTraffic: !!check.hasClientTraffic,
          hasLintErrors: !!check.hasLintErrors,
          hasGraphPruningErrors: !!check.hasGraphPruningErrors,
          clientTrafficCheckSkipped: !!check.clientTrafficCheckSkipped,
          hasProposalMatchError: check.proposalMatch === 'error',
          checkExtensionDeliveryId: check.checkExtensionDeliveryId || undefined,
          checkExtensionErrorMessage: check.checkExtensionErrorMessage || undefined,
        }),
        clientTrafficCheckSkipped: !!check.clientTrafficCheckSkipped,
        graphPruningCheckSkipped: !!check.graphPruningSkipped,
        isForcedSuccess: check.forcedSuccess ?? false,
      });
    }

    return linkedChecks;
  }
}
