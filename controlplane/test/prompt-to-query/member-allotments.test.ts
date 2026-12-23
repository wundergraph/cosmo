import { randomUUID } from 'node:crypto';
import { ConnectError } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { and, asc, eq, like } from 'drizzle-orm';
import { drizzle, PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import postgres from 'postgres';
import { afterAll, afterEach, beforeAll, describe, expect, test, vi } from 'vitest';
import { AuditLogRepository } from '../../src/core/repositories/AuditLogRepository.js';
import { afterAllSetup, beforeAllSetup } from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';
import { SetupTest } from '../test-util.js';

let dbname = '';
let queryConnection: postgres.Sql;
let db: PostgresJsDatabase<typeof schema>;

/** SetupTest for organization A with Alice, an organization admin, signed in. */
async function setup() {
  const setup = await SetupTest({ dbname, enableMultiUsers: true, enabledFeatures: ['prompt-to-query'] });
  if (!queryConnection) {
    // SetupTest has migrated the database by now.
    queryConnection = postgres(`postgresql://postgres:changeme@localhost:5432/${dbname}`);
    db = drizzle(queryConnection, { schema: { ...schema } });
  }

  setup.authenticator.changeUserWithSuppliedContext(setup.users.adminAliceCompanyA!);
  return setup;
}

function allotmentsOf(organizationId: string, userId: string) {
  return db
    .select({
      limit: schema.promptToQueryAllotments.limit,
      resetWindowSeconds: schema.promptToQueryAllotments.resetWindowSeconds,
    })
    .from(schema.promptToQueryAllotments)
    .innerJoin(
      schema.organizationsMembers,
      eq(schema.organizationsMembers.id, schema.promptToQueryAllotments.organizationMemberId),
    )
    .where(
      and(
        eq(schema.promptToQueryAllotments.organizationId, organizationId),
        eq(schema.organizationsMembers.userId, userId),
      ),
    );
}

async function allotmentAuditActionsOf(organizationId: string) {
  const auditLogs = await db
    .select({ auditAction: schema.auditLogs.auditAction })
    .from(schema.auditLogs)
    .where(
      and(
        eq(schema.auditLogs.organizationId, organizationId),
        like(schema.auditLogs.auditAction, 'prompt_to_query_allotment.%'),
      ),
    )
    .orderBy(asc(schema.auditLogs.createdAt));
  return auditLogs.map((auditLog) => auditLog.auditAction);
}

describe('Prompt to Query member allotments', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  afterAll(async () => {
    await queryConnection?.end();
    await afterAllSetup(dbname);
  });

  test('An organization admin can create an allotment for a member', async (testContext) => {
    const { client, server, users } = await setup();
    testContext.onTestFinished(() => server.close());
    const member = users.devJoeCompanyA!;

    const response = await client.upsertPromptToQueryAllotment({
      orgMemberUserId: member.userId,
      limit: 25,
      resetWindowSeconds: 86_400,
    });

    expect(response.response?.code).toBe(EnumStatusCode.OK);
    expect(response.created).toBe(true);
    expect(await allotmentsOf(member.organizationId, member.userId)).toEqual([
      { limit: 25, resetWindowSeconds: 86_400 },
    ]);
  });

  test('Creating an allotment records it in the audit log under the member email', async (testContext) => {
    const { client, server, users } = await setup();
    testContext.onTestFinished(() => server.close());
    const member = users.devJoeCompanyA!;

    await client.upsertPromptToQueryAllotment({
      orgMemberUserId: member.userId,
      limit: 25,
      resetWindowSeconds: 86_400,
    });

    const auditLogs = await db
      .select({ auditableDisplayName: schema.auditLogs.auditableDisplayName })
      .from(schema.auditLogs)
      .where(
        and(
          eq(schema.auditLogs.organizationId, member.organizationId),
          eq(schema.auditLogs.auditAction, 'prompt_to_query_allotment.created'),
        ),
      );
    expect(auditLogs).toEqual([{ auditableDisplayName: member.email }]);
  });

  test('A creation whose audit record fails is rolled back, and a retry creates it and records it as created', async (testContext) => {
    const { client, server, users } = await setup();
    testContext.onTestFinished(() => server.close());
    const member = users.devJoeCompanyA!;
    const allotment = { orgMemberUserId: member.userId, limit: 25, resetWindowSeconds: 86_400 };
    vi.spyOn(AuditLogRepository.prototype, 'addAuditLog').mockRejectedValueOnce(new Error('audit log unavailable'));

    await expect(client.upsertPromptToQueryAllotment(allotment)).rejects.toThrow(ConnectError);
    expect(await allotmentsOf(member.organizationId, member.userId)).toEqual([]);

    const retried = await client.upsertPromptToQueryAllotment(allotment);

    expect(retried.response?.code).toBe(EnumStatusCode.OK);
    expect(retried.created).toBe(true);
    expect(await allotmentAuditActionsOf(member.organizationId)).toEqual(['prompt_to_query_allotment.created']);
  });

  test('A deletion whose audit record fails keeps the allotment, and a retry deletes it and records the deletion', async (testContext) => {
    const { client, server, users } = await setup();
    testContext.onTestFinished(() => server.close());
    const member = users.devJoeCompanyA!;
    await client.upsertPromptToQueryAllotment({
      orgMemberUserId: member.userId,
      limit: 25,
      resetWindowSeconds: 86_400,
    });
    vi.spyOn(AuditLogRepository.prototype, 'addAuditLog').mockRejectedValueOnce(new Error('audit log unavailable'));

    await expect(client.deletePromptToQueryAllotment({ orgMemberUserId: member.userId })).rejects.toThrow(ConnectError);
    expect(await allotmentsOf(member.organizationId, member.userId)).toEqual([
      { limit: 25, resetWindowSeconds: 86_400 },
    ]);

    const retried = await client.deletePromptToQueryAllotment({ orgMemberUserId: member.userId });

    expect(retried.response?.code).toBe(EnumStatusCode.OK);
    expect(await allotmentsOf(member.organizationId, member.userId)).toEqual([]);
    expect(await allotmentAuditActionsOf(member.organizationId)).toEqual([
      'prompt_to_query_allotment.created',
      'prompt_to_query_allotment.deleted',
    ]);
  });

  test('An organization admin can update the limit and reset window of a member allotment', async (testContext) => {
    const { client, server, users } = await setup();
    testContext.onTestFinished(() => server.close());
    const member = users.devJoeCompanyA!;

    let resp = await client.upsertPromptToQueryAllotment({
      orgMemberUserId: member.userId,
      limit: 25,
      resetWindowSeconds: 86_400,
    });

    expect(resp.response?.code).toBe(EnumStatusCode.OK);
    expect(resp.created).toBe(true);

    resp = await client.upsertPromptToQueryAllotment({
      orgMemberUserId: member.userId,
      limit: 100,
      resetWindowSeconds: 3600,
    });

    expect(resp.response?.code).toBe(EnumStatusCode.OK);
    expect(resp.created).toBe(false);
    expect(await allotmentsOf(member.organizationId, member.userId)).toEqual([
      { limit: 100, resetWindowSeconds: 3600 },
    ]);
  });

  test('An organization admin can delete a member allotment, and deleting it again returns not found', async (testContext) => {
    const { client, server, users } = await setup();
    testContext.onTestFinished(() => server.close());
    const member = users.devJoeCompanyA!;

    const createResp = await client.upsertPromptToQueryAllotment({
      orgMemberUserId: member.userId,
      limit: 25,
      resetWindowSeconds: 86_400,
    });

    expect(createResp.response?.code).toBe(EnumStatusCode.OK);
    expect(createResp.created).toBe(true);

    const deleteResp = await client.deletePromptToQueryAllotment({ orgMemberUserId: member.userId });
    const secondDeleteResp = await client.deletePromptToQueryAllotment({ orgMemberUserId: member.userId });

    expect(deleteResp.response?.code).toBe(EnumStatusCode.OK);
    expect(secondDeleteResp.response?.code).toBe(EnumStatusCode.ERR_NOT_FOUND);
    expect(await allotmentsOf(member.organizationId, member.userId)).toEqual([]);
  });

  test('Removing a member from the organization deletes their allotment', async (testContext) => {
    const { client, server, users } = await setup();
    testContext.onTestFinished(() => server.close());
    const member = users.adminBobCompanyA!;

    const createResp = await client.upsertPromptToQueryAllotment({
      orgMemberUserId: member.userId,
      limit: 25,
      resetWindowSeconds: 86_400,
    });

    expect(createResp.response?.code).toBe(EnumStatusCode.OK);
    expect(createResp.created).toBe(true);

    const removeResponse = await client.removeOrganizationMember({ email: member.email });
    expect(removeResponse.response?.code).toBe(EnumStatusCode.OK);

    const allotments = await db
      .select({ id: schema.promptToQueryAllotments.id })
      .from(schema.promptToQueryAllotments)
      .where(eq(schema.promptToQueryAllotments.organizationId, member.organizationId));
    expect(allotments).toEqual([]);
  });

  test('Creating an allotment for a member who does not exist should return not found', async (testContext) => {
    const { client, server } = await setup();
    testContext.onTestFinished(() => server.close());

    const resp = await client.upsertPromptToQueryAllotment({
      orgMemberUserId: randomUUID(),
      limit: 25,
      resetWindowSeconds: 86_400,
    });

    expect(resp.response?.code).toBe(EnumStatusCode.ERR_NOT_FOUND);
    expect(resp.response?.details).toBe('The user is not a member of this organization.');
  });

  test('An allotment with a negative limit or a reset window under 1 second is refused', async (testContext) => {
    const { client, server, users } = await setup();
    testContext.onTestFinished(() => server.close());
    const member = users.devJoeCompanyA!;

    const negativeLimit = await client.upsertPromptToQueryAllotment({
      orgMemberUserId: member.userId,
      limit: -1,
      resetWindowSeconds: 86_400,
    });
    const zeroWindow = await client.upsertPromptToQueryAllotment({
      orgMemberUserId: member.userId,
      limit: 25,
      resetWindowSeconds: 0,
    });

    expect(negativeLimit.response).toMatchObject({
      code: EnumStatusCode.ERR_BAD_REQUEST,
      details: 'The limit must be 0 or more requests.',
    });
    expect(zeroWindow.response).toMatchObject({
      code: EnumStatusCode.ERR_BAD_REQUEST,
      details: 'The reset window must be at least 1 second.',
    });

    expect(await allotmentsOf(member.organizationId, member.userId)).toEqual([]);
  });

  test('An organization developer cannot create, update or delete a member allotment', async (testContext) => {
    const { authenticator, client, server, users } = await setup();
    testContext.onTestFinished(() => server.close());
    const member = users.devJoeCompanyA!;
    const settings = { orgMemberUserId: member.userId, limit: 25, resetWindowSeconds: 86_400 };

    let resp = await client.upsertPromptToQueryAllotment(settings);
    expect(resp.response?.code).toBe(EnumStatusCode.OK);
    expect(resp.created).toBe(true);

    authenticator.changeUserWithSuppliedContext(users.devJoeCompanyA!);
    resp = await client.upsertPromptToQueryAllotment({ ...settings, limit: 50 });
    expect(resp.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);

    expect(await allotmentsOf(member.organizationId, member.userId)).toEqual([
      { limit: 25, resetWindowSeconds: 86_400 },
    ]);
  });

  test('Listing allotments returns every member, with an allotment only for the member who has one', async (testContext) => {
    const { client, server, users } = await setup();
    testContext.onTestFinished(() => server.close());
    const member = users.devJoeCompanyA!;
    await client.upsertPromptToQueryAllotment({
      orgMemberUserId: member.userId,
      limit: 0,
      resetWindowSeconds: 86_400,
    });

    const response = await client.getPromptToQueryAllotments({ pagination: { limit: 50, offset: 0 } });

    expect(response.response?.code).toBe(EnumStatusCode.OK);
    expect(response.members).toHaveLength(response.totalCount);
    const joe = response.members.find((m) => m.orgMemberUserId === member.userId);
    expect(joe).toMatchObject({ email: member.email, allotment: { limit: 0, resetWindowSeconds: 86_400 } });
    const alice = response.members.find((m) => m.orgMemberUserId === users.adminAliceCompanyA!.userId);
    expect(alice).toBeDefined();
    expect(alice?.allotment).toBeUndefined();
  });

  test('Listing allotments returns one page of members with the total count of all pages', async (testContext) => {
    const { client, server } = await setup();
    testContext.onTestFinished(() => server.close());

    const firstPage = await client.getPromptToQueryAllotments({ pagination: { limit: 1, offset: 0 } });
    const secondPage = await client.getPromptToQueryAllotments({ pagination: { limit: 1, offset: 1 } });

    expect(firstPage.members).toHaveLength(1);
    expect(secondPage.members).toHaveLength(1);
    expect(firstPage.totalCount).toBeGreaterThan(1);
    expect(secondPage.members[0].orgMemberUserId).not.toBe(firstPage.members[0].orgMemberUserId);
  });

  test('Searching allotments by a member email returns only that member', async (testContext) => {
    const { client, server, users } = await setup();
    testContext.onTestFinished(() => server.close());
    const member = users.devJoeCompanyA!;

    const response = await client.getPromptToQueryAllotments({
      pagination: { limit: 50, offset: 0 },
      search: member.email,
    });

    expect(response.totalCount).toBe(1);
    expect(response.members.map((m) => m.orgMemberUserId)).toEqual([member.userId]);
  });

  test('An organization developer cannot list the member allotments', async (testContext) => {
    const { authenticator, client, server, users } = await setup();
    testContext.onTestFinished(() => server.close());
    authenticator.changeUserWithSuppliedContext(users.devJoeCompanyA!);

    const response = await client.getPromptToQueryAllotments({ pagination: { limit: 50, offset: 0 } });

    expect(response.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    expect(response.members).toEqual([]);
  });

  test('Listing allotments is refused when the organization does not have the Prompt to Query feature enabled', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, enableMultiUsers: true });
    testContext.onTestFinished(() => server.close());

    const response = await client.getPromptToQueryAllotments({ pagination: { limit: 50, offset: 0 } });

    expect(response.response?.code).toBe(EnumStatusCode.ERR_UPGRADE_PLAN);
    expect(response.members).toEqual([]);
  });
});
