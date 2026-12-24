import { describe, expect, test } from 'vitest';
import type { OrganizationRole } from '../../src/db/models.js';
import { organizationRoleEnum } from '../../src/db/schema.js';
import { hubRights, type HubRole } from '../../src/core/services/HubRights.js';
import { createTestGroup } from '../../src/core/test-util.js';
import type { NamespaceAccess } from '../../src/types/index.js';

const graphs = [
  { id: 'shop', targetId: 'shop-target', namespaceId: 'production' },
  { id: 'blog', targetId: 'blog-target', namespaceId: 'production' },
  { id: 'lab', targetId: 'lab-target', namespaceId: 'staging' },
];

const rightsOf = (
  rules: { role: OrganizationRole; namespaces?: string[]; resources?: string[] }[],
  namespaceAccess?: NamespaceAccess,
) =>
  hubRights({
    groups: [createTestGroup(...rules)],
    graphs,
    namespaceIds: ['production', 'staging'],
    namespaceAccess: namespaceAccess ?? { kind: 'all' },
  });

type Rights = { role?: HubRole; graphs?: Record<string, HubRole>; namespaces?: Record<string, HubRole> };

const everyGraph = (role: HubRole): Rights => ({
  graphs: { shop: role, blog: role, lab: role },
  namespaces: { production: role, staging: role },
});
const inProduction = (role: HubRole): Rights => ({
  graphs: { shop: role, blog: role },
  namespaces: { production: role },
});
const inShop = (role: HubRole): Rights => ({ graphs: { shop: role } });

const scopes = {
  everything: {},
  'the namespace production': { namespaces: ['production'] },
  'the graph shop': { resources: ['shop-target'] },
  'one subgraph of the graph shop': { resources: ['subgraph-target'] },
};

const table: Record<OrganizationRole, [Rights, Rights, Rights, Rights]> = {
  'organization-admin': [{ role: 'admin' }, { role: 'admin' }, { role: 'admin' }, { role: 'admin' }],
  'organization-developer': [{ role: 'editor' }, { role: 'editor' }, { role: 'editor' }, { role: 'editor' }],
  'organization-viewer': [{ role: 'viewer' }, { role: 'viewer' }, { role: 'viewer' }, { role: 'viewer' }],
  'organization-apikey-manager': [{}, {}, {}, {}],
  'namespace-admin': [everyGraph('admin'), inProduction('admin'), inShop('admin'), {}],
  'namespace-viewer': [everyGraph('viewer'), inProduction('viewer'), inShop('viewer'), {}],
  'graph-admin': [everyGraph('admin'), inProduction('admin'), inShop('admin'), {}],
  'graph-viewer': [everyGraph('viewer'), inProduction('viewer'), inShop('viewer'), {}],
  'subgraph-admin': [{}, {}, {}, {}],
  'subgraph-publisher': [{}, {}, {}, {}],
  'subgraph-checker': [{}, {}, {}, {}],
  'subgraph-viewer': [{}, {}, {}, {}],
  'subgraph-check-approver': [{}, {}, {}, {}],
  'hub-admin': [{ role: 'admin' }, inProduction('admin'), inShop('admin'), {}],
  'hub-editor': [{ role: 'editor' }, inProduction('editor'), inShop('editor'), {}],
  'hub-viewer': [{ role: 'viewer' }, inProduction('viewer'), inShop('viewer'), {}],
};

const cases = organizationRoleEnum.enumValues.flatMap((role) =>
  Object.entries(scopes).map(([scope, limits], index) => ({ role, scope, limits, expected: table[role][index] })),
);

describe('The rights in Hub', () => {
  test.each(cases)('$role on $scope', ({ role, limits, expected }) => {
    const rights = rightsOf([{ role, ...limits }]);

    expect({
      role: rights.role,
      graphs: Object.fromEntries(rights.graphs.map((graph) => [graph.id, graph.role])),
      namespaces: Object.fromEntries(rights.namespaces.map((namespace) => [namespace.id, namespace.role])),
    }).toEqual({ role: expected.role, graphs: expected.graphs ?? {}, namespaces: expected.namespaces ?? {} });
    expect(rights.hiddenGraphs).toEqual([]);
  });

  test('A person without a rule has no right', () => {
    expect(rightsOf([])).toEqual({
      role: undefined,
      graphs: [],
      namespaces: [],
      hiddenGraphs: [],
      hiddenNamespaces: [],
    });
  });

  test('A viewer of the organization who is an editor of one graph gets the graph beside the role', () => {
    const rights = rightsOf([{ role: 'organization-viewer' }, { role: 'hub-editor', resources: ['shop-target'] }]);

    expect(rights.role).toBe('viewer');
    expect(rights.graphs).toEqual([{ id: 'shop', role: 'editor' }]);
  });

  test.each<OrganizationRole>(['namespace-admin', 'graph-admin'])(
    'A developer of the organization who has %s on one graph is an admin there and an editor elsewhere',
    (role) => {
      const rights = rightsOf([{ role: 'organization-developer' }, { role, resources: ['shop-target'] }]);

      expect(rights.role).toBe('editor');
      expect(rights.graphs).toEqual([{ id: 'shop', role: 'admin' }]);
    },
  );

  test('A role for Hub on one graph takes nothing from the same role for everything in another group', () => {
    const groups = [
      createTestGroup({ role: 'hub-admin' }),
      createTestGroup({ role: 'hub-admin', resources: ['shop-target'] }),
    ];

    const rights = hubRights({ groups, graphs, namespaceIds: [], namespaceAccess: { kind: 'all' } });

    expect(rights.role).toBe('admin');
  });

  test('A role of Cosmo is narrowed by a second rule, as in Cosmo itself', () => {
    const rights = rightsOf([{ role: 'graph-viewer' }, { role: 'graph-viewer', resources: ['shop-target'] }]);

    expect(rights.graphs).toEqual([{ id: 'shop', role: 'viewer' }]);
  });

  test('A role for one graph that is lower than the role for the organization changes nothing', () => {
    const rights = rightsOf([{ role: 'organization-developer' }, { role: 'graph-viewer', resources: ['shop-target'] }]);

    expect(rights.role).toBe('editor');
    expect(rights.graphs).toEqual([]);
  });

  test('The graphs of a namespace that the way of signing in shuts out are hidden, also from an admin', () => {
    const rights = rightsOf([{ role: 'organization-admin' }], {
      kind: 'restricted',
      namespaceIds: new Set(['staging']),
    });

    expect(rights).toMatchObject({ role: 'admin', hiddenGraphs: ['shop', 'blog'], hiddenNamespaces: ['production'] });
  });

  test('A role for a graph gives nothing when the way of signing in shuts the graph out', () => {
    const rights = rightsOf([{ role: 'graph-admin', resources: ['shop-target'] }], { kind: 'none' });

    expect(rights).toMatchObject({ graphs: [], namespaces: [], hiddenGraphs: ['shop', 'blog', 'lab'] });
  });
});
