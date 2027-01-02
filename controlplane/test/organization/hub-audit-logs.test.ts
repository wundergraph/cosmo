import { randomUUID } from 'node:crypto';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { addMinutes, subHours, subMinutes } from 'date-fns';
import { eq } from 'drizzle-orm';
import { drizzle, PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import postgres from 'postgres';
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { toHecEvent } from '../../src/core/audit-log-stream/splunk-hec.js';
import { RunMigration } from '../../src/core/migrate.js';
import { AuditLogRepository, HubAuditLogEntry } from '../../src/core/repositories/AuditLogRepository.js';
import {
  afterAllSetup,
  beforeAllSetup,
  createTestGroup,
  createTestRBACEvaluator,
  genID,
} from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';
import { SetupTest } from '../test-util.js';

const HOUR = 60 * 60 * 1000;
const hoursAgo = (hours: number) => new Date(Date.now() - hours * HOUR);

const ana = { actorId: randomUUID(), actorDisplayName: 'ana@acme.com' };
const ben = { actorId: randomUUID(), actorDisplayName: 'ben@acme.com' };

const hubEntry = (organizationId: string, entry: Partial<HubAuditLogEntry> = {}): HubAuditLogEntry => ({
  id: randomUUID(),
  organizationId,
  occurredAt: hoursAgo(0),
  auditAction: 'hub.branch.created',
  ...ana,
  auditableType: 'branch',
  auditableDisplayName: 'reviews',
  ...entry,
});

const lastDay = (organizationId: string) => ({
  organizationId,
  hasHub: true,
  startDate: hoursAgo(24).toISOString(),
  endDate: hoursAgo(-1).toISOString(),
  limit: 50,
  offset: 0,
});

describe('Audit log entries from Hub', () => {
  let dbname = '';
  let connection: postgres.Sql;
  let db: PostgresJsDatabase<typeof schema>;
  let auditLogRepo: AuditLogRepository;

  beforeAll(async () => {
    dbname = await beforeAllSetup();
    const url = `postgresql://postgres:changeme@localhost:5432/${dbname}`;
    await RunMigration(url);
    connection = postgres(url);
    db = drizzle(connection, { schema: { ...schema } });
    auditLogRepo = new AuditLogRepository(db);
  });

  afterAll(async () => {
    await connection.end();
    await afterAllSetup(dbname);
  });

  const createOrganization = async () => {
    const [organization] = await db
      .insert(schema.organizations)
      .values({ name: genID('org'), slug: genID('org') })
      .returning();
    return organization;
  };

  const storedLogs = (organizationId: string) =>
    db.select().from(schema.auditLogs).where(eq(schema.auditLogs.organizationId, organizationId));

  test('An entry of a person who is not a member is stored with its agent, the time of the action and the time of arrival', async () => {
    const organization = await createOrganization();
    const entry = hubEntry(organization.id, { occurredAt: hoursAgo(2), agentName: 'Claude laptop' });

    expect(await auditLogRepo.addHubEntries([entry])).toEqual([{ id: entry.id, status: 'stored' }]);

    const [log] = await storedLogs(organization.id);
    expect(log).toMatchObject({
      id: entry.id,
      organizationSlug: organization.slug,
      auditAction: 'hub.branch.created',
      action: 'created',
      actorType: 'user',
      actorId: ana.actorId,
      agentName: 'Claude laptop',
      occurredAt: entry.occurredAt,
      source: 'hub',
    });
    expect(log.createdAt.getTime()).toBeGreaterThan(hoursAgo(0.1).getTime());
  });

  test('An entry without a person is stored as an entry of the system', async () => {
    const organization = await createOrganization();

    await auditLogRepo.addHubEntries([
      hubEntry(organization.id, { actorId: undefined, actorDisplayName: 'WunderGraph' }),
    ]);

    expect(await storedLogs(organization.id)).toMatchObject([{ actorType: 'system', actorId: null }]);
  });

  test('A time of Hub that lies after the arrival becomes the time of arrival, also when the entry is delivered again', async () => {
    const organization = await createOrganization();
    const entry = hubEntry(organization.id, { occurredAt: hoursAgo(-2) });

    await auditLogRepo.addHubEntries([entry]);

    const [log] = await storedLogs(organization.id);
    expect(log.occurredAt).toEqual(log.createdAt);
    expect(await auditLogRepo.addHubEntries([entry])).toEqual([{ id: entry.id, status: 'already_stored' }]);
  });

  test.each([
    ['almost 30 days late keeps its time', 719, 719],
    ['more than 30 days late gets the time 30 days before its arrival', 40 * 24, 720],
  ])('An entry that is %s, is found by it, and may be delivered again', async (_, hoursLate, hoursStored) => {
    const organization = await createOrganization();
    const entry = hubEntry(organization.id, { occurredAt: hoursAgo(hoursLate) });

    await auditLogRepo.addHubEntries([entry]);

    const [log] = await storedLogs(organization.id);
    const expected = hoursLate === hoursStored ? entry.occurredAt : subHours(log.createdAt, hoursStored);
    expect(log.occurredAt).toEqual(expected);
    const range = {
      ...lastDay(organization.id),
      startDate: subMinutes(expected, 1).toISOString(),
      endDate: addMinutes(expected, 1).toISOString(),
    };
    expect((await auditLogRepo.getAuditLogs(range)).map(({ id }) => id)).toEqual([entry.id]);
    expect(await auditLogRepo.getAuditLogsCount(range)).toBe(1);
    expect((await auditLogRepo.getFilterOptions(range)).people).toHaveLength(1);
    expect(await auditLogRepo.addHubEntries([entry])).toEqual([{ id: entry.id, status: 'already_stored' }]);
  });

  test('An entry that is delivered again is stored once', async () => {
    const organization = await createOrganization();
    const entry = hubEntry(organization.id);

    await auditLogRepo.addHubEntries([entry]);

    expect(await auditLogRepo.addHubEntries([entry])).toEqual([{ id: entry.id, status: 'already_stored' }]);
    expect(await storedLogs(organization.id)).toHaveLength(1);
  });

  test('An entry that is twice in one call is stored once', async () => {
    const organization = await createOrganization();
    const entry = hubEntry(organization.id);

    expect(await auditLogRepo.addHubEntries([entry, { ...entry }])).toEqual([
      { id: entry.id, status: 'stored' },
      { id: entry.id, status: 'already_stored' },
    ]);
    expect(await storedLogs(organization.id)).toHaveLength(1);
  });

  test('An entry with the id of an entry with other content is refused and changes nothing', async () => {
    const organization = await createOrganization();
    const entry = hubEntry(organization.id);
    await auditLogRepo.addHubEntries([entry]);

    expect(await auditLogRepo.addHubEntries([{ ...entry, ...ben }])).toEqual([
      { id: entry.id, status: 'refused', reason: 'id_has_other_content' },
    ]);
    expect(await storedLogs(organization.id)).toMatchObject([{ actorDisplayName: 'ana@acme.com' }]);
  });

  test('Entries with an action that is not from Hub or an organization that does not exist are refused and the others are stored', async () => {
    const organization = await createOrganization();
    const forged = hubEntry(organization.id, { auditAction: 'api_key.created' });
    const homeless = hubEntry(randomUUID());
    const good = hubEntry(organization.id);

    expect(await auditLogRepo.addHubEntries([forged, homeless, good])).toEqual([
      { id: forged.id, status: 'refused', reason: 'action_not_from_hub' },
      { id: homeless.id, status: 'refused', reason: 'organization_not_found' },
      { id: good.id, status: 'stored' },
    ]);
    expect((await storedLogs(organization.id)).map((log) => log.id)).toEqual([good.id]);
  });

  test('The log is filtered and ordered by the time of the action, not by the time of arrival', async () => {
    const organization = await createOrganization();
    const beforeTheRange = hubEntry(organization.id, { occurredAt: hoursAgo(30) });
    const older = hubEntry(organization.id, { occurredAt: hoursAgo(5) });
    const newer = hubEntry(organization.id, { occurredAt: hoursAgo(3) });
    await auditLogRepo.addHubEntries([newer]);
    await auditLogRepo.addHubEntries([older, beforeTheRange]);

    const logs = await auditLogRepo.getAuditLogs(lastDay(organization.id));

    expect(logs.map((log) => log.id)).toEqual([newer.id, older.id]);
    expect(await auditLogRepo.getAuditLogsCount(lastDay(organization.id))).toBe(2);
  });

  test('An entry that arrived after the end of the range is in the log of the time in which it happened', async () => {
    const organization = await createOrganization();
    const entry = hubEntry(organization.id, { occurredAt: hoursAgo(5) });
    await auditLogRepo.addHubEntries([entry]);
    const range = { ...lastDay(organization.id), endDate: hoursAgo(4).toISOString() };

    expect((await auditLogRepo.getAuditLogs(range)).map((log) => log.id)).toEqual([entry.id]);
    expect(await auditLogRepo.getAuditLogsCount(range)).toBe(1);
    expect((await auditLogRepo.getFilterOptions(range)).people).toEqual([{ id: ana.actorId, name: 'ana@acme.com' }]);
  });

  test('Entries of Cosmo and of Hub are in one order by the time of the action, on every page', async () => {
    const organization = await createOrganization();
    const addCosmoEntry = async (name: string, hours: number) => {
      await auditLogRepo.addAuditLog({
        organizationId: organization.id,
        organizationSlug: organization.slug,
        auditAction: 'namespace.created',
        action: 'created',
        actorDisplayName: ana.actorDisplayName,
        actorType: 'user',
        auditableDisplayName: name,
      });
      await db
        .update(schema.auditLogs)
        .set({ createdAt: hoursAgo(hours) })
        .where(eq(schema.auditLogs.auditableDisplayName, name));
    };
    await addCosmoEntry('cosmo-2', 2);
    await addCosmoEntry('cosmo-4', 4);
    await auditLogRepo.addHubEntries([
      hubEntry(organization.id, { auditableDisplayName: 'hub-1', occurredAt: hoursAgo(1) }),
      hubEntry(organization.id, { auditableDisplayName: 'hub-3', occurredAt: hoursAgo(3) }),
      hubEntry(organization.id, { auditableDisplayName: 'hub-5', occurredAt: hoursAgo(5) }),
    ]);

    const page = async (offset: number) => {
      const logs = await auditLogRepo.getAuditLogs({ ...lastDay(organization.id), limit: 2, offset });
      return logs.map((log) => log.auditableDisplayName);
    };

    expect([await page(0), await page(2), await page(4)]).toEqual([
      ['hub-1', 'cosmo-2'],
      ['hub-3', 'cosmo-4'],
      ['hub-5'],
    ]);
    expect(await auditLogRepo.getAuditLogsCount(lastDay(organization.id))).toBe(5);
  });

  test('The log is filtered by person and by agent', async () => {
    const organization = await createOrganization();
    const anaAlone = hubEntry(organization.id);
    const anaWithAgent = hubEntry(organization.id, { agentName: 'Claude laptop' });
    const benWithAgent = hubEntry(organization.id, { ...ben, agentName: 'Claude laptop' });
    await auditLogRepo.addHubEntries([anaAlone, anaWithAgent, benWithAgent]);

    const idsOf = async (filter: { actorId?: string; agentName?: string }) => {
      const logs = await auditLogRepo.getAuditLogs({ ...lastDay(organization.id), ...filter });
      return new Set(logs.map((log) => log.id));
    };

    expect(await idsOf({ actorId: ana.actorId })).toEqual(new Set([anaAlone.id, anaWithAgent.id]));
    expect(await idsOf({ agentName: 'Claude laptop' })).toEqual(new Set([anaWithAgent.id, benWithAgent.id]));
    expect(await idsOf({ actorId: ana.actorId, agentName: 'Claude laptop' })).toEqual(new Set([anaWithAgent.id]));
  });

  test('The filter offers each person once with their latest name, and each agent once', async () => {
    const organization = await createOrganization();
    await auditLogRepo.addHubEntries([hubEntry(organization.id, { ...ben, agentName: 'Claude laptop' })]);
    await auditLogRepo.addHubEntries([hubEntry(organization.id, { actorDisplayName: 'ana@old.example.com' })]);
    await auditLogRepo.addHubEntries([hubEntry(organization.id, { agentName: 'Claude laptop' })]);

    expect(await auditLogRepo.getFilterOptions(lastDay(organization.id))).toEqual({
      people: [
        { id: ana.actorId, name: 'ana@acme.com' },
        { id: ben.actorId, name: 'ben@acme.com' },
      ],
      agentNames: ['Claude laptop'],
    });
  });

  test('Without Hub the filter offers the people and agents of the entries that the log shows', async () => {
    const organization = await createOrganization();
    await auditLogRepo.addHubEntries([
      hubEntry(organization.id, { occurredAt: hoursAgo(48), agentName: 'Claude laptop' }),
    ]);
    const range = { ...lastDay(organization.id), hasHub: false };

    expect(await auditLogRepo.getAuditLogsCount(range)).toBe(1);
    expect(await auditLogRepo.getFilterOptions(range)).toEqual({
      people: [{ id: ana.actorId, name: 'ana@acme.com' }],
      agentNames: ['Claude laptop'],
    });
    expect(await auditLogRepo.getFilterOptions(lastDay(organization.id))).toEqual({ people: [], agentNames: [] });
  });

  test('The event for Splunk names the agent, the product and the time of the action', async () => {
    const organization = await createOrganization();
    const entry = hubEntry(organization.id, { occurredAt: hoursAgo(2), agentName: 'Claude laptop' });
    await auditLogRepo.addHubEntries([entry]);
    const [log] = await storedLogs(organization.id);

    const event = toHecEvent(log, { index: null, source: 'cosmo', sourcetype: 'wundergraph:cosmo:audit' });

    expect(event.time).toBe(log.createdAt.getTime() / 1000);
    expect(event.event).toMatchObject({
      id: entry.id,
      timestamp: log.createdAt.toISOString(),
      occurred_at: entry.occurredAt.toISOString(),
      agent: { name: 'Claude laptop' },
      product: 'hub',
    });
  });
});

describe('GetAuditLogs with entries from Hub', () => {
  let dbname = '';

  beforeAll(async () => {
    dbname = await beforeAllSetup();
  });

  afterAll(async () => {
    await afterAllSetup(dbname);
  });

  test('An admin reads the agent and the time of the action, and asks for the people and agents by themselves', async (testContext) => {
    const { client, server, users } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());
    const entry = hubEntry(users.adminAliceCompanyA.organizationId, {
      occurredAt: hoursAgo(2),
      agentName: 'Claude laptop',
    });
    await new AuditLogRepository(server.db).addHubEntries([entry]);
    const range = { startDate: hoursAgo(24).toISOString(), endDate: hoursAgo(-1).toISOString() };

    const response = await client.getAuditLogs({ ...range, limit: 50, agentName: 'Claude laptop' });
    const options = await client.getAuditLogFilterOptions(range);

    expect(response.response?.code).toBe(EnumStatusCode.OK);
    expect(response.count).toBe(1);
    expect(response.logs[0]).toMatchObject({
      id: entry.id,
      agentName: 'Claude laptop',
      occurredAt: entry.occurredAt.toISOString(),
    });
    expect(options.response?.code).toBe(EnumStatusCode.OK);
    expect(options.agentNames).toEqual(['Claude laptop']);
    expect(options.people.map((person) => person.name)).toContain('ana@acme.com');
  });

  test('Only an admin gets the people and agents of the audit log', async (testContext) => {
    const { client, server, authenticator, users } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());
    authenticator.changeUserWithSuppliedContext({
      ...users.adminAliceCompanyA,
      rbac: createTestRBACEvaluator(createTestGroup({ role: 'organization-developer' })),
    });

    const options = await client.getAuditLogFilterOptions({
      startDate: hoursAgo(24).toISOString(),
      endDate: hoursAgo(-1).toISOString(),
    });

    expect(options.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  test('A person filter that is no id is answered with an error', async (testContext) => {
    const { client, server } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const response = await client.getAuditLogs({
      limit: 10,
      startDate: hoursAgo(24).toISOString(),
      endDate: hoursAgo(-1).toISOString(),
      actorId: 'ana',
    });

    expect(response.response?.code).toBe(EnumStatusCode.ERR);
    expect(response.response?.details).toBe('Invalid actor ID');
  });
});
