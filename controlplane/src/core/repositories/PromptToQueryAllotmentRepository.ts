import { and, asc, eq, gt, isNull, like, sql, SQLWrapper } from 'drizzle-orm';
import { PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import Redlock from 'redlock';
import * as z from 'zod';
import { FastifyBaseLogger } from 'fastify';
import * as schema from '../../db/schema.js';
import { organizationsMembers, promptToQueryAllotments, promptToQueryUsages, users } from '../../db/schema.js';
import { traced } from '../tracing.js';
import { OrganizationRepository } from './OrganizationRepository.js';

const lockDurationMs = 5000;
const lockRetry = { retryCount: 40, retryDelay: 75, retryJitter: 50 };
export const organizationResetWindowSeconds = 30 * 24 * 60 * 60;

export const allotmentSchema = z.object({
  limit: z.number().int().min(0, 'The limit must be 0 or more requests.'),
  resetWindowSeconds: z.number().int().min(1, 'The reset window must be at least 1 second.'),
});

/** A limit that a request counts toward. */
type RequestLimit = {
  /** `null` for the organization's limit. */
  readonly allotmentId: string | null;
  readonly limit: number;
  readonly resetWindowSeconds: number;
};

type CurrentUsage = {
  readonly id: string;
  readonly used: number;
  readonly windowStartedAt: Date;
  readonly windowEnded: boolean;
};

export type WindowUsage = {
  /** The requests used in the current window. */
  readonly used: number;
  /** When the current window ends. `undefined` when no window is running, since the next request starts one. */
  readonly resetsAt: Date | undefined;
};

export type MemberAllotment = {
  readonly userId: string;
  readonly email: string;
  readonly active: boolean;
  /** `undefined` when the member shares the organization's limit. */
  readonly allotment: ({ readonly limit: number; readonly resetWindowSeconds: number } & WindowUsage) | undefined;
};

export type ReservationInfo = {
  /** The usage of every limit the request was counted toward, each with the window it was counted in. */
  readonly usages: readonly { readonly usageId: string; readonly windowStartedAt: Date }[];
  /** The requests left before the first of those limits is reached. */
  readonly remaining: number;
};

export type RequestReservationResult =
  | { readonly ok: true; readonly reservation?: ReservationInfo }
  | { readonly ok: false; readonly details: string };

@traced
export class PromptToQueryAllotmentRepository {
  constructor(
    private logger: FastifyBaseLogger,
    private db: PostgresJsDatabase<typeof schema>,
    private organizationId: string,
    private lockAdapter: Redlock,
    private defaultBillingPlanId: string | undefined,
  ) {}

  async upsertMemberAllotment(input: { organizationMemberId: string; limit: number; resetWindowSeconds: number }) {
    const [row] = await this.db
      .insert(schema.promptToQueryAllotments)
      .values({
        organizationId: this.organizationId,
        organizationMemberId: input.organizationMemberId,
        limit: input.limit,
        resetWindowSeconds: input.resetWindowSeconds,
      })
      .onConflictDoUpdate({
        target: schema.promptToQueryAllotments.organizationMemberId,
        set: {
          limit: input.limit,
          resetWindowSeconds: input.resetWindowSeconds,
          updatedAt: sql`now()`,
        },
      })
      .returning({
        id: schema.promptToQueryAllotments.id,
        createdAt: schema.promptToQueryAllotments.createdAt,
        updatedAt: schema.promptToQueryAllotments.updatedAt,
      });

    return {
      id: row.id,
      created: !row.updatedAt,
    };
  }

  async deleteMemberAllotment(memberId: string) {
    const affectedRows = await this.db
      .delete(schema.promptToQueryAllotments)
      .where(
        and(
          eq(schema.promptToQueryAllotments.organizationId, this.organizationId),
          eq(schema.promptToQueryAllotments.organizationMemberId, memberId),
        ),
      )
      .execute();

    return affectedRows.count > 0;
  }

  /** Lists every organization member, including the ones without an allotment, oldest member first. */
  async listMemberAllotments(input: { offset: number; limit: number; search?: string }): Promise<MemberAllotment[]> {
    const members = await this.db
      .select({
        userId: users.id,
        email: users.email,
        active: organizationsMembers.active,
        limit: promptToQueryAllotments.limit,
        resetWindowSeconds: promptToQueryAllotments.resetWindowSeconds,
        used: promptToQueryUsages.used,
        windowStartedAt: promptToQueryUsages.windowStartedAt,
        windowEnded: this.windowEnded(promptToQueryAllotments.resetWindowSeconds),
      })
      .from(organizationsMembers)
      .innerJoin(users, eq(users.id, organizationsMembers.userId))
      .leftJoin(promptToQueryAllotments, eq(promptToQueryAllotments.organizationMemberId, organizationsMembers.id))
      .leftJoin(promptToQueryUsages, eq(promptToQueryUsages.allotmentId, promptToQueryAllotments.id))
      .where(
        and(
          eq(organizationsMembers.organizationId, this.organizationId),
          input.search ? like(users.email, `%${input.search}%`) : undefined,
        ),
      )
      .orderBy(asc(organizationsMembers.createdAt), asc(organizationsMembers.id))
      .offset(input.offset)
      .limit(input.limit);

    return members.map(({ userId, email, active, limit, resetWindowSeconds, used, windowStartedAt, windowEnded }) => ({
      userId,
      email,
      active,
      allotment:
        limit === null || resetWindowSeconds === null
          ? undefined
          : {
              limit,
              resetWindowSeconds,
              ...this.windowUsage(
                used === null || windowStartedAt === null ? undefined : { used, windowStartedAt, windowEnded },
                resetWindowSeconds,
              ),
            },
    }));
  }

  /** The requests used of the organization's limit, which the requests of every member and router count toward. */
  async getOrganizationUsage(): Promise<WindowUsage> {
    const [usage] = await this.db
      .select({
        used: promptToQueryUsages.used,
        windowStartedAt: promptToQueryUsages.windowStartedAt,
        windowEnded: this.windowEnded(sql`${organizationResetWindowSeconds}`),
      })
      .from(promptToQueryUsages)
      .where(this.usageOf(null));

    return this.windowUsage(usage, organizationResetWindowSeconds);
  }

  /**
   * Counts a request toward the organization's limit and, when the member has an allotment, toward that allotment too.
   * The request is refused, and counted toward neither, when either limit has no requests left.
   */
  async reserveRequest(userId?: string): Promise<RequestReservationResult> {
    const limits = await this.getRequestLimits(userId);
    if (limits.length === 0) {
      // We don't have an applicable limit, this could be because the organization member doesn't have any allotment
      // configured and the organization doesn't have a limit for generation
      return { ok: true };
    }

    if (limits.some(({ limit }) => limit <= 0)) {
      return {
        ok: false,
        details: 'Prompt to Query is not available to you in this organization.',
      };
    }

    return this.withUsageTransaction<RequestReservationResult>(async (tx) => {
      const currentUsages: { requestLimit: RequestLimit; usage: CurrentUsage | undefined }[] = [];
      for (const requestLimit of limits) {
        currentUsages.push({ requestLimit, usage: await this.getUsage(tx, requestLimit) });
      }

      // When both limits are reached, the one that resets last decides when the next request is allowed.
      const [reachedLimit] = currentUsages
        .flatMap(({ requestLimit, usage }) =>
          usage && !usage.windowEnded && usage.used >= requestLimit.limit
            ? [
                {
                  limit: requestLimit.limit,
                  resetsAt: new Date(usage.windowStartedAt.getTime() + requestLimit.resetWindowSeconds * 1000),
                },
              ]
            : [],
        )
        .sort((a, b) => b.resetsAt.getTime() - a.resetsAt.getTime());
      if (reachedLimit) {
        return {
          ok: false,
          details: `Prompt to Query limit of ${reachedLimit.limit} requests reached. It resets at ${reachedLimit.resetsAt.toISOString()}.`,
        };
      }

      const usages: { usageId: string; windowStartedAt: Date }[] = [];
      let remaining = Number.POSITIVE_INFINITY;
      for (const { requestLimit, usage } of currentUsages) {
        const { used, ...reservedUsage } = await this.countRequest(tx, requestLimit.allotmentId, usage);
        usages.push(reservedUsage);
        remaining = Math.min(remaining, requestLimit.limit - used);
      }

      return { ok: true, reservation: { usages, remaining } };
    });
  }

  /** Gives the request back to every limit it was counted toward, except those whose window has ended since. */
  public async refundRequest(reservation: ReservationInfo): Promise<void> {
    await this.withUsageTransaction(async (tx) => {
      for (const { usageId, windowStartedAt } of reservation.usages) {
        await tx
          .update(promptToQueryUsages)
          .set({ used: sql`${promptToQueryUsages.used} - 1` })
          .where(
            and(
              eq(promptToQueryUsages.id, usageId),
              eq(promptToQueryUsages.windowStartedAt, windowStartedAt),
              gt(promptToQueryUsages.used, 0),
            ),
          );
      }
    });
  }

  private async getUsage(
    tx: PostgresJsDatabase<typeof schema>,
    { allotmentId, resetWindowSeconds }: RequestLimit,
  ): Promise<CurrentUsage | undefined> {
    const [usage] = await tx
      .select({
        id: promptToQueryUsages.id,
        used: promptToQueryUsages.used,
        windowStartedAt: promptToQueryUsages.windowStartedAt,
        windowEnded: this.windowEnded(sql`${resetWindowSeconds}`),
      })
      .from(promptToQueryUsages)
      .where(this.usageOf(allotmentId));

    return usage;
  }

  private windowEnded(resetWindowSeconds: SQLWrapper) {
    return sql<boolean>`${promptToQueryUsages.windowStartedAt} + make_interval(secs => ${resetWindowSeconds}::int) <= now()`;
  }

  private windowUsage(
    usage: { used: number; windowStartedAt: Date; windowEnded: boolean } | undefined,
    resetWindowSeconds: number,
  ): WindowUsage {
    if (!usage || usage.windowEnded) {
      return { used: 0, resetsAt: undefined };
    }

    return { used: usage.used, resetsAt: new Date(usage.windowStartedAt.getTime() + resetWindowSeconds * 1000) };
  }

  private usageOf(allotmentId: string | null) {
    return and(
      eq(promptToQueryUsages.organizationId, this.organizationId),
      allotmentId ? eq(promptToQueryUsages.allotmentId, allotmentId) : isNull(promptToQueryUsages.allotmentId),
    );
  }

  /** Counts one request in the current window, or starts a new window when there is none or it has ended. */
  private async countRequest(
    tx: PostgresJsDatabase<typeof schema>,
    allotmentId: string | null,
    usage: CurrentUsage | undefined,
  ) {
    const countedUsage = {
      usageId: promptToQueryUsages.id,
      windowStartedAt: promptToQueryUsages.windowStartedAt,
      used: promptToQueryUsages.used,
    };

    // A window starts at a whole millisecond, so a `Date` holds it exactly and `refundRequest` can match it.
    const newWindow = { windowStartedAt: sql`date_trunc('milliseconds', now())`, used: 1 };
    const [counted] = usage
      ? await tx
          .update(promptToQueryUsages)
          .set(usage.windowEnded ? newWindow : { used: usage.used + 1 })
          .where(eq(promptToQueryUsages.id, usage.id))
          .returning(countedUsage)
      : await tx
          .insert(promptToQueryUsages)
          .values({ organizationId: this.organizationId, allotmentId, ...newWindow })
          .returning(countedUsage);

    return counted;
  }

  /**
   * Runs `fn` in a transaction that commits before the lock is released. Requests of all members count toward the
   * organization's limit, so there is a single lock for the organization.
   *
   * The Redis lock can be lost while the transaction runs, so the transaction also takes a database lock. It covers the
   * first request too, which has no usage row to lock yet.
   *
   * Once the transaction has committed, its result is returned even when the lock cannot be released. The lock then
   * expires on its own.
   */
  private async withUsageTransaction<Result>(
    fn: (tx: PostgresJsDatabase<typeof schema>) => Promise<Result>,
  ): Promise<Result> {
    const lockKey = `controlplane:prompt-to-query-usage:${this.organizationId}`;
    const transaction: { committed?: { result: Result } } = {};
    try {
      await this.lockAdapter.using([lockKey], lockDurationMs, lockRetry, async () => {
        const result = await this.db.transaction(async (tx) => {
          await tx.execute(sql`select pg_advisory_xact_lock(hashtext(${lockKey}))`);
          return fn(tx);
        });
        transaction.committed = { result };
      });
    } catch (e) {
      if (!transaction.committed) {
        throw e;
      }

      this.logger.warn(
        { err: e, organizationId: this.organizationId },
        'Failed to release the Prompt to Query usage lock after the transaction committed',
      );
    }

    return transaction.committed!.result;
  }

  /** The organization's limit, when it has one, and the allotment of the member, when they have one. */
  private async getRequestLimits(userId: string | undefined): Promise<RequestLimit[]> {
    const limits: RequestLimit[] = [];

    const orgRepo = new OrganizationRepository(this.logger, this.db, this.defaultBillingPlanId);
    const { limit } = await orgRepo.getEffectiveFeature({
      organizationId: this.organizationId,
      featureId: 'prompt-to-query',
    });
    if (typeof limit === 'number') {
      limits.push({ allotmentId: null, limit, resetWindowSeconds: organizationResetWindowSeconds });
    }

    if (userId) {
      const memberAllotments = await this.db
        .select({
          allotmentId: promptToQueryAllotments.id,
          limit: promptToQueryAllotments.limit,
          resetWindowSeconds: promptToQueryAllotments.resetWindowSeconds,
        })
        .from(promptToQueryAllotments)
        .innerJoin(organizationsMembers, eq(organizationsMembers.id, promptToQueryAllotments.organizationMemberId))
        .where(
          and(eq(promptToQueryAllotments.organizationId, this.organizationId), eq(organizationsMembers.userId, userId)),
        );
      limits.push(...memberAllotments);
    }

    return limits;
  }
}
