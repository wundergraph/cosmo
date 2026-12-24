import { createHash } from 'node:crypto';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { subDays } from 'date-fns';
import { and, desc, eq, isNull, lt, or, sql, SQL } from 'drizzle-orm';
import { PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import * as schema from '../../db/schema.js';
import { ServiceError } from '../errors/errors.js';
import { traced } from '../tracing.js';

const { hubGrants, organizationsMembers, users, userSignIns } = schema;

export type NewHubGrant = typeof hubGrants.$inferInsert;

export class HubGrantOwnerNotMemberError extends ServiceError {
  constructor() {
    super(EnumStatusCode.ERROR_NOT_AUTHORIZED, 'The owner of the grant is not a member of the organization.');
  }
}

export class HubGrantSecretTakenError extends ServiceError {
  constructor() {
    super(EnumStatusCode.ERR_ALREADY_EXISTS, 'Another grant already has this secret.');
  }
}

type HubGrant = typeof hubGrants.$inferSelect;

export type HubGrantEnd = 'revoked' | 'expired';

export class HubGrantEndedError extends ServiceError {
  constructor(readonly reason: HubGrantEnd) {
    super(EnumStatusCode.ERR_ALREADY_EXISTS, `The grant with this secret is ${reason}.`);
  }
}

export type CreateHubGrantError = HubGrantOwnerNotMemberError | HubGrantSecretTakenError | HubGrantEndedError;

export type CreateHubGrantResult =
  | { ok: true; grant: HubGrant; isNew: boolean }
  | { ok: false; error: CreateHubGrantError };

export function endOf(grant: HubGrant): HubGrantEnd | undefined {
  if (grant.revokedAt) {
    return 'revoked';
  }

  return grant.expiresAt <= new Date() ? 'expired' : undefined;
}

const daysToKeepEndedWork = 7;

const lastUsedAtPrecision = 60 * 1000;

export function hashHubGrantSecret(secret: string): string {
  return createHash('sha256').update(secret).digest('hex');
}

function selectWithOwner(db: PostgresJsDatabase<typeof schema>) {
  return db
    .select({ grant: hubGrants, owner: { email: users.email, lastSignedInAt: userSignIns.signedInAt } })
    .from(hubGrants)
    .innerJoin(users, eq(users.id, hubGrants.userId))
    .leftJoin(
      userSignIns,
      and(
        eq(userSignIns.userId, hubGrants.userId),
        sql`${userSignIns.idpAlias} is not distinct from ${hubGrants.idpAlias}`,
      ),
    );
}

@traced
export class HubGrantRepository {
  constructor(private db: PostgresJsDatabase<typeof schema>) {}

  public create(grant: NewHubGrant): Promise<CreateHubGrantResult> {
    return this.db.transaction(async (tx) => {
      const [membership] = await tx
        .select({ id: organizationsMembers.id })
        .from(organizationsMembers)
        .where(
          and(
            eq(organizationsMembers.userId, grant.userId),
            eq(organizationsMembers.organizationId, grant.organizationId),
            eq(organizationsMembers.active, true),
          ),
        )
        .for('share')
        .execute();
      if (!membership) {
        return { ok: false, error: new HubGrantOwnerNotMemberError() };
      }

      const [created] = await tx
        .insert(hubGrants)
        .values(grant)
        .onConflictDoNothing({ target: hubGrants.secretHash })
        .returning()
        .execute();

      if (created) {
        return { ok: true, grant: created, isNew: true };
      }

      const [existing] = await tx
        .select()
        .from(hubGrants)
        .where(
          and(
            eq(hubGrants.secretHash, grant.secretHash!),
            eq(hubGrants.userId, grant.userId),
            eq(hubGrants.organizationId, grant.organizationId),
          ),
        )
        .execute();
      if (!existing) {
        return { ok: false, error: new HubGrantSecretTakenError() };
      }

      const end = endOf(existing);
      return end ? { ok: false, error: new HubGrantEndedError(end) } : { ok: true, grant: existing, isNew: false };
    });
  }

  public agentBySecret(secret: string) {
    return this.findOne(and(eq(hubGrants.kind, 'agent'), eq(hubGrants.secretHash, hashHubGrantSecret(secret))));
  }

  public workById(id: string) {
    return this.findOne(and(eq(hubGrants.kind, 'work'), eq(hubGrants.id, id)));
  }

  public byId(id: string) {
    return this.findOne(eq(hubGrants.id, id));
  }

  public agentById(id: string) {
    return this.findOne(and(eq(hubGrants.kind, 'agent'), eq(hubGrants.id, id)));
  }

  public listAgents(input: { organizationId: string; userId?: string }) {
    return selectWithOwner(this.db)
      .where(
        and(
          eq(hubGrants.kind, 'agent'),
          eq(hubGrants.organizationId, input.organizationId),
          input.userId ? eq(hubGrants.userId, input.userId) : undefined,
        ),
      )
      .orderBy(desc(hubGrants.createdAt), desc(hubGrants.id))
      .execute();
  }

  public async revoke(id: string): Promise<boolean> {
    const revoked = await this.db
      .update(hubGrants)
      .set({ revokedAt: new Date() })
      .where(and(eq(hubGrants.id, id), isNull(hubGrants.revokedAt)))
      .returning({ id: hubGrants.id })
      .execute();

    return revoked.length > 0;
  }

  public async revokeAllOf(input: { userId: string; organizationId: string }): Promise<void> {
    await this.db
      .update(hubGrants)
      .set({ revokedAt: new Date() })
      .where(
        and(
          eq(hubGrants.userId, input.userId),
          eq(hubGrants.organizationId, input.organizationId),
          isNull(hubGrants.revokedAt),
        ),
      )
      .execute();
  }

  public async deleteEndedWorkOf(userId: string): Promise<void> {
    const endedBefore = subDays(new Date(), daysToKeepEndedWork);
    await this.db
      .delete(hubGrants)
      .where(
        and(
          eq(hubGrants.kind, 'work'),
          eq(hubGrants.userId, userId),
          or(lt(hubGrants.expiresAt, endedBefore), lt(hubGrants.revokedAt, endedBefore)),
        ),
      )
      .execute();
  }

  public async markUsed(id: string): Promise<void> {
    const now = new Date();
    await this.db
      .update(hubGrants)
      .set({ lastUsedAt: now })
      .where(
        and(
          eq(hubGrants.id, id),
          or(isNull(hubGrants.lastUsedAt), lt(hubGrants.lastUsedAt, new Date(now.getTime() - lastUsedAtPrecision))),
        ),
      )
      .execute();
  }

  private async findOne(where: SQL | undefined) {
    const [found] = await selectWithOwner(this.db).where(where).limit(1).execute();
    return found;
  }
}

export type HubGrantWithOwner = NonNullable<Awaited<ReturnType<HubGrantRepository['workById']>>>;
