import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { and, eq } from 'drizzle-orm';
import { PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import postgres from 'postgres';
import * as schema from '../../db/schema.js';
import { ServiceError } from '../errors/errors.js';
import { traced } from '../tracing.js';

const { federatedGraphs, hubGraphLinks, targets } = schema;

type HubGraphLink = typeof hubGraphLinks.$inferSelect;

export class LinkedGraphNotFoundError extends ServiceError {
  constructor() {
    super(EnumStatusCode.ERR_NOT_FOUND, 'The organization has no such graph.');
  }
}

export type SetHubGraphLinkResult = { ok: true } | { ok: false; error: LinkedGraphNotFoundError };

const foreignKeyViolation = '23503';

const isDeletedMeanwhile = (error: unknown) =>
  error instanceof postgres.PostgresError && error.code === foreignKeyViolation;

@traced
export class HubGraphLinkRepository {
  constructor(private db: PostgresJsDatabase<typeof schema>) {}

  public async set(link: HubGraphLink): Promise<SetHubGraphLinkResult> {
    const [graph] = await this.db
      .select({ id: federatedGraphs.id })
      .from(federatedGraphs)
      .innerJoin(targets, eq(targets.id, federatedGraphs.targetId))
      .where(and(eq(federatedGraphs.id, link.federatedGraphId), eq(targets.organizationId, link.organizationId)));
    if (!graph) {
      return { ok: false, error: new LinkedGraphNotFoundError() };
    }

    try {
      await this.db
        .insert(hubGraphLinks)
        .values(link)
        .onConflictDoUpdate({
          target: [hubGraphLinks.organizationId, hubGraphLinks.hubGraphId],
          set: { federatedGraphId: link.federatedGraphId },
        });
      return { ok: true };
    } catch (error) {
      if (isDeletedMeanwhile(error)) {
        return { ok: false, error: new LinkedGraphNotFoundError() };
      }

      throw error;
    }
  }

  public async remove(link: Pick<HubGraphLink, 'organizationId' | 'hubGraphId'>): Promise<void> {
    await this.db
      .delete(hubGraphLinks)
      .where(and(eq(hubGraphLinks.organizationId, link.organizationId), eq(hubGraphLinks.hubGraphId, link.hubGraphId)));
  }
}
