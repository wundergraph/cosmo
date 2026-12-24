import { randomUUID } from 'node:crypto';
import { drizzle, type PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import postgres from 'postgres';
import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import { RunMigration } from '../../src/core/migrate.js';
import { OrganizationGroupRepository } from '../../src/core/repositories/OrganizationGroupRepository.js';
import { afterAllSetup, beforeAllSetup } from '../../src/core/test-util.js';
import * as schema from '../../src/db/schema.js';

describe('The rules of a group', () => {
  const queries: string[] = [];
  let dbname = '';
  let connection: postgres.Sql;
  let db: PostgresJsDatabase<typeof schema>;

  beforeAll(async () => {
    dbname = await beforeAllSetup();
    const url = `postgresql://postgres:changeme@localhost:5432/${dbname}`;
    await RunMigration(url);
    connection = postgres(url);
    db = drizzle(connection, { schema, logger: { logQuery: (query) => queries.push(query) } });
  }, 30_000);

  afterAll(async () => {
    await connection.end({ timeout: 5 });
    await afterAllSetup(dbname);
  });

  test('The rules of a group and their scopes are read in one query', async () => {
    const [userId, organizationId, namespaceId, targetId] = Array.from({ length: 4 }, () => randomUUID());
    await db.insert(schema.users).values({ id: userId, email: 'ana@example.com' });
    await db.insert(schema.organizations).values({ id: organizationId, name: 'acme', slug: 'acme', createdBy: userId });
    await db.insert(schema.namespaces).values({ id: namespaceId, name: 'default', organizationId, createdBy: userId });
    await db
      .insert(schema.targets)
      .values({ id: targetId, name: 'shop', type: 'federated', organizationId, namespaceId, createdBy: userId });
    const groupRepo = new OrganizationGroupRepository(db);
    const { groupId } = await groupRepo.create({ organizationId, name: 'team', description: '', kcGroupId: null });
    const ofNamespace = { role: 'namespace-viewer' as const, namespaces: [namespaceId], resources: [] };
    const ofGraph = { role: 'graph-admin' as const, namespaces: [], resources: [targetId] };
    await groupRepo.updateGroup({ organizationId, groupId, rules: [ofNamespace, ofGraph] });
    queries.length = 0;

    const rules = await groupRepo.getGroupRules({ organizationId, groupId });

    expect(rules).toHaveLength(2);
    expect(rules).toEqual(expect.arrayContaining([ofNamespace, ofGraph]));
    expect(queries).toHaveLength(1);
  });
});
