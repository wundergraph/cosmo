import { createHash } from 'node:crypto';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { and, count, desc, eq, gt, inArray, lt, ne, sql, SQL } from 'drizzle-orm';
import { PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import { joinLabel, splitLabel } from '@wundergraph/cosmo-shared';
import pLimit from 'p-limit';
import { GraphQLSchema } from 'graphql';
import { ProposalState, ProposalOrigin } from '../../db/models.js';
import * as schema from '../../db/schema.js';
import {
  GetChecksResponse,
  Label,
  LintSeverityLevel,
  ProposalDTO,
  ProposalSubgraphDTO,
  SchemaCheckDTO,
} from '../../types/index.js';
import { getDiffBetweenGraphs } from '../composition/schemaCheck.js';
import { isCheckSuccessful, normalizeLabels } from '../util.js';
import { ServiceError } from '../errors/errors.js';
import { traced } from '../tracing.js';
import { buildSchema } from '../composition/composition.js';
import { SchemaCheckRepository } from './SchemaCheckRepository.js';

const proposalComparisonConcurrency = 5;

/**
 * Repository for organization related operations.
 */

export class ProposalNotDraftError extends ServiceError {
  constructor(state: ProposalState) {
    super(EnumStatusCode.ERR, `Proposal is in ${state} state, cannot update subgraphs`);
  }
}

export class ProposalPublishedError extends ServiceError {
  constructor(state: ProposalState) {
    super(EnumStatusCode.ERR, `Proposal is in PUBLISHED state, cannot update state to ${state}`);
  }
}

@traced
export class ProposalRepository {
  constructor(
    private db: PostgresJsDatabase<typeof schema>,
    private organizationId: string,
  ) {}

  public async createProposal({
    federatedGraphId,
    name,
    userId,
    proposalSubgraphs,
    origin,
  }: {
    federatedGraphId: string;
    name: string;
    userId: string;
    proposalSubgraphs: {
      subgraphId?: string;
      subgraphName: string;
      schemaSDL: string;
      isDeleted: boolean;
      isNew: boolean;
      currentSchemaVersionId?: string;
      labels: Label[];
    }[];
    origin: ProposalOrigin;
  }): Promise<ProposalDTO> {
    const proposal = await this.db
      .insert(schema.proposals)
      .values({
        federatedGraphId,
        name,
        createdById: userId || undefined,
        state: 'DRAFT',
        origin,
      })
      .returning();

    await this.db.insert(schema.proposalSubgraphs).values(
      proposalSubgraphs.map((subgraph) => ({
        proposalId: proposal[0].id,
        subgraphId: subgraph.subgraphId || null,
        subgraphName: subgraph.subgraphName,
        schemaSDL: subgraph.schemaSDL || null,
        isDeleted: subgraph.isDeleted,
        isNew: subgraph.isNew,
        currentSchemaVersionId: subgraph.currentSchemaVersionId || null,
        labels: subgraph.isNew ? normalizeLabels(subgraph.labels).map((l) => joinLabel(l)) : undefined,
      })),
    );

    return {
      id: proposal[0].id,
      name: proposal[0].name,
      createdAt: proposal[0].createdAt.toISOString(),
      createdById: proposal[0].createdById || '',
      state: proposal[0].state,
      federatedGraphId: proposal[0].federatedGraphId,
      origin: proposal[0].origin,
    };
  }

  public async ById(
    id: string,
  ): Promise<{ proposal: ProposalDTO; proposalSubgraphs: ProposalSubgraphDTO[] } | undefined> {
    const proposal = await this.db
      .select({
        id: schema.proposals.id,
        name: schema.proposals.name,
        createdAt: schema.proposals.createdAt,
        createdById: schema.proposals.createdById,
        createdByEmail: schema.users.email,
        state: schema.proposals.state,
        federatedGraphId: schema.proposals.federatedGraphId,
        origin: schema.proposals.origin,
      })
      .from(schema.proposals)
      .innerJoin(schema.federatedGraphs, eq(schema.proposals.federatedGraphId, schema.federatedGraphs.id))
      .innerJoin(schema.targets, eq(schema.federatedGraphs.targetId, schema.targets.id))
      .leftJoin(schema.users, eq(schema.proposals.createdById, schema.users.id))
      .where(and(eq(schema.proposals.id, id), eq(schema.targets.organizationId, this.organizationId)));

    const proposalSubgraphs = await this.db
      .select({
        id: schema.proposalSubgraphs.id,
        subgraphId: schema.proposalSubgraphs.subgraphId,
        subgraphName: schema.proposalSubgraphs.subgraphName,
        schemaSDL: schema.proposalSubgraphs.schemaSDL,
        isDeleted: schema.proposalSubgraphs.isDeleted,
        currentSchemaVersionId: schema.proposalSubgraphs.currentSchemaVersionId,
        isNew: schema.proposalSubgraphs.isNew,
        labels: schema.proposalSubgraphs.labels,
      })
      .from(schema.proposalSubgraphs)
      .where(eq(schema.proposalSubgraphs.proposalId, id));

    if (proposal.length === 0) {
      return undefined;
    }
    return {
      proposal: {
        id: proposal[0].id,
        name: proposal[0].name,
        createdAt: proposal[0].createdAt.toISOString(),
        createdById: proposal[0].createdById || '',
        createdByEmail: proposal[0].createdByEmail || '',
        state: proposal[0].state,
        federatedGraphId: proposal[0].federatedGraphId,
        origin: proposal[0].origin,
      },
      proposalSubgraphs: proposalSubgraphs.map((subgraph) => ({
        id: subgraph.id,
        subgraphId: subgraph.subgraphId || undefined,
        subgraphName: subgraph.subgraphName,
        schemaSDL: subgraph.schemaSDL || '',
        isDeleted: subgraph.isDeleted,
        currentSchemaVersionId: subgraph.currentSchemaVersionId || undefined,
        isNew: subgraph.isNew,
        labels: subgraph.labels ? subgraph.labels.map((l) => splitLabel(l)) : [],
      })),
    };
  }

  public async ByName({
    name,
    federatedGraphId,
  }: {
    name: string;
    federatedGraphId: string;
  }): Promise<{ proposal: ProposalDTO; proposalSubgraphs: ProposalSubgraphDTO[] } | undefined> {
    const proposal = await this.db
      .select({
        id: schema.proposals.id,
        name: schema.proposals.name,
        createdAt: schema.proposals.createdAt,
        createdById: schema.proposals.createdById,
        createdByEmail: schema.users.email,
        state: schema.proposals.state,
        federatedGraphId: schema.proposals.federatedGraphId,
        origin: schema.proposals.origin,
      })
      .from(schema.proposals)
      .innerJoin(schema.federatedGraphs, eq(schema.proposals.federatedGraphId, schema.federatedGraphs.id))
      .innerJoin(schema.targets, eq(schema.federatedGraphs.targetId, schema.targets.id))
      .leftJoin(schema.users, eq(schema.proposals.createdById, schema.users.id))
      .where(
        and(
          eq(schema.proposals.name, name),
          eq(schema.proposals.federatedGraphId, federatedGraphId),
          eq(schema.targets.organizationId, this.organizationId),
        ),
      );

    if (proposal.length === 0) {
      return undefined;
    }

    const proposalSubgraphs = await this.db
      .select({
        id: schema.proposalSubgraphs.id,
        subgraphId: schema.proposalSubgraphs.subgraphId,
        subgraphName: schema.proposalSubgraphs.subgraphName,
        schemaSDL: schema.proposalSubgraphs.schemaSDL,
        isDeleted: schema.proposalSubgraphs.isDeleted,
        currentSchemaVersionId: schema.proposalSubgraphs.currentSchemaVersionId,
        isNew: schema.proposalSubgraphs.isNew,
        labels: schema.proposalSubgraphs.labels,
      })
      .from(schema.proposalSubgraphs)
      .where(eq(schema.proposalSubgraphs.proposalId, proposal[0].id));

    return {
      proposal: {
        id: proposal[0].id,
        name: proposal[0].name,
        createdAt: proposal[0].createdAt.toISOString(),
        createdById: proposal[0].createdById || '',
        createdByEmail: proposal[0].createdByEmail || '',
        state: proposal[0].state,
        federatedGraphId: proposal[0].federatedGraphId,
        origin: proposal[0].origin,
      },
      proposalSubgraphs: proposalSubgraphs.map((subgraph) => ({
        id: subgraph.id,
        subgraphId: subgraph.subgraphId || undefined,
        subgraphName: subgraph.subgraphName,
        schemaSDL: subgraph.schemaSDL || '',
        isDeleted: subgraph.isDeleted,
        currentSchemaVersionId: subgraph.currentSchemaVersionId || undefined,
        isNew: subgraph.isNew,
        labels: subgraph.labels ? subgraph.labels.map((l) => splitLabel(l)) : [],
      })),
    };
  }

  public async ByFederatedGraphId({
    federatedGraphId,
    proposalName,
    startDate,
    endDate,
    limit,
    offset,
  }: {
    federatedGraphId: string;
    proposalName?: string;
    startDate?: string;
    endDate?: string;
    limit: number;
    offset: number;
  }): Promise<{ proposals: { proposal: ProposalDTO; proposalSubgraphs: ProposalSubgraphDTO[] }[] }> {
    const conditions: (SQL<unknown> | undefined)[] = [];

    if (proposalName) {
      conditions.push(eq(schema.proposals.name, proposalName));
    }

    if (startDate && endDate) {
      conditions.push(
        gt(schema.proposals.createdAt, new Date(startDate)),
        lt(schema.proposals.createdAt, new Date(endDate)),
      );
    }

    const proposalsWithSubgraphs: { proposal: ProposalDTO; proposalSubgraphs: ProposalSubgraphDTO[] }[] = [];
    const proposalsQuery = this.db
      .select({
        id: schema.proposals.id,
        name: schema.proposals.name,
        createdAt: schema.proposals.createdAt,
        createdById: schema.proposals.createdById,
        createdByEmail: schema.users.email,
        state: schema.proposals.state,
        federatedGraphId: schema.proposals.federatedGraphId,
        origin: schema.proposals.origin,
      })
      .from(schema.proposals)
      .innerJoin(schema.federatedGraphs, eq(schema.proposals.federatedGraphId, schema.federatedGraphs.id))
      .innerJoin(schema.targets, eq(schema.federatedGraphs.targetId, schema.targets.id))
      .leftJoin(schema.users, eq(schema.proposals.createdById, schema.users.id))
      .where(
        and(
          ...conditions,
          eq(schema.targets.organizationId, this.organizationId),
          eq(schema.federatedGraphs.id, federatedGraphId),
        ),
      )
      .orderBy(desc(schema.proposals.createdAt));

    if (limit) {
      proposalsQuery.limit(limit);
    }

    if (offset) {
      proposalsQuery.offset(offset);
    }

    const proposals = await proposalsQuery;

    if (proposals.length === 0) {
      return {
        proposals: [],
      };
    }

    for (const proposal of proposals) {
      const proposalSubgraphs = await this.db
        .select({
          id: schema.proposalSubgraphs.id,
          subgraphId: schema.proposalSubgraphs.subgraphId,
          subgraphName: schema.proposalSubgraphs.subgraphName,
          schemaSDL: schema.proposalSubgraphs.schemaSDL,
          isDeleted: schema.proposalSubgraphs.isDeleted,
          isNew: schema.proposalSubgraphs.isNew,
          labels: schema.proposalSubgraphs.labels,
        })
        .from(schema.proposalSubgraphs)
        .where(eq(schema.proposalSubgraphs.proposalId, proposal.id));

      proposalsWithSubgraphs.push({
        proposal: {
          id: proposal.id,
          name: proposal.name,
          createdAt: proposal.createdAt.toISOString(),
          createdById: proposal.createdById || '',
          createdByEmail: proposal.createdByEmail || '',
          state: proposal.state,
          federatedGraphId: proposal.federatedGraphId,
          origin: proposal.origin,
        },
        proposalSubgraphs: proposalSubgraphs.map((subgraph) => ({
          id: subgraph.id,
          subgraphId: subgraph.subgraphId || undefined,
          subgraphName: subgraph.subgraphName,
          schemaSDL: subgraph.schemaSDL || '',
          isDeleted: subgraph.isDeleted,
          isNew: subgraph.isNew,
          labels: subgraph.labels ? subgraph.labels.map((l) => splitLabel(l)) : [],
        })),
      });
    }

    return {
      proposals: proposalsWithSubgraphs,
    };
  }

  public async countByFederatedGraphId({
    federatedGraphId,
    proposalName,
    startDate,
    endDate,
  }: {
    federatedGraphId: string;
    proposalName?: string;
    startDate?: string;
    endDate?: string;
  }): Promise<number> {
    const conditions: (SQL<unknown> | undefined)[] = [];

    if (proposalName) {
      conditions.push(eq(schema.proposals.name, proposalName));
    }

    if (startDate && endDate) {
      conditions.push(
        gt(schema.proposals.createdAt, new Date(startDate)),
        lt(schema.proposals.createdAt, new Date(endDate)),
      );
    }

    const result = await this.db
      .select({
        count: count(),
      })
      .from(schema.proposals)
      .innerJoin(schema.federatedGraphs, eq(schema.proposals.federatedGraphId, schema.federatedGraphs.id))
      .innerJoin(schema.targets, eq(schema.federatedGraphs.targetId, schema.targets.id))
      .where(
        and(
          ...conditions,
          eq(schema.targets.organizationId, this.organizationId),
          eq(schema.proposals.federatedGraphId, federatedGraphId),
        ),
      );

    return result[0]?.count || 0;
  }

  public async updateState({
    id,
    state,
  }: {
    id: string;
    state: ProposalState;
  }): Promise<{ ok: true } | { ok: false; error: ProposalPublishedError }> {
    const updated = await this.db
      .update(schema.proposals)
      .set({ state })
      .where(
        and(eq(schema.proposals.id, id), state === 'PUBLISHED' ? undefined : ne(schema.proposals.state, 'PUBLISHED')),
      )
      .returning({ id: schema.proposals.id })
      .execute();
    if (updated.length === 0) {
      return { ok: false, error: new ProposalPublishedError(state) };
    }

    return { ok: true };
  }

  public replaceSubgraphs({
    id,
    proposalSubgraphs,
  }: {
    id: string;
    proposalSubgraphs: {
      subgraphId?: string;
      subgraphName: string;
      schemaSDL: string;
      isDeleted: boolean;
      isNew: boolean;
      currentSchemaVersionId?: string;
      labels: Label[];
    }[];
  }): Promise<{ ok: true } | { ok: false; error: ProposalNotDraftError }> {
    return this.db.transaction(async (tx) => {
      const [proposal] = await tx
        .select({ state: schema.proposals.state })
        .from(schema.proposals)
        .where(eq(schema.proposals.id, id))
        .for('update')
        .execute();
      if (proposal.state !== 'DRAFT') {
        return { ok: false, error: new ProposalNotDraftError(proposal.state) };
      }

      await tx.delete(schema.proposalSubgraphs).where(eq(schema.proposalSubgraphs.proposalId, id));
      await tx.insert(schema.proposalSubgraphs).values(
        proposalSubgraphs.map((subgraph) => ({
          proposalId: id,
          subgraphId: subgraph.subgraphId || null,
          subgraphName: subgraph.subgraphName,
          schemaSDL: subgraph.schemaSDL || null,
          isDeleted: subgraph.isDeleted,
          isNew: subgraph.isNew,
          currentSchemaVersionId: subgraph.currentSchemaVersionId || null,
          labels: subgraph.isNew ? normalizeLabels(subgraph.labels).map((l) => joinLabel(l)) : undefined,
        })),
      );
      return { ok: true };
    });
  }

  public async configureProposalConfig({
    namespaceId,
    checkSeverityLevel,
    publishSeverityLevel,
  }: {
    namespaceId: string;
    checkSeverityLevel: LintSeverityLevel;
    publishSeverityLevel: LintSeverityLevel;
  }) {
    await this.db
      .insert(schema.namespaceProposalConfig)
      .values({
        namespaceId,
        checkSeverityLevel,
        publishSeverityLevel,
      })
      .onConflictDoUpdate({
        target: schema.namespaceProposalConfig.namespaceId,
        set: {
          checkSeverityLevel,
          publishSeverityLevel,
        },
      });
  }

  public async deleteProposalConfig({ namespaceId }: { namespaceId: string }) {
    await this.db
      .delete(schema.namespaceProposalConfig)
      .where(eq(schema.namespaceProposalConfig.namespaceId, namespaceId));
  }

  public async getProposalConfig({ namespaceId }: { namespaceId: string }) {
    const proposalConfig = await this.db
      .select({
        checkSeverityLevel: schema.namespaceProposalConfig.checkSeverityLevel,
        publishSeverityLevel: schema.namespaceProposalConfig.publishSeverityLevel,
      })
      .from(schema.namespaceProposalConfig)
      .innerJoin(schema.namespaces, eq(schema.namespaceProposalConfig.namespaceId, schema.namespaces.id))
      .where(
        and(
          eq(schema.namespaceProposalConfig.namespaceId, namespaceId),
          eq(schema.namespaces.organizationId, this.organizationId),
        ),
      );

    if (proposalConfig.length === 0) {
      return;
    }

    return proposalConfig[0];
  }

  public async getProposalSubgraphsBySubgraph({
    subgraphName,
    namespaceId,
    approvedOnly = false,
  }: {
    subgraphName: string;
    namespaceId: string;
    approvedOnly?: boolean;
  }) {
    const proposalSubgraphs = await this.db
      .select({
        id: schema.proposalSubgraphs.id,
        proposalId: schema.proposalSubgraphs.proposalId,
        proposedSchemaSDL: schema.proposalSubgraphs.schemaSDL,
        isDeleted: schema.proposalSubgraphs.isDeleted,
        isNew: schema.proposalSubgraphs.isNew,
      })
      .from(schema.proposalSubgraphs)
      .innerJoin(schema.proposals, eq(schema.proposalSubgraphs.proposalId, schema.proposals.id))
      .innerJoin(schema.federatedGraphs, eq(schema.proposals.federatedGraphId, schema.federatedGraphs.id))
      .innerJoin(schema.targets, eq(schema.federatedGraphs.targetId, schema.targets.id))
      .where(
        and(
          eq(schema.proposalSubgraphs.subgraphName, subgraphName),
          eq(schema.targets.namespaceId, namespaceId),
          eq(schema.targets.organizationId, this.organizationId),
          approvedOnly
            ? eq(schema.proposals.state, 'APPROVED')
            : inArray(schema.proposals.state, ['DRAFT', 'APPROVED']),
        ),
      );

    return proposalSubgraphs;
  }

  private static getSchemaCacheKey(sdl: string): string {
    return createHash('sha256').update(sdl).digest('hex');
  }

  private static async compareProposedSchema({
    proposalSubgraph: { proposalId, id: proposalSubgraphId, proposedSchemaSDL, isDeleted: proposalSubgraphIsDeleted },
    schemaSDL,
    baseSchema,
    isDeleted,
    routerCompatibilityVersion,
    cachedSchemas,
  }: {
    proposalSubgraph: {
      id: string;
      proposalId: string;
      proposedSchemaSDL: string | null;
      isDeleted: boolean;
      isNew: boolean;
    };
    baseSchema: GraphQLSchema;
    schemaSDL: string;
    routerCompatibilityVersion: string;
    isDeleted: boolean;
    cachedSchemas: Map<string, GraphQLSchema>;
  }): Promise<{ proposalId: string; proposalSubgraphId: string; isMatch: boolean } | null> {
    const base = { proposalId, proposalSubgraphId };
    if (proposalSubgraphIsDeleted && isDeleted) {
      return { ...base, isMatch: true };
    }

    if (!proposedSchemaSDL) {
      return null;
    }

    if (proposedSchemaSDL === schemaSDL) {
      return { ...base, isMatch: true };
    }

    // Build the proposed schema only once by caching the result, if `buildSchema` fails we skip this proposal
    // completely to match the `diff.kind === 'failure'` behavior
    const cacheKey = ProposalRepository.getSchemaCacheKey(proposedSchemaSDL);
    let proposedSchema = cachedSchemas.get(cacheKey);
    if (!proposedSchema) {
      proposedSchema = new GraphQLSchema({});
      if (proposedSchemaSDL.length > 0) {
        try {
          const built = buildSchema(proposedSchemaSDL, true, routerCompatibilityVersion);
          if (!built.success) {
            return null;
          }

          proposedSchema = built.schema;
        } catch {
          return null;
        }
      }

      cachedSchemas.set(cacheKey, proposedSchema);
    }

    const diff = await getDiffBetweenGraphs(baseSchema, proposedSchema, routerCompatibilityVersion);
    return diff.kind === 'failure' ? null : { ...base, isMatch: diff.changes.length === 0 };
  }

  public async matchSchemaWithProposals({
    subgraphName,
    namespaceId,
    schemaCheckId,
    schemaSDL,
    routerCompatibilityVersion,
    isDeleted,
    approvedOnly = false,
  }: {
    subgraphName: string;
    namespaceId: string;
    schemaCheckId?: string;
    schemaSDL: string;
    routerCompatibilityVersion: string;
    isDeleted: boolean;
    approvedOnly?: boolean;
  }): Promise<{ proposalId: string; proposalSubgraphId: string }[]> {
    const proposalSubgraphs = await this.getProposalSubgraphsBySubgraph({ subgraphName, namespaceId, approvedOnly });
    if (proposalSubgraphs.length === 0) {
      return [];
    }

    // Normalize the incoming schema once instead of once per proposal. Mirrors getDiffBetweenGraphs:
    // an empty or invalid old schema is diffed as an empty schema.
    let baseSchema: GraphQLSchema | undefined;
    if (schemaSDL && schemaSDL.length > 0) {
      try {
        const built = buildSchema(schemaSDL, true, routerCompatibilityVersion);
        baseSchema = built.success ? built.schema : new GraphQLSchema({});
      } catch {
        // If we are unable to parse the base schema, bail. We do this because we don't want to compare the old
        // schemas with an invalid one
        return [];
      }
    }

    const cachedSchemas = new Map<string, GraphQLSchema>();
    if (baseSchema) {
      cachedSchemas.set(ProposalRepository.getSchemaCacheKey(schemaSDL), baseSchema);
    } else {
      // The new schema is empty, we'll initialize an empty object so old schemas can be compared to it
      baseSchema = new GraphQLSchema({});
    }

    const limit = pLimit(proposalComparisonConcurrency);
    const results = await Promise.all(
      proposalSubgraphs.map((ps) =>
        limit(() =>
          ProposalRepository.compareProposedSchema({
            proposalSubgraph: ps,
            baseSchema,
            schemaSDL,
            routerCompatibilityVersion,
            isDeleted,
            cachedSchemas,
          }),
        ),
      ),
    );

    const evaluated = results.filter((r) => r !== null);
    if (schemaCheckId && evaluated.length > 0) {
      await this.db
        .insert(schema.schemaCheckProposalMatch)
        .values(
          evaluated.map(({ proposalId, isMatch }) => ({
            proposalId,
            proposalMatch: isMatch,
            schemaCheckId,
          })),
        )
        .onConflictDoUpdate({
          target: [schema.schemaCheckProposalMatch.schemaCheckId, schema.schemaCheckProposalMatch.proposalId],
          set: { proposalMatch: sql`excluded.proposal_match` },
        });
    }

    return evaluated
      .filter((r) => r.isMatch)
      .map(({ proposalId, proposalSubgraphId }) => ({ proposalId, proposalSubgraphId }));
  }

  public async getLatestCheckForProposal(
    proposalId: string,
  ): Promise<{ checkId: string; isSuccessful: boolean } | null> {
    const latestCheck = await this.db
      .select({
        schemaCheckId: schema.proposalChecks.schemaCheckId,
      })
      .from(schema.proposalChecks)
      .where(eq(schema.proposalChecks.proposalId, proposalId))
      .orderBy(desc(schema.proposalChecks.createdAt))
      .limit(1);

    if (latestCheck.length === 0) {
      return null;
    }

    const check = await this.db
      .select({
        id: schema.schemaChecks.id,
        isComposable: schema.schemaChecks.isComposable,
        isBreaking: schema.schemaChecks.hasBreakingChanges,
        hasClientTraffic: schema.schemaChecks.hasClientTraffic,
        hasLintErrors: schema.schemaChecks.hasLintErrors,
        hasGraphPruningErrors: schema.schemaChecks.hasGraphPruningErrors,
        clientTrafficCheckSkipped: schema.schemaChecks.clientTrafficCheckSkipped,
        checkExtensionDeliveryId: schema.schemaChecks.checkExtensionDeliveryId,
        checkExtensionErrorMessage: schema.schemaChecks.checkExtensionErrorMessage,
      })
      .from(schema.schemaChecks)
      .where(eq(schema.schemaChecks.id, latestCheck[0].schemaCheckId))
      .limit(1);

    if (check.length === 0) {
      return null;
    }

    // Apply the same logic as isCheckSuccessful helper function
    const isComposable = Boolean(check[0].isComposable);
    const isBreaking = Boolean(check[0].isBreaking);
    const hasClientTraffic = Boolean(check[0].hasClientTraffic);
    const hasLintErrors = Boolean(check[0].hasLintErrors);
    const hasGraphPruningErrors = Boolean(check[0].hasGraphPruningErrors);
    const clientTrafficCheckSkipped = Boolean(check[0].clientTrafficCheckSkipped);
    const checkExtensionDeliveryId = check[0].checkExtensionDeliveryId || undefined;
    const checkExtensionErrorMessage = check[0].checkExtensionErrorMessage || undefined;

    const schemaCheckRepo = new SchemaCheckRepository(this.db);
    const linkedChecks = await schemaCheckRepo.getLinkedSchemaChecks({
      schemaCheckID: check[0].id,
      organizationId: this.organizationId,
    });
    const isLinkedTrafficCheckFailed = linkedChecks.some(
      (linkedCheck) => linkedCheck.hasClientTraffic && !linkedCheck.isForcedSuccess,
    );
    const isLinkedPruningCheckFailed = linkedChecks.some(
      (linkedCheck) => linkedCheck.hasGraphPruningErrors && !linkedCheck.isForcedSuccess,
    );

    const isSuccessful = isCheckSuccessful({
      isComposable,
      isBreaking,
      hasClientTraffic,
      hasLintErrors,
      hasGraphPruningErrors,
      clientTrafficCheckSkipped,
      hasProposalMatchError: false,
      isLinkedTrafficCheckFailed,
      isLinkedPruningCheckFailed,
      checkExtensionDeliveryId,
      checkExtensionErrorMessage,
    });

    return {
      checkId: check[0].id,
      isSuccessful,
    };
  }

  public async getChecksByProposalId({
    proposalId,
    federatedGraphId,
    organizationId,
    limit,
    offset,
    startDate,
    endDate,
  }: {
    proposalId: string;
    federatedGraphId: string;
    organizationId: string;
    limit: number;
    offset: number;
    startDate?: string;
    endDate?: string;
  }): Promise<GetChecksResponse> {
    const conditions: (SQL<unknown> | undefined)[] = [eq(schema.proposalChecks.proposalId, proposalId)];

    if (startDate && endDate) {
      conditions.push(
        gt(schema.proposalChecks.createdAt, new Date(startDate)),
        lt(schema.proposalChecks.createdAt, new Date(endDate)),
      );
    }

    const checksListQuery = this.db
      .select({
        id: schema.schemaChecks.id,
        createdAt: schema.schemaChecks.createdAt,
        isComposable: schema.schemaChecks.isComposable,
        hasBreakingChanges: schema.schemaChecks.hasBreakingChanges,
        hasClientTraffic: schema.schemaChecks.hasClientTraffic,
        forcedSuccess: schema.schemaChecks.forcedSuccess,
        hasLintErrors: schema.schemaChecks.hasLintErrors,
        hasGraphPruningErrors: schema.schemaChecks.hasGraphPruningErrors,
        clientTrafficCheckSkipped: schema.schemaChecks.clientTrafficCheckSkipped,
        lintSkipped: schema.schemaChecks.lintSkipped,
        graphPruningSkipped: schema.schemaChecks.graphPruningSkipped,
        ghDetails: schema.schemaChecks.ghDetails,
        isDeleted: schema.schemaChecks.isDeleted,
        proposalMatch: schema.schemaChecks.proposalMatch,
        compositionSkipped: schema.schemaChecks.compositionSkipped,
        breakingChangesSkipped: schema.schemaChecks.breakingChangesSkipped,
        errorMessage: schema.schemaChecks.errorMessage,
        checkExtensionDeliveryId: schema.schemaChecks.checkExtensionDeliveryId,
        checkExtensionErrorMessage: schema.schemaChecks.checkExtensionErrorMessage,
      })
      .from(schema.proposalChecks)
      .innerJoin(schema.schemaChecks, eq(schema.proposalChecks.schemaCheckId, schema.schemaChecks.id))
      .where(and(...conditions))
      .orderBy(desc(schema.proposalChecks.createdAt));

    if (limit) {
      checksListQuery.limit(limit);
    }

    if (offset) {
      checksListQuery.offset(offset);
    }

    const checksList = await checksListQuery;

    // Get the total count of checks for this proposal
    const checksCount = await this.db
      .select({
        schemaCheckId: schema.proposalChecks.schemaCheckId,
      })
      .from(schema.proposalChecks)
      .where(and(...conditions));

    const schemaCheckRepo = new SchemaCheckRepository(this.db);
    // Get all checkedSubgraphs for all checks in one go
    const checksWithSubgraphs = await Promise.all(
      checksList.map(async (c) => {
        const checkedSubgraphs = await schemaCheckRepo.getCheckedSubgraphsForCheckIdAndFederatedGraphId({
          checkId: c.id,
          federatedGraphId,
        });

        const linkedChecks = await schemaCheckRepo.getLinkedSchemaChecks({
          schemaCheckID: c.id,
          organizationId,
        });

        return {
          id: c.id,
          timestamp: c.createdAt.toISOString(),
          isBreaking: c.hasBreakingChanges ?? false,
          isComposable: c.isComposable ?? false,
          isDeleted: c.isDeleted ?? false,
          hasClientTraffic: c.hasClientTraffic ?? false,
          isForcedSuccess: c.forcedSuccess ?? false,
          ghDetails: c.ghDetails
            ? {
                commitSha: c.ghDetails.commitSha,
                ownerSlug: c.ghDetails.ownerSlug,
                repositorySlug: c.ghDetails.repositorySlug,
                checkRunId: c.ghDetails.checkRunId,
              }
            : undefined,
          hasLintErrors: c.hasLintErrors ?? false,
          hasGraphPruningErrors: c.hasGraphPruningErrors ?? false,
          clientTrafficCheckSkipped: c.clientTrafficCheckSkipped ?? false,
          lintSkipped: c.lintSkipped ?? false,
          graphPruningSkipped: c.graphPruningSkipped ?? false,
          checkedSubgraphs,
          proposalMatch: c.proposalMatch || undefined,
          compositionSkipped: c.compositionSkipped ?? false,
          breakingChangesSkipped: c.breakingChangesSkipped ?? false,
          errorMessage: c.errorMessage || undefined,
          linkedChecks,
          checkExtensionDeliveryId: c.checkExtensionDeliveryId || undefined,
          checkExtensionErrorMessage: c.checkExtensionErrorMessage || undefined,
          hasFeatureSubgraphCheck: checkedSubgraphs.some((cs) => cs.isFeatureSubgraph),
        } satisfies SchemaCheckDTO;
      }),
    );

    return {
      checks: checksWithSubgraphs,
      checksCount: checksCount.length,
    };
  }

  public async markProposalSubgraphAsPublished({
    proposalSubgraphId,
    proposalId,
  }: {
    proposalSubgraphId: string;
    proposalId: string;
  }) {
    await this.db
      .update(schema.proposalSubgraphs)
      .set({ isPublished: true })
      .where(
        and(eq(schema.proposalSubgraphs.id, proposalSubgraphId), eq(schema.proposalSubgraphs.proposalId, proposalId)),
      );

    const proposalSubgraphs = await this.db
      .select({
        id: schema.proposalSubgraphs.id,
        isPublished: schema.proposalSubgraphs.isPublished,
      })
      .from(schema.proposalSubgraphs)
      .where(eq(schema.proposalSubgraphs.proposalId, proposalId));

    // if all the proposalSubgraphs are published, update the proposal state to PUBLISHED
    const allPublished = proposalSubgraphs.every((subgraph) => subgraph.isPublished);
    if (allPublished) {
      await this.updateState({ id: proposalId, state: 'PUBLISHED' });
    }

    return {
      allSubgraphsPublished: allPublished,
    };
  }

  public async getProposalByCheckId({ checkId }: { checkId: string }) {
    const proposal = await this.db
      .select({
        proposalId: schema.proposals.id,
        proposalName: schema.proposals.name,
      })
      .from(schema.proposalChecks)
      .innerJoin(schema.proposals, eq(schema.proposalChecks.proposalId, schema.proposals.id))
      .innerJoin(schema.federatedGraphs, eq(schema.proposals.federatedGraphId, schema.federatedGraphs.id))
      .innerJoin(schema.targets, eq(schema.federatedGraphs.targetId, schema.targets.id))
      .where(
        and(eq(schema.proposalChecks.schemaCheckId, checkId), eq(schema.targets.organizationId, this.organizationId)),
      );

    if (proposal.length === 0) {
      return undefined;
    }

    return {
      proposalId: proposal[0].proposalId,
      proposalName: proposal[0].proposalName,
    };
  }

  public async getProposalSchemaMatchesOfCheck({
    checkId,
    federatedGraphId,
  }: {
    checkId: string;
    federatedGraphId: string;
  }) {
    const proposalMatches = await this.db
      .select({
        proposalId: schema.schemaCheckProposalMatch.proposalId,
        proposalName: schema.proposals.name,
        proposalMatch: schema.schemaCheckProposalMatch.proposalMatch,
      })
      .from(schema.schemaCheckProposalMatch)
      .innerJoin(schema.proposals, eq(schema.schemaCheckProposalMatch.proposalId, schema.proposals.id))
      .innerJoin(schema.federatedGraphs, eq(schema.proposals.federatedGraphId, schema.federatedGraphs.id))
      .innerJoin(schema.targets, eq(schema.federatedGraphs.targetId, schema.targets.id))
      .where(
        and(
          eq(schema.schemaCheckProposalMatch.schemaCheckId, checkId),
          eq(schema.proposals.federatedGraphId, federatedGraphId),
          eq(schema.targets.organizationId, this.organizationId),
        ),
      );

    return proposalMatches;
  }
}
