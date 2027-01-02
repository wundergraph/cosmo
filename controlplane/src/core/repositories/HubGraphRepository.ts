import { and, asc, desc, eq, inArray, isNull, ne, or, sql } from 'drizzle-orm';
import { PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import * as schema from '../../db/schema.js';
import { traced } from '../tracing.js';

const {
  contracts,
  federatedGraphs,
  graphCompositions,
  graphCompositionSubgraphs,
  namespaceConfig,
  namespaces,
  organizations,
  schemaVersion,
  subgraphs,
  subgraphsToFederatedGraph,
  targetLabelMatchers,
  targets,
} = schema;

type HubGraphRow = {
  id: string;
  targetId: string;
  name: string;
  namespaceId: string;
  namespaceName: string;
  takesProposals: boolean | null;
  supportsFederation: boolean;
  contractOf: string | null;
  routingUrl: string;
  labelMatchers: string[];
  createdAt: Date;
};

export type HubGraph = {
  id: string;
  name: string;
  namespace: { id: string; name: string; takesProposals: boolean };
  kind: 'federated' | 'monograph';
  contractOf: string | null;
  routingUrl: string;
  labelMatchers: string[];
  createdAt: string;
};

export type HubSubgraph = {
  id: string;
  name: string;
  type: (typeof subgraphs.$inferSelect)['type'] | null;
  isEventDriven: boolean | null;
  routingUrl: string | null;
  schemaVersionId: string;
  sdl: string;
};

export type HubGraphSchemas = {
  graph: HubGraph;
  composition: { id: string; schemaVersionId: string; createdAt: string } | null;
  subgraphs: HubSubgraph[];
};

const graphColumns = {
  id: federatedGraphs.id,
  targetId: targets.id,
  name: targets.name,
  namespaceId: namespaces.id,
  namespaceName: namespaces.name,
  takesProposals: namespaceConfig.enableProposals,
  supportsFederation: federatedGraphs.supportsFederation,
  contractOf: contracts.sourceFederatedGraphId,
  routingUrl: federatedGraphs.routingUrl,
  labelMatchers: sql<string[]>`(
    select coalesce(
      json_agg(array_to_string(${targetLabelMatchers.labelMatcher}, ',') order by ${targetLabelMatchers.labelMatcher}),
      '[]'
    )
    from ${targetLabelMatchers}
    where ${targetLabelMatchers.targetId} = ${targets.id}
  )`,
  createdAt: targets.createdAt,
};

const isValidComposition = and(
  eq(graphCompositions.isFeatureFlagComposition, false),
  eq(graphCompositions.isComposable, true),
  or(isNull(graphCompositions.deploymentError), eq(graphCompositions.deploymentError, '')),
  or(isNull(graphCompositions.admissionError), eq(graphCompositions.admissionError, '')),
);

const toHubGraph = (row: HubGraphRow): HubGraph => ({
  id: row.id,
  name: row.name,
  namespace: { id: row.namespaceId, name: row.namespaceName, takesProposals: row.takesProposals ?? false },
  kind: row.supportsFederation ? 'federated' : 'monograph',
  contractOf: row.contractOf,
  routingUrl: row.routingUrl,
  labelMatchers: row.labelMatchers,
  createdAt: row.createdAt.toISOString(),
});

@traced
export class HubGraphRepository {
  constructor(private db: PostgresJsDatabase<typeof schema>) {}

  public async list(
    organizationId: string,
  ): Promise<(HubGraph & { validSchemaVersionId: string | null })[] | undefined> {
    const graphs = await this.db
      .select({ ...graphColumns, latestValidVersionId: graphCompositions.schemaVersionId })
      .from(federatedGraphs)
      .innerJoin(targets, eq(targets.id, federatedGraphs.targetId))
      .innerJoin(namespaces, eq(namespaces.id, targets.namespaceId))
      .leftJoin(namespaceConfig, eq(namespaceConfig.namespaceId, namespaces.id))
      .leftJoin(contracts, eq(contracts.downstreamFederatedGraphId, federatedGraphs.id))
      .leftJoin(
        graphCompositions,
        and(eq(graphCompositions.schemaVersionId, federatedGraphs.composedSchemaVersionId), isValidComposition),
      )
      .where(eq(targets.organizationId, organizationId))
      .orderBy(asc(namespaces.name), asc(targets.name));
    if (graphs.length === 0) {
      const [organization] = await this.db
        .select({ id: organizations.id })
        .from(organizations)
        .where(eq(organizations.id, organizationId));
      return organization && [];
    }

    // Only the graphs whose latest composition is not valid need a look at their history, which can be long.
    const olderVersionIds = await this.latestValidVersionIds(
      graphs.filter((graph) => !graph.latestValidVersionId).map((graph) => graph.targetId),
    );
    return graphs.map((graph) => ({
      ...toHubGraph(graph),
      validSchemaVersionId: graph.latestValidVersionId ?? olderVersionIds.get(graph.targetId) ?? null,
    }));
  }

  public schemasOf(input: {
    organizationId: string;
    graphId: string;
    knownSchemaVersionId?: string;
  }): Promise<HubGraphSchemas | { unchanged: true } | undefined> {
    return this.db.transaction(
      async (tx) => {
        const [graph] = await tx
          .select(graphColumns)
          .from(federatedGraphs)
          .innerJoin(targets, eq(targets.id, federatedGraphs.targetId))
          .innerJoin(namespaces, eq(namespaces.id, targets.namespaceId))
          .leftJoin(namespaceConfig, eq(namespaceConfig.namespaceId, namespaces.id))
          .leftJoin(contracts, eq(contracts.downstreamFederatedGraphId, federatedGraphs.id))
          .where(and(eq(federatedGraphs.id, input.graphId), eq(targets.organizationId, input.organizationId)));
        if (!graph) {
          return undefined;
        }

        const [composition] = await tx
          .select({
            id: graphCompositions.id,
            schemaVersionId: graphCompositions.schemaVersionId,
            createdAt: graphCompositions.createdAt,
          })
          .from(schemaVersion)
          .innerJoin(graphCompositions, eq(graphCompositions.schemaVersionId, schemaVersion.id))
          .where(and(eq(schemaVersion.targetId, graph.targetId), isValidComposition))
          .orderBy(desc(graphCompositions.createdAt))
          .limit(1);
        if (composition && composition.schemaVersionId === input.knownSchemaVersionId) {
          return { unchanged: true };
        }

        return {
          graph: toHubGraph(graph),
          composition: composition ? { ...composition, createdAt: composition.createdAt.toISOString() } : null,
          subgraphs: composition
            ? await this.composedSubgraphs(tx, composition.id)
            : await this.publishedSubgraphs(tx, graph.id),
        };
      },
      { isolationLevel: 'repeatable read', accessMode: 'read only' },
    );
  }

  private async latestValidVersionIds(targetIds: string[]): Promise<Map<string, string>> {
    if (targetIds.length === 0) {
      return new Map();
    }

    const versions = await this.db
      .selectDistinctOn([schemaVersion.targetId], { targetId: schemaVersion.targetId, id: schemaVersion.id })
      .from(schemaVersion)
      .innerJoin(graphCompositions, eq(graphCompositions.schemaVersionId, schemaVersion.id))
      .where(and(inArray(schemaVersion.targetId, targetIds), isValidComposition))
      .orderBy(schemaVersion.targetId, desc(graphCompositions.createdAt));
    return new Map(versions.map(({ targetId, id }) => [targetId, id]));
  }

  private async composedSubgraphs(tx: PostgresJsDatabase<typeof schema>, compositionId: string) {
    const rows = await tx
      .select({
        id: graphCompositionSubgraphs.subgraphId,
        name: graphCompositionSubgraphs.subgraphName,
        type: subgraphs.type,
        isEventDriven: subgraphs.isEventDrivenGraph,
        routingUrl: subgraphs.routingUrl,
        schemaVersionId: schemaVersion.id,
        sdl: schemaVersion.schemaSDL,
      })
      .from(graphCompositionSubgraphs)
      .innerJoin(schemaVersion, eq(schemaVersion.id, graphCompositionSubgraphs.schemaVersionId))
      .leftJoin(subgraphs, eq(subgraphs.id, graphCompositionSubgraphs.subgraphId))
      .where(
        and(
          eq(graphCompositionSubgraphs.graphCompositionId, compositionId),
          ne(graphCompositionSubgraphs.changeType, 'removed'),
        ),
      )
      .orderBy(asc(graphCompositionSubgraphs.subgraphName));

    return rows.map((row) => ({ ...row, sdl: row.sdl ?? '' }));
  }

  private async publishedSubgraphs(tx: PostgresJsDatabase<typeof schema>, graphId: string) {
    const rows = await tx
      .select({
        id: subgraphs.id,
        name: targets.name,
        type: subgraphs.type,
        isEventDriven: subgraphs.isEventDrivenGraph,
        routingUrl: subgraphs.routingUrl,
        schemaVersionId: schemaVersion.id,
        sdl: schemaVersion.schemaSDL,
      })
      .from(subgraphsToFederatedGraph)
      .innerJoin(subgraphs, eq(subgraphs.id, subgraphsToFederatedGraph.subgraphId))
      .innerJoin(targets, eq(targets.id, subgraphs.targetId))
      .innerJoin(schemaVersion, eq(schemaVersion.id, subgraphs.schemaVersionId))
      .where(eq(subgraphsToFederatedGraph.federatedGraphId, graphId))
      .orderBy(asc(targets.name));

    return rows.map((row) => ({ ...row, sdl: row.sdl ?? '' }));
  }
}
