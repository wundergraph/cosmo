import { addHours, clamp, subHours } from 'date-fns';
import { PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import { and, desc, eq, gt, inArray, isNotNull, isNull, lt, or, sql } from 'drizzle-orm';
import { unionAll } from 'drizzle-orm/pg-core';
import * as schema from '../../db/schema.js';
import {
  AuditableType,
  AuditActorType,
  AuditLogAction,
  AuditLogFullAction,
  AuditTargetType,
  HubAuditLogAction,
} from '../../db/models.js';
import type { AuthContext } from '../../types/index.js';
import { traced } from '../tracing.js';

export type AddAuditLogInput = {
  organizationId: string;
  organizationSlug: string;
  // Empty string means the actor is the system.
  actorId?: string;
  auditAction: AuditLogFullAction;
  action: AuditLogAction;
  actorDisplayName: 'cosmo-bot' | string;
  actorType: AuditActorType;
  apiKeyName?: string;
  targetId?: string;
  targetType?: AuditTargetType;
  targetDisplayName?: string;
  auditableType?: AuditableType;
  auditableDisplayName: string;
  targetNamespaceId?: string;
  targetNamespaceDisplayName?: string;
  agentName?: string;
};

export const MAX_HUB_AUDIT_LOG_ENTRIES = 100;

// An entry of Hub that arrives later than this gets the time that lies this long before its arrival. The search for
// entries by the time of the action relies on it: it reads what arrived from the start of the range to this long after
// its end, through the index on created_at.
const MAX_HOURS_LATE = 30 * 24;

export type HubAuditLogEntry = {
  id: string;
  organizationId: string;
  occurredAt: Date;
  auditAction: string;
  actorId?: string;
  actorDisplayName: string;
  agentName?: string;
  auditableType?: string;
  auditableDisplayName?: string;
  targetId?: string;
  targetType?: string;
  targetDisplayName?: string;
  targetNamespaceId?: string;
  targetNamespaceDisplayName?: string;
};

export type HubAuditLogRefusal =
  | 'invalid_entry'
  | 'id_has_other_content'
  | 'action_not_from_hub'
  | 'organization_not_found';

export type HubAuditLogResult =
  | { id: string; status: 'stored' }
  | { id: string; status: 'already_stored' }
  | { id: string; status: 'refused'; reason: HubAuditLogRefusal };

type AuditLogRow = typeof schema.auditLogs.$inferSelect;

type AuditLogRange = { organizationId: string; startDate: string; endDate: string; hasHub?: boolean };

type AuditLogFilter = AuditLogRange & { actorId?: string; agentName?: string };

const pageColumns = {
  id: schema.auditLogs.id,
  organizationId: schema.auditLogs.organizationId,
  actorId: schema.auditLogs.actorId,
  targetId: schema.auditLogs.targetId,
  targetDisplayName: schema.auditLogs.targetDisplayName,
  targetType: schema.auditLogs.targetType,
  action: schema.auditLogs.action,

  auditAction: schema.auditLogs.auditAction,
  auditableType: schema.auditLogs.auditableType,
  auditableDisplayName: schema.auditLogs.auditableDisplayName,

  actorDisplayName: schema.auditLogs.actorDisplayName,
  actorType: schema.auditLogs.actorType,
  createdAt: schema.auditLogs.createdAt,

  apiKeyName: schema.auditLogs.apiKeyName,

  targetNamespaceDisplayName: schema.auditLogs.targetNamespaceDisplayName,
  targetNamespaceId: schema.auditLogs.targetNamespaceId,

  agentName: schema.auditLogs.agentName,
  occurredAt: schema.auditLogs.occurredAt,
};

function isHubAction(auditAction: string): auditAction is HubAuditLogAction {
  return /^hub(?:\.[^.]+){2}$/.test(auditAction);
}

/**
 * The actor type to record for a request. WunderGraph staff acting through staff access are recorded as `staff` so an
 * organization can tell their changes apart from its own members'.
 */
export function auditActorType(authContext: Pick<AuthContext, 'auth' | 'isActingAsStaff'>): AuditActorType {
  if (authContext.auth === 'api_key') {
    return 'api_key';
  }

  if (authContext.auth === 'hub_service') {
    return 'system';
  }

  return authContext.isActingAsStaff ? 'staff' : 'user';
}

/**
 * Repository for audit log related operations.
 */
@traced
export class AuditLogRepository {
  constructor(private db: PostgresJsDatabase<typeof schema>) {}

  /**
   * Add a new audit log entry.
   * Schema: {Actor} do {Action} on {Target *Optional*} + {With Auditable information}
   */
  public addAuditLog(...inputs: AddAuditLogInput[]) {
    return this.db
      .insert(schema.auditLogs)
      .values(
        inputs.map((input) => ({
          organizationId: input.organizationId,
          organizationSlug: input.organizationSlug,
          actorId: input.actorId || undefined,
          targetId: input.targetId,
          targetType: input.targetType,
          targetDisplayName: input.targetDisplayName,
          action: input.action,
          auditableType: input.auditableType,
          auditableDisplayName: input.auditableDisplayName,
          auditAction: input.auditAction,
          actorDisplayName: input.actorDisplayName,
          actorType: input.actorType,
          apiKeyName: input.apiKeyName,
          targetNamespaceId: input.targetNamespaceId,
          targetNamespaceDisplayName: input.targetNamespaceDisplayName,
          agentName: input.agentName,
        })),
      )
      .execute();
  }

  // created_at stays the time of arrival, because the stream to Splunk never sends an entry that lies behind its cursor.
  public addHubEntries(entries: HubAuditLogEntry[]): Promise<HubAuditLogResult[]> {
    return this.db.transaction(async (tx) => {
      const organizationIds = [...new Set(entries.map((entry) => entry.organizationId))];
      const organizations = await tx
        .select({ id: schema.organizations.id, slug: schema.organizations.slug })
        .from(schema.organizations)
        .where(inArray(schema.organizations.id, organizationIds))
        .orderBy(schema.organizations.id)
        .for('key share')
        .execute();
      const slugs = new Map(organizations.map((organization) => [organization.id, organization.slug]));

      const rows: (typeof schema.auditLogs.$inferInsert & { id: string })[] = [];
      const refusals = new Map<HubAuditLogEntry, HubAuditLogRefusal>();

      for (const entry of entries) {
        const organizationSlug = slugs.get(entry.organizationId);

        if (!isHubAction(entry.auditAction)) {
          refusals.set(entry, 'action_not_from_hub');
        } else if (organizationSlug === undefined) {
          refusals.set(entry, 'organization_not_found');
        } else {
          rows.push({
            ...entry,
            auditAction: entry.auditAction,
            action: entry.auditAction.slice(entry.auditAction.lastIndexOf('.') + 1),
            actorType: entry.actorId ? 'user' : 'system',
            organizationSlug,
            source: 'hub',
          });
        }
      }

      const inserted =
        rows.length > 0
          ? await tx
              .insert(schema.auditLogs)
              .values(
                rows.map((row) => ({
                  ...row,
                  occurredAt: sql`greatest(least(${row.occurredAt?.toISOString()}::timestamptz, now()), now() - make_interval(hours => ${MAX_HOURS_LATE}))`,
                })),
              )
              .onConflictDoNothing({ target: schema.auditLogs.id })
              .returning({ id: schema.auditLogs.id })
              .execute()
          : [];
      const newIds = new Set(inserted.map((row) => row.id));

      const stored =
        rows.length > newIds.size
          ? await tx
              .select()
              .from(schema.auditLogs)
              .where(
                inArray(
                  schema.auditLogs.id,
                  rows.map((row) => row.id),
                ),
              )
              .execute()
          : [];
      const storedById = new Map(stored.map((row) => [row.id, row]));

      return entries.map((entry): HubAuditLogResult => {
        const { id } = entry;
        const refusal = refusals.get(entry);
        if (refusal) {
          return { id, status: 'refused', reason: refusal };
        }

        if (newIds.delete(id)) {
          return { id, status: 'stored' };
        }

        return hasSameContent(entry, storedById.get(id))
          ? { id, status: 'already_stored' }
          : { id, status: 'refused', reason: 'id_has_other_content' };
      });
    });
  }

  public getAuditLogs(input: AuditLogFilter & { limit: number; offset: number }) {
    if (input.hasHub) {
      return this.getMergedAuditLogs(input);
    }

    const query = this.db
      .select(pageColumns)
      .from(schema.auditLogs)
      .where(arrivedIn(input))
      .orderBy(desc(schema.auditLogs.createdAt));

    if (input.limit) {
      query.limit(input.limit);
    }

    if (input.offset) {
      query.offset(input.offset);
    }

    return query.execute();
  }

  private getMergedAuditLogs(input: AuditLogFilter & { limit: number; offset: number }) {
    const { id, createdAt, occurredAt } = schema.auditLogs;
    const last = input.offset + input.limit;

    const ofCosmo = this.db
      .select({ id, time: sql`${createdAt}`.as('time') })
      .from(schema.auditLogs)
      .where(and(arrivedIn(input), isNull(occurredAt)))
      .orderBy(desc(createdAt), desc(id))
      .limit(last);
    const ofHub = this.db
      .select({ id, time: sql`${occurredAt}`.as('time') })
      .from(schema.auditLogs)
      .where(happenedIn(input))
      .orderBy(desc(occurredAt), desc(id))
      .limit(last);
    const page = unionAll(ofCosmo, ofHub)
      .orderBy(sql`"time" desc`, sql`"id" desc`)
      .limit(input.limit)
      .offset(input.offset)
      .as('page');

    return this.db
      .select(pageColumns)
      .from(page)
      .innerJoin(schema.auditLogs, eq(id, page.id))
      .orderBy(desc(page.time), desc(page.id))
      .execute();
  }

  public async getAuditLogsCount(input: AuditLogFilter): Promise<number> {
    const { auditLogs } = schema;
    if (!input.hasHub) {
      return this.db.$count(auditLogs, arrivedIn(input));
    }

    const [ofCosmo, ofHub] = await Promise.all([
      this.db.$count(auditLogs, and(arrivedIn(input), isNull(auditLogs.occurredAt))),
      this.db.$count(auditLogs, happenedIn(input)),
    ]);
    return ofCosmo + ofHub;
  }

  public async getFilterOptions(input: AuditLogRange) {
    const { auditLogs } = schema;
    const inRange = input.hasHub
      ? or(and(arrivedIn(input), isNull(auditLogs.occurredAt)), happenedIn(input))
      : arrivedIn(input);

    const people = await this.db
      .selectDistinctOn([auditLogs.actorId], { id: auditLogs.actorId, name: auditLogs.actorDisplayName })
      .from(auditLogs)
      .where(and(inRange, isNotNull(auditLogs.actorId)))
      .orderBy(auditLogs.actorId, desc(auditLogs.createdAt))
      .execute();
    const agents = await this.db
      .selectDistinct({ name: auditLogs.agentName })
      .from(auditLogs)
      .where(and(inRange, isNotNull(auditLogs.agentName)))
      .execute();

    return {
      people: people
        .map((person) => ({ id: person.id ?? '', name: person.name ?? '' }))
        .sort((a, b) => a.name.localeCompare(b.name)),
      agentNames: agents.map((agent) => agent.name ?? '').sort((a, b) => a.localeCompare(b)),
    };
  }

  public deleteOrganizationLogs(input: { organizationId: string }) {
    return this.db.delete(schema.auditLogs).where(eq(schema.auditLogs.organizationId, input.organizationId)).execute();
  }
}

const matchesFilter = (filter: AuditLogFilter) =>
  and(
    eq(schema.auditLogs.organizationId, filter.organizationId),
    filter.actorId ? eq(schema.auditLogs.actorId, filter.actorId) : undefined,
    filter.agentName ? eq(schema.auditLogs.agentName, filter.agentName) : undefined,
  );

const arrivedIn = (filter: AuditLogFilter) =>
  and(
    matchesFilter(filter),
    gt(schema.auditLogs.createdAt, new Date(filter.startDate)),
    lt(schema.auditLogs.createdAt, new Date(filter.endDate)),
  );

const happenedIn = (filter: AuditLogFilter) =>
  and(
    matchesFilter(filter),
    gt(schema.auditLogs.createdAt, new Date(filter.startDate)),
    lt(schema.auditLogs.createdAt, addHours(new Date(filter.endDate), MAX_HOURS_LATE)),
    gt(schema.auditLogs.occurredAt, new Date(filter.startDate)),
    lt(schema.auditLogs.occurredAt, new Date(filter.endDate)),
  );

const storedTimeOf = (entry: HubAuditLogEntry, arrivedAt: Date) =>
  clamp(entry.occurredAt, { start: subHours(arrivedAt, MAX_HOURS_LATE), end: arrivedAt });

function hasSameContent(entry: HubAuditLogEntry, row: AuditLogRow | undefined) {
  return (
    row !== undefined &&
    row.organizationId === entry.organizationId &&
    row.occurredAt?.getTime() === storedTimeOf(entry, row.createdAt).getTime() &&
    row.auditAction === entry.auditAction &&
    row.actorId === (entry.actorId ?? null) &&
    row.actorDisplayName === entry.actorDisplayName &&
    row.agentName === (entry.agentName ?? null) &&
    row.auditableType === (entry.auditableType ?? null) &&
    row.auditableDisplayName === (entry.auditableDisplayName ?? null) &&
    row.targetId === (entry.targetId ?? null) &&
    row.targetType === (entry.targetType ?? null) &&
    row.targetDisplayName === (entry.targetDisplayName ?? null) &&
    row.targetNamespaceId === (entry.targetNamespaceId ?? null) &&
    row.targetNamespaceDisplayName === (entry.targetNamespaceDisplayName ?? null)
  );
}
