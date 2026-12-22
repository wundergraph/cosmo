import { and, eq, gt, isNull, sql } from 'drizzle-orm';
import { PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import Redlock from 'redlock';
import * as z from 'zod';
import { FastifyBaseLogger } from 'fastify';
import * as schema from '../../db/schema.js';
import { organizationsMembers, promptToQueryAllotments, promptToQueryUsages } from '../../db/schema.js';
import { traced } from '../tracing.js';
import { OrganizationRepository } from './OrganizationRepository.js';

const lockDurationMs = 5000;
const lockRetry = { retryCount: 40, retryDelay: 75, retryJitter: 50 };
export const organizationResetWindowSeconds = 30 * 24 * 60 * 60;

export const allotmentSchema = z.object({
  limit: z.number().int().min(0, 'The limit must be 0 or more requests.'),
  resetWindowSeconds: z.number().int().min(1, 'The reset window must be at least 1 second.'),
});

export type EffectivePromptToQueryAllotment =
  | {
      readonly kind: 'member';
      readonly allotmentId: string;
      readonly limit: number;
      readonly resetWindowSeconds: number;
    }
  | { readonly kind: 'organization'; readonly limit: number | undefined; readonly resetWindowSeconds: number };

export type ReservationInfo = {
  readonly usageId: string;
  readonly allotmentId: string | null;
  readonly windowStartedAt: Date;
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

  async reserveRequest(memberId?: string): Promise<RequestReservationResult> {
    const effectiveLimit = await this.getEffectiveLimit(memberId);
    if (typeof effectiveLimit?.limit !== 'number') {
      // We don't have an applicable limit, this could be because the organization member doesn't have any allotment
      // configured and the organization doesn't have a limit for generation
      return { ok: true };
    }

    if (effectiveLimit.limit <= 0) {
      return {
        ok: false,
        details: 'Prompt to Query is not available to you in this organization.',
      };
    }

    const allotmentId = effectiveLimit.kind === 'member' ? effectiveLimit.allotmentId : null;
    return this.withUsageLock<RequestReservationResult>(allotmentId, async () => {
      const [usage] = await this.db
        .select({
          id: promptToQueryUsages.id,
          windowStartedAt: promptToQueryUsages.windowStartedAt,
          used: promptToQueryUsages.used,
          windowEnded: sql<boolean>`${promptToQueryUsages.windowStartedAt} + make_interval(secs => ${effectiveLimit.resetWindowSeconds}::int) <= now()`,
        })
        .from(promptToQueryUsages)
        .where(this.usageOf(allotmentId));

      if (usage && !usage.windowEnded) {
        if (usage.used >= effectiveLimit.limit!) {
          const resetsAt = new Date(usage.windowStartedAt.getTime() + effectiveLimit.resetWindowSeconds * 1000);
          return {
            ok: false,
            details: `Prompt to Query limit of ${effectiveLimit.limit} requests reached. It resets at ${resetsAt.toISOString()}.`,
          };
        }

        await this.db
          .update(promptToQueryUsages)
          .set({ used: usage.used + 1 })
          .where(eq(promptToQueryUsages.id, usage.id));

        return {
          ok: true,
          reservation: {
            usageId: usage.id,
            allotmentId,
            windowStartedAt: usage.windowStartedAt,
            remaining: effectiveLimit.limit! - usage.used - 1,
          },
        };
      }

      // A window starts at a whole millisecond, so a `Date` holds it exactly and `refundRequest` can match it.
      const windowStartedAt = sql`date_trunc('milliseconds', now())`;
      const [startedWindow] = usage
        ? await this.db
            .update(promptToQueryUsages)
            .set({ windowStartedAt, used: 1 })
            .where(eq(promptToQueryUsages.id, usage.id))
            .returning({ id: promptToQueryUsages.id, windowStartedAt: promptToQueryUsages.windowStartedAt })
        : await this.db
            .insert(promptToQueryUsages)
            .values({ organizationId: this.organizationId, allotmentId, windowStartedAt, used: 1 })
            .returning({ id: promptToQueryUsages.id, windowStartedAt: promptToQueryUsages.windowStartedAt });

      return {
        ok: true,
        reservation: {
          usageId: startedWindow.id,
          allotmentId,
          windowStartedAt: startedWindow.windowStartedAt,
          remaining: effectiveLimit.limit! - 1,
        },
      };
    });
  }

  public async refundRequest(reservation: ReservationInfo): Promise<void> {
    await this.withUsageLock(reservation.allotmentId, () =>
      this.db
        .update(promptToQueryUsages)
        .set({ used: sql`${promptToQueryUsages.used} - 1` })
        .where(
          and(
            eq(promptToQueryUsages.id, reservation.usageId),
            eq(promptToQueryUsages.windowStartedAt, reservation.windowStartedAt),
            gt(promptToQueryUsages.used, 0),
          ),
        ),
    );
  }

  private usageOf(allotmentId: string | null) {
    return and(
      eq(promptToQueryUsages.organizationId, this.organizationId),
      allotmentId ? eq(promptToQueryUsages.allotmentId, allotmentId) : isNull(promptToQueryUsages.allotmentId),
    );
  }

  private withUsageLock<Result>(allotmentId: string | null, fn: () => Promise<Result>): Promise<Result> {
    return this.lockAdapter.using(
      [`controlplane:prompt-to-query-usage:${this.organizationId}:${allotmentId ?? 'organization'}`],
      lockDurationMs,
      lockRetry,
      fn,
    );
  }

  private async getEffectiveLimit(memberId: string | undefined): Promise<EffectivePromptToQueryAllotment> {
    if (memberId) {
      const [allotment] = await this.db
        .select({
          allotmentId: promptToQueryAllotments.id,
          limit: promptToQueryAllotments.limit,
          resetWindowSeconds: promptToQueryAllotments.resetWindowSeconds,
        })
        .from(promptToQueryAllotments)
        .innerJoin(organizationsMembers, eq(organizationsMembers.id, promptToQueryAllotments.organizationMemberId))
        .where(
          and(
            eq(promptToQueryAllotments.organizationId, this.organizationId),
            eq(organizationsMembers.userId, memberId),
          ),
        );

      if (allotment) {
        return { kind: 'member', ...allotment };
      }
    }

    const orgRepo = new OrganizationRepository(this.logger, this.db, this.defaultBillingPlanId);
    const effectiveFeature = await orgRepo.getEffectiveFeature({
      organizationId: this.organizationId,
      featureId: 'prompt-to-query',
    });
    return {
      kind: 'organization',
      limit: effectiveFeature?.limit,
      resetWindowSeconds: organizationResetWindowSeconds,
    };
  }
}
