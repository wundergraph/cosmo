import { randomUUID } from 'node:crypto';
import { and, eq, isNull, sql } from 'drizzle-orm';
import { drizzle, PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import { Redis } from 'ioredis';
import { pino } from 'pino';
import postgres from 'postgres';
import Redlock from 'redlock';
import { afterAll, beforeAll, describe, expect, test, vi } from 'vitest';
import { RunMigration } from '../src/core/migrate.js';
import {
  organizationResetWindowSeconds,
  PromptToQueryAllotmentRepository,
  RequestReservationResult,
} from '../src/core/repositories/PromptToQueryAllotmentRepository.js';
import { afterAllSetup, beforeAllSetup, genID } from '../src/core/test-util.js';
import * as schema from '../src/db/schema.js';

async function reserveRequests(repo: PromptToQueryAllotmentRepository, userId: string | undefined, count: number) {
  const results: RequestReservationResult[] = [];
  for (let i = 0; i < count; i++) {
    results.push(await repo.reserveRequest(userId));
  }
  return results;
}

/** The requests left after a reservation, `undefined` when no limit applies, or `false` when it was refused. */
function remainingAfter(result: RequestReservationResult) {
  return result.ok ? result.reservation?.remaining : false;
}

/** Stands in for `Redlock.using`: runs the routine, its last argument, without taking a lock. */
function runWithoutLock(...args: unknown[]) {
  return (args.at(-1) as () => Promise<unknown>)();
}

describe('PromptToQueryAllotmentRepository', () => {
  const logger = pino({ level: 'silent' });
  let dbname = '';
  let queryConnection: postgres.Sql;
  let db: PostgresJsDatabase<typeof schema>;
  let redis: Redis;
  let lockAdapter: Redlock;

  beforeAll(async () => {
    dbname = await beforeAllSetup();
    const url = `postgresql://postgres:changeme@localhost:5432/${dbname}`;
    await RunMigration(url);
    queryConnection = postgres(url);
    db = drizzle(queryConnection, { schema: { ...schema } });
    redis = new Redis({ host: 'localhost', port: 6379 });
    lockAdapter = new Redlock([redis]);
  });

  afterAll(async () => {
    redis.disconnect();
    await queryConnection.end();
    await afterAllSetup(dbname);
  });

  function repositoryFor(organizationId: string, defaultBillingPlanId?: string) {
    return new PromptToQueryAllotmentRepository(logger, db, organizationId, lockAdapter, defaultBillingPlanId);
  }

  /** A repository whose Redis lock never excludes other requests, as when the lock is lost during a transaction. */
  function repositoryWithoutRedisLock(organizationId: string) {
    const lostLockAdapter = Object.assign(new Redlock([redis]), { using: runWithoutLock }) as Redlock;
    return new PromptToQueryAllotmentRepository(logger, db, organizationId, lostLockAdapter, undefined);
  }

  async function createPlan(promptToQueryLimit: number) {
    const [plan] = await db
      .insert(schema.billingPlans)
      .values({
        id: genID('plan'),
        name: 'Plan',
        price: 0,
        features: [{ id: 'prompt-to-query', limit: promptToQueryLimit }],
      })
      .returning({ id: schema.billingPlans.id });
    return plan.id;
  }

  /** An organization whose `prompt-to-query` feature has this limit; without one, the feature sets no limit. */
  async function createOrganization(featureLimit?: number) {
    const slug = genID('org').toLowerCase();
    const [organization] = await db
      .insert(schema.organizations)
      .values({ name: slug, slug })
      .returning({ id: schema.organizations.id });

    if (featureLimit !== undefined) {
      await db
        .insert(schema.organizationFeatures)
        .values({ organizationId: organization.id, feature: 'prompt-to-query', enabled: true, limit: featureLimit });
    }

    return organization.id;
  }

  async function createMember(organizationId: string) {
    const [user] = await db
      .insert(schema.users)
      .values({ id: randomUUID(), email: `${genID('user')}@example.com` })
      .returning({ id: schema.users.id });
    const [member] = await db
      .insert(schema.organizationsMembers)
      .values({ userId: user.id, organizationId })
      .returning({ id: schema.organizationsMembers.id });
    return { userId: user.id, memberId: member.id };
  }

  async function createMemberAllotment(input: {
    organizationId: string;
    organizationMemberId: string;
    limit: number;
    resetWindowSeconds?: number;
  }) {
    const [allotment] = await db
      .insert(schema.promptToQueryAllotments)
      .values({ resetWindowSeconds: 3600, ...input })
      .returning({ id: schema.promptToQueryAllotments.id });
    return allotment.id;
  }

  async function organizationUsageOf(organizationId: string) {
    const [usage] = await db
      .select()
      .from(schema.promptToQueryUsages)
      .where(
        and(
          eq(schema.promptToQueryUsages.organizationId, organizationId),
          isNull(schema.promptToQueryUsages.allotmentId),
        ),
      );
    return usage;
  }

  async function allotmentUsageOf(allotmentId: string) {
    const [usage] = await db
      .select()
      .from(schema.promptToQueryUsages)
      .where(eq(schema.promptToQueryUsages.allotmentId, allotmentId));
    return usage;
  }

  function memberAllotmentsOf(memberId: string) {
    return db
      .select({
        limit: schema.promptToQueryAllotments.limit,
        resetWindowSeconds: schema.promptToQueryAllotments.resetWindowSeconds,
      })
      .from(schema.promptToQueryAllotments)
      .where(eq(schema.promptToQueryAllotments.organizationMemberId, memberId));
  }

  async function endOrganizationWindow(organizationId: string) {
    await db
      .update(schema.promptToQueryUsages)
      .set({ windowStartedAt: sql`date_trunc('milliseconds', now()) - interval '31 days'` })
      .where(
        and(
          eq(schema.promptToQueryUsages.organizationId, organizationId),
          isNull(schema.promptToQueryUsages.allotmentId),
        ),
      );
  }

  test('A request is allowed without a reservation when the feature sets no limit and the member has no allotment', async () => {
    const organizationId = await createOrganization();
    const { userId } = await createMember(organizationId);
    const repo = repositoryFor(organizationId);

    expect(await repo.reserveRequest(userId)).toEqual({ ok: true });
    expect(await repo.reserveRequest(undefined)).toEqual({ ok: true });
    expect(await organizationUsageOf(organizationId)).toBeUndefined();
  });

  test('A router request is refused once the feature limit has no requests left in its 30-day window', async () => {
    const organizationId = await createOrganization(2);
    const repo = repositoryFor(organizationId);

    const results = await reserveRequests(repo, undefined, 3);

    expect(results.map((result) => remainingAfter(result))).toEqual([1, 0, false]);
    const usage = await organizationUsageOf(organizationId);
    const resetsAt = new Date(usage.windowStartedAt.getTime() + organizationResetWindowSeconds * 1000);
    expect(results[2]).toEqual({
      ok: false,
      details: `Prompt to Query limit of 2 requests reached. It resets at ${resetsAt.toISOString()}.`,
    });
  });

  test('An organization without a plan of its own is limited by the prompt-to-query limit of the default plan', async () => {
    const defaultPlanId = await createPlan(1);
    const organizationId = await createOrganization();
    const repo = repositoryFor(organizationId, defaultPlanId);

    const results = await reserveRequests(repo, undefined, 2);

    expect(results.map((result) => remainingAfter(result))).toEqual([0, false]);
    expect((await organizationUsageOf(organizationId)).used).toBe(1);
  });

  test('A feature limit of 0 refuses every request without recording usage', async () => {
    const organizationId = await createOrganization(0);
    const { userId } = await createMember(organizationId);
    const repo = repositoryFor(organizationId);

    expect(await repo.reserveRequest(userId)).toEqual({
      ok: false,
      details: 'Prompt to Query is not available to you in this organization.',
    });
    expect(await organizationUsageOf(organizationId)).toBeUndefined();
  });

  test('A member without an allotment shares the feature limit with routers', async () => {
    const organizationId = await createOrganization(2);
    const { userId } = await createMember(organizationId);
    const repo = repositoryFor(organizationId);

    await repo.reserveRequest(undefined);
    const results = await reserveRequests(repo, userId, 2);

    expect(results.map((result) => remainingAfter(result))).toEqual([0, false]);
  });

  test('A member with requests left in their allotment is refused once other members have used up the feature limit', async () => {
    const organizationId = await createOrganization(100);
    const repo = repositoryFor(organizationId);
    const members: { userId: string; allotmentId: string }[] = [];
    for (let i = 0; i < 3; i++) {
      const { userId, memberId } = await createMember(organizationId);
      const allotmentId = await createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 50 });
      members.push({ userId, allotmentId });
    }
    const [firstMember, secondMember, thirdMember] = members;

    const results = [
      ...(await reserveRequests(repo, firstMember.userId, 50)),
      ...(await reserveRequests(repo, secondMember.userId, 50)),
    ];
    expect(results.every((result) => result.ok)).toBe(true);

    const usage = await organizationUsageOf(organizationId);
    const resetsAt = new Date(usage.windowStartedAt.getTime() + organizationResetWindowSeconds * 1000);
    expect(usage.used).toBe(100);
    expect(await repo.reserveRequest(thirdMember.userId)).toEqual({
      ok: false,
      details: `Prompt to Query limit of 100 requests reached. It resets at ${resetsAt.toISOString()}.`,
    });
    expect(await allotmentUsageOf(thirdMember.allotmentId)).toBeUndefined();
    expect(remainingAfter(await repo.reserveRequest(undefined))).toBe(false);
  });

  test('A request refused by the member allotment is not counted toward the feature limit', async () => {
    const organizationId = await createOrganization(5);
    const { userId, memberId } = await createMember(organizationId);
    await createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 2 });
    const repo = repositoryFor(organizationId);

    const results = await reserveRequests(repo, userId, 3);

    expect(results.map((result) => remainingAfter(result))).toEqual([1, 0, false]);
    expect((await organizationUsageOf(organizationId)).used).toBe(2);
  });

  test('A member request reports the requests left in the feature limit when the member allotment has more left', async () => {
    const organizationId = await createOrganization(2);
    const { userId, memberId } = await createMember(organizationId);
    await createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 10 });

    const results = await reserveRequests(repositoryFor(organizationId), userId, 3);

    expect(results.map((result) => remainingAfter(result))).toEqual([1, 0, false]);
  });

  test('A member with an allotment is refused when the feature limit is 0', async () => {
    const organizationId = await createOrganization(0);
    const { userId, memberId } = await createMember(organizationId);
    const allotmentId = await createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 5 });

    expect((await repositoryFor(organizationId).reserveRequest(userId)).ok).toBe(false);
    expect(await allotmentUsageOf(allotmentId)).toBeUndefined();
  });

  test('A refusal reports the reset time of the feature limit when it resets after the member allotment and both are reached', async () => {
    const organizationId = await createOrganization(1);
    const { userId, memberId } = await createMember(organizationId);
    await createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 1, resetWindowSeconds: 60 });
    const repo = repositoryFor(organizationId);

    await repo.reserveRequest(userId);

    const usage = await organizationUsageOf(organizationId);
    const resetsAt = new Date(usage.windowStartedAt.getTime() + organizationResetWindowSeconds * 1000);
    expect(await repo.reserveRequest(userId)).toEqual({
      ok: false,
      details: `Prompt to Query limit of 1 requests reached. It resets at ${resetsAt.toISOString()}.`,
    });
  });

  test('A member with an allotment is limited by it even when the feature sets no limit', async () => {
    const organizationId = await createOrganization();
    const { userId, memberId } = await createMember(organizationId);
    await createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 1 });
    const repo = repositoryFor(organizationId);

    const results = await reserveRequests(repo, userId, 2);

    expect(results.map((result) => remainingAfter(result))).toEqual([0, false]);
    expect(await repo.reserveRequest(undefined)).toEqual({ ok: true });
  });

  test('A member allotment of another organization does not apply to the same user in this organization', async () => {
    const organizationId = await createOrganization(5);
    const otherOrganizationId = await createOrganization();
    const { userId } = await createMember(organizationId);
    const [otherMember] = await db
      .insert(schema.organizationsMembers)
      .values({ userId, organizationId: otherOrganizationId })
      .returning({ id: schema.organizationsMembers.id });
    await createMemberAllotment({
      organizationId: otherOrganizationId,
      organizationMemberId: otherMember.id,
      limit: 1,
    });
    const repo = repositoryFor(organizationId);

    const results = await reserveRequests(repo, userId, 2);

    expect(results.map((result) => remainingAfter(result))).toEqual([4, 3]);
  });

  test('The feature limit allows requests again once its 30-day window has passed', async () => {
    const organizationId = await createOrganization(1);
    const repo = repositoryFor(organizationId);

    expect((await reserveRequests(repo, undefined, 2)).map((result) => remainingAfter(result))).toEqual([0, false]);

    await endOrganizationWindow(organizationId);

    expect((await reserveRequests(repo, undefined, 2)).map((result) => remainingAfter(result))).toEqual([0, false]);
  });

  test('A member allotment allows requests again once its reset window has passed', async () => {
    const organizationId = await createOrganization();
    const { userId, memberId } = await createMember(organizationId);
    const allotmentId = await createMemberAllotment({
      organizationId,
      organizationMemberId: memberId,
      limit: 1,
      resetWindowSeconds: 60,
    });
    const repo = repositoryFor(organizationId);

    await repo.reserveRequest(userId);
    expect((await repo.reserveRequest(userId)).ok).toBe(false);

    await db
      .update(schema.promptToQueryUsages)
      .set({ windowStartedAt: sql`date_trunc('milliseconds', now()) - interval '61 seconds'` })
      .where(eq(schema.promptToQueryUsages.allotmentId, allotmentId));

    expect(remainingAfter(await repo.reserveRequest(userId))).toBe(0);
  });

  test('Upserting a member allotment creates it the first time and updates the same allotment after that', async () => {
    const organizationId = await createOrganization();
    const { memberId } = await createMember(organizationId);
    const repo = repositoryFor(organizationId);

    const created = await repo.upsertMemberAllotment({
      organizationMemberId: memberId,
      limit: 5,
      resetWindowSeconds: 60,
    });
    const updated = await repo.upsertMemberAllotment({
      organizationMemberId: memberId,
      limit: 10,
      resetWindowSeconds: 120,
    });

    expect(created.created).toBe(true);
    expect(updated).toEqual({ id: created.id, created: false });
    expect(await memberAllotmentsOf(memberId)).toEqual([{ limit: 10, resetWindowSeconds: 120 }]);
  });

  test('Deleting a member allotment deletes its usage, and deleting it again reports that nothing was deleted', async () => {
    const organizationId = await createOrganization();
    const { userId, memberId } = await createMember(organizationId);
    const allotmentId = await createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 3 });
    const repo = repositoryFor(organizationId);

    await repo.reserveRequest(userId);

    expect(await repo.deleteMemberAllotment(memberId)).toBe(true);
    expect(await repo.deleteMemberAllotment(memberId)).toBe(false);
    expect(await allotmentUsageOf(allotmentId)).toBeUndefined();
  });

  test('A member allotment of another organization cannot be deleted through this organization', async () => {
    const organizationId = await createOrganization();
    const otherOrganizationId = await createOrganization();
    const { memberId } = await createMember(otherOrganizationId);
    await createMemberAllotment({ organizationId: otherOrganizationId, organizationMemberId: memberId, limit: 3 });

    expect(await repositoryFor(organizationId).deleteMemberAllotment(memberId)).toBe(false);
    expect(await memberAllotmentsOf(memberId)).toHaveLength(1);
  });

  test('A refunded organization request can be reserved again in the same window', async () => {
    const organizationId = await createOrganization(1);
    const repo = repositoryFor(organizationId);

    const reserved = await repo.reserveRequest(undefined);
    expect(remainingAfter(await repo.reserveRequest(undefined))).toBe(false);

    if (reserved.ok && reserved.reservation) {
      await repo.refundRequest(reserved.reservation);
    }

    expect((await organizationUsageOf(organizationId)).used).toBe(0);
    expect(remainingAfter(await repo.reserveRequest(undefined))).toBe(0);
  });

  test('A refunded member request gives the request back to both the member allotment and the feature limit', async () => {
    const organizationId = await createOrganization(5);
    const { userId, memberId } = await createMember(organizationId);
    const allotmentId = await createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 2 });
    const repo = repositoryFor(organizationId);

    await repo.reserveRequest(undefined);
    const reserved = await repo.reserveRequest(userId);
    if (reserved.ok && reserved.reservation) {
      await repo.refundRequest(reserved.reservation);
    }

    expect((await allotmentUsageOf(allotmentId)).used).toBe(0);
    expect((await organizationUsageOf(organizationId)).used).toBe(1);
  });

  test('A request refunded after its window ended does not give a request back to the next window', async () => {
    const organizationId = await createOrganization(2);
    const repo = repositoryFor(organizationId);

    const reserved = await repo.reserveRequest(undefined);
    await endOrganizationWindow(organizationId);
    await repo.reserveRequest(undefined);

    if (reserved.ok && reserved.reservation) {
      await repo.refundRequest(reserved.reservation);
    }

    expect((await organizationUsageOf(organizationId)).used).toBe(1);
  });

  test('Concurrent requests against the feature limit never reserve more requests than the limit', async () => {
    const organizationId = await createOrganization(5);
    const repo = repositoryFor(organizationId);

    const results = await Promise.all(Array.from({ length: 20 }, () => repo.reserveRequest(undefined)));

    expect(results.filter((result) => result.ok)).toHaveLength(5);
    expect((await organizationUsageOf(organizationId)).used).toBe(5);
  });

  test('Concurrent requests of members with allotments never reserve more requests than the feature limit', async () => {
    const organizationId = await createOrganization(5);
    const repo = repositoryFor(organizationId);
    const userIds: string[] = [];
    for (let i = 0; i < 4; i++) {
      const { userId, memberId } = await createMember(organizationId);
      await createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 5 });
      userIds.push(userId);
    }

    const results = await Promise.all(
      userIds.flatMap((userId) => Array.from({ length: 5 }, () => repo.reserveRequest(userId))),
    );

    expect(results.filter((result) => result.ok)).toHaveLength(5);
    expect((await organizationUsageOf(organizationId)).used).toBe(5);
  });

  test('Concurrent first requests never reserve more requests than the feature limit when the Redis lock is lost', async () => {
    const organizationId = await createOrganization(5);
    const { userId, memberId } = await createMember(organizationId);
    const allotmentId = await createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 5 });
    const repo = repositoryWithoutRedisLock(organizationId);

    const results = await Promise.all(Array.from({ length: 20 }, () => repo.reserveRequest(userId)));

    expect(results.filter((result) => result.ok)).toHaveLength(5);
    expect((await organizationUsageOf(organizationId)).used).toBe(5);
    expect((await allotmentUsageOf(allotmentId)).used).toBe(5);
  });

  test('Concurrent requests in a running window count every reserved request when the Redis lock is lost', async () => {
    const organizationId = await createOrganization(10);
    const repo = repositoryWithoutRedisLock(organizationId);
    await repo.reserveRequest(undefined);

    const results = await Promise.all(Array.from({ length: 20 }, () => repo.reserveRequest(undefined)));

    expect(results.filter((result) => result.ok)).toHaveLength(9);
    expect((await organizationUsageOf(organizationId)).used).toBe(10);
  });

  test('A committed reservation is returned and counted once when releasing the usage lock fails', async () => {
    const organizationId = await createOrganization(5);
    const release = vi.fn(() => Promise.reject(new Error('redis unavailable')));
    const failingLockAdapter = Object.assign(new Redlock([redis]), { release });
    const repo = new PromptToQueryAllotmentRepository(logger, db, organizationId, failingLockAdapter, undefined);

    const result = await repo.reserveRequest(undefined);

    const usage = await organizationUsageOf(organizationId);
    expect(release).toHaveBeenCalledTimes(1);
    expect(result).toEqual({
      ok: true,
      reservation: { usages: [{ usageId: usage.id, windowStartedAt: usage.windowStartedAt }], remaining: 4 },
    });
    expect(usage.used).toBe(1);
  });

  test('A reservation whose transaction fails is rejected with the transaction error and not counted', async () => {
    const organizationId = await createOrganization(5);
    const transaction = vi.spyOn(db, 'transaction').mockRejectedValueOnce(new Error('database unavailable'));

    try {
      await expect(repositoryFor(organizationId).reserveRequest(undefined)).rejects.toThrow('database unavailable');
    } finally {
      transaction.mockRestore();
    }

    expect(await organizationUsageOf(organizationId)).toBeUndefined();
  });

  test('A member cannot have a second allotment', async () => {
    const organizationId = await createOrganization();
    const { memberId } = await createMember(organizationId);
    await createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 5 });

    await expect(
      createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 10 }),
    ).rejects.toThrow();
  });

  test('Listing allotments returns the requests a member used and when their window resets, and the organization usage counts the requests of every member', async () => {
    const organizationId = await createOrganization(10);
    const { userId, memberId } = await createMember(organizationId);
    const { userId: userIdWithoutAllotment } = await createMember(organizationId);
    const allotmentId = await createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 5 });
    const repo = repositoryFor(organizationId);
    await reserveRequests(repo, userId, 2);
    await reserveRequests(repo, userIdWithoutAllotment, 3);

    const members = await repo.listMemberAllotments({ offset: 0, limit: 10 });

    const { windowStartedAt } = await allotmentUsageOf(allotmentId);
    expect(members.find((member) => member.userId === userId)?.allotment).toEqual({
      limit: 5,
      resetWindowSeconds: 3600,
      used: 2,
      resetsAt: new Date(windowStartedAt.getTime() + 3600 * 1000),
    });
    expect(members.find((member) => member.userId === userIdWithoutAllotment)?.allotment).toBeUndefined();
    const organizationUsage = await organizationUsageOf(organizationId);
    expect(await repo.getOrganizationUsage()).toEqual({
      used: 5,
      resetsAt: new Date(organizationUsage.windowStartedAt.getTime() + organizationResetWindowSeconds * 1000),
    });
  });

  test('A member allotment that was never used has 0 requests used and no reset time', async () => {
    const organizationId = await createOrganization();
    const { memberId } = await createMember(organizationId);
    await createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 5 });

    const [member] = await repositoryFor(organizationId).listMemberAllotments({ offset: 0, limit: 10 });

    expect(member.allotment).toEqual({ limit: 5, resetWindowSeconds: 3600, used: 0, resetsAt: undefined });
  });

  test('A member allotment whose window ended has 0 requests used and no reset time', async () => {
    const organizationId = await createOrganization();
    const { userId, memberId } = await createMember(organizationId);
    const allotmentId = await createMemberAllotment({ organizationId, organizationMemberId: memberId, limit: 5 });
    const repo = repositoryFor(organizationId);
    await repo.reserveRequest(userId);
    await db
      .update(schema.promptToQueryUsages)
      .set({ windowStartedAt: sql`now() - interval '2 hours'` })
      .where(eq(schema.promptToQueryUsages.allotmentId, allotmentId));

    const [member] = await repo.listMemberAllotments({ offset: 0, limit: 10 });

    expect(member.allotment).toMatchObject({ used: 0, resetsAt: undefined });
  });

  test('The organization usage has 0 requests used and no reset time once its 30-day window ended', async () => {
    const organizationId = await createOrganization(5);
    const repo = repositoryFor(organizationId);
    await repo.reserveRequest(undefined);
    await endOrganizationWindow(organizationId);

    expect(await repo.getOrganizationUsage()).toEqual({ used: 0, resetsAt: undefined });
  });
});
