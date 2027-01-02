import { randomUUID } from 'node:crypto';
import { subHours } from 'date-fns';
import { eq } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { afterAllSetup, beforeAllSetup } from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';
import { startHubServer, type HubServer } from './hub-server.js';

let dbname = '';
let app: HubServer;

const entry = (changes: object = {}) => ({
  id: randomUUID(),
  organizationId: app.setup.users.adminAliceCompanyA.organizationId,
  occurredAt: subHours(new Date(), 1).toISOString(),
  auditAction: 'hub.graph.renamed',
  actorId: app.setup.users.devJoeCompanyA!.userId,
  actorDisplayName: 'Joe',
  agentName: 'WunderGraph',
  auditableType: 'graph',
  auditableDisplayName: 'shop',
  ...changes,
});

const send = (entries: unknown) => app.call('POST', '/audit-logs', {}, { entries });

const refused = (id: string, reason: string) => ({ id, status: 'refused', reason });

describe('POST /v1/hub/audit-logs', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
    app = await startHubServer({ dbname });
  }, 60_000);

  afterAll(async () => {
    await app.close();
    await afterAllSetup(dbname);
  });

  test('An entry is stored with person, agent and source, and a second delivery changes nothing', async () => {
    const one = entry();

    const first = await send([one]);
    const second = await send([one]);

    expect(first.statusCode).toBe(200);
    expect(first.json()).toEqual({ results: [{ id: one.id, status: 'stored' }] });
    expect(second.json()).toEqual({ results: [{ id: one.id, status: 'already_stored' }] });
    const rows = await app.db.select().from(schema.auditLogs).where(eq(schema.auditLogs.id, one.id));
    expect(rows).toMatchObject([
      { source: 'hub', agentName: 'WunderGraph', actorDisplayName: 'Joe', occurredAt: new Date(one.occurredAt) },
    ]);
  });

  test('Bad entries are refused one by one, in the order of the request, and the good ones are stored', async () => {
    const good = [entry(), entry({ actorId: undefined, agentName: undefined }), entry()];
    const foreign = entry({ organizationId: randomUUID() });
    const otherAction = entry({ auditAction: 'organization.deleted' });
    const bad = [
      entry({ actorDisplayName: 'a\0b' }),
      entry({ auditableDisplayName: 'half a character \uD800' }),
      entry({ id: randomUUID().toUpperCase().replace(/^./, 'A') }),
      entry({ actorId: 'joe' }),
      entry({ occurredAt: 'yesterday' }),
      entry({ occurredAt: '0000-01-01T00:00:00.000Z' }),
      entry({ auditableDisplayName: 'a'.repeat(501) }),
      entry({ comment: 'a field that nobody knows' }),
    ];

    const answer = await send([good[0], ...bad, foreign, good[1], null, otherAction, good[2]]);

    expect(answer.statusCode).toBe(200);
    expect(answer.json().results).toEqual([
      { id: good[0].id, status: 'stored' },
      ...bad.map(({ id }) => refused(id, 'invalid_entry')),
      refused(foreign.id, 'organization_not_found'),
      { id: good[1].id, status: 'stored' },
      refused('', 'invalid_entry'),
      refused(otherAction.id, 'action_not_from_hub'),
      { id: good[2].id, status: 'stored' },
    ]);
  });

  test('A call in which no entry is good is answered', async () => {
    const answer = await send([null]);

    expect(answer.json()).toEqual({ results: [{ id: '', status: 'refused', reason: 'invalid_entry' }] });
  });

  test('A full call of the longest entries is stored', async () => {
    const long = '€'.repeat(500);
    const entries = Array.from({ length: 100 }, () =>
      entry({
        actorDisplayName: long,
        agentName: long,
        auditableDisplayName: long,
        targetDisplayName: long,
        targetNamespaceDisplayName: long,
      }),
    );

    const answer = await send(entries);

    expect(answer.statusCode).toBe(200);
    expect(answer.json().results.every(({ status }: { status: string }) => status === 'stored')).toBe(true);
  });

  test.each([
    ['more than 100 entries', () => Array.from({ length: 101 }, () => entry())],
    ['no list', () => 'entries'],
  ])('A call with %s is refused whole', async (_, entries) => {
    const answer = await send(entries());

    expect(answer.statusCode).toBe(400);
  });
});
