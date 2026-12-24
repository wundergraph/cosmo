import type { OrganizationRole } from '../../db/models.js';
import type { NamespaceAccess, OrganizationGroupDTO } from '../../types/index.js';
import { isNamespaceAllowed } from '../util.js';

export type HubRole = 'admin' | 'editor' | 'viewer';

type Rule = OrganizationGroupDTO['rules'][number];

type Group = Pick<OrganizationGroupDTO, 'rules'>;

export type GraphTarget = { targetId: string; namespaceId: string };

export type HubRights = {
  role: HubRole | undefined;
  graphs: { id: string; role: HubRole }[];
  namespaces: { id: string; role: HubRole }[];
  hiddenGraphs: string[];
  hiddenNamespaces: string[];
};

const hubRoles: Record<OrganizationRole, { role: HubRole; reach: 'organization' | 'graphs' | 'rule' } | undefined> = {
  'organization-admin': { role: 'admin', reach: 'organization' },
  'organization-developer': { role: 'editor', reach: 'organization' },
  'organization-viewer': { role: 'viewer', reach: 'organization' },
  'organization-apikey-manager': undefined,
  'namespace-admin': { role: 'editor', reach: 'graphs' },
  'namespace-viewer': { role: 'viewer', reach: 'graphs' },
  'graph-admin': { role: 'editor', reach: 'graphs' },
  'graph-viewer': { role: 'viewer', reach: 'graphs' },
  'subgraph-admin': undefined,
  'subgraph-publisher': undefined,
  'subgraph-checker': undefined,
  'subgraph-viewer': undefined,
  'subgraph-check-approver': undefined,
  'hub-admin': { role: 'admin', reach: 'rule' },
  'hub-editor': { role: 'editor', reach: 'rule' },
  'hub-viewer': { role: 'viewer', reach: 'rule' },
};

const ranks: Record<HubRole, number> = { viewer: 1, editor: 2, admin: 3 };

const rankOf = (role: HubRole | undefined) => (role ? ranks[role] : 0);

const highest = (roles: HubRole[]): HubRole | undefined => roles.toSorted((a, b) => rankOf(b) - rankOf(a))[0];

export function isHubOnlyRole(role: OrganizationRole): boolean {
  return role === 'hub-admin' || role === 'hub-editor' || role === 'hub-viewer';
}

export const isForEverything = (scope: Omit<Rule, 'role'>): boolean =>
  scope.namespaces.length === 0 && scope.resources.length === 0;

type Reach = { role: HubRole; isOrganizationWide: boolean; isUnlimited: boolean; rule: Omit<Rule, 'role'> };

function reachesOf(groups: Group[]): Reach[] {
  const rulesByRole = Object.groupBy(
    groups.flatMap((group) => group.rules),
    (rule) => rule.role,
  );

  return Object.entries(rulesByRole).flatMap(([name, rules]) => {
    const hubRole = hubRoles[name as OrganizationRole];
    if (!hubRole) {
      return [];
    }

    const namespaces = rules.flatMap((rule) => rule.namespaces);
    const resources = rules.flatMap((rule) => rule.resources);
    const isUnlimited = isHubOnlyRole(name as OrganizationRole)
      ? rules.some((rule) => isForEverything(rule))
      : isForEverything({ namespaces, resources });
    return [
      {
        role: hubRole.role,
        isOrganizationWide: hubRole.reach === 'organization' || (hubRole.reach === 'rule' && isUnlimited),
        isUnlimited,
        rule: { namespaces, resources },
      },
    ];
  });
}

function roleForGraph(reaches: Reach[], graph: GraphTarget): HubRole | undefined {
  return highest(
    reaches
      .filter(
        ({ isOrganizationWide, isUnlimited, rule }) =>
          isOrganizationWide ||
          isUnlimited ||
          rule.namespaces.includes(graph.namespaceId) ||
          rule.resources.includes(graph.targetId),
      )
      .map(({ role }) => role),
  );
}

function roleForNamespace(reaches: Reach[], namespaceId: string): HubRole | undefined {
  return highest(
    reaches
      .filter(
        ({ isOrganizationWide, isUnlimited, rule }) =>
          isOrganizationWide || isUnlimited || rule.namespaces.includes(namespaceId),
      )
      .map(({ role }) => role),
  );
}

export function hubRoleForGraph(input: {
  groups: Group[];
  namespaceAccess: NamespaceAccess;
  graph: GraphTarget;
}): HubRole | undefined {
  if (!isNamespaceAllowed(input.namespaceAccess, input.graph.namespaceId)) {
    return undefined;
  }

  return roleForGraph(reachesOf(input.groups), input.graph);
}

export function hubRights(input: {
  groups: Group[];
  namespaceAccess: NamespaceAccess;
  graphs: (GraphTarget & { id: string })[];
  namespaceIds: string[];
}): HubRights {
  const reaches = reachesOf(input.groups);
  const role = highest(reaches.filter((reach) => reach.isOrganizationWide).map((reach) => reach.role));
  const isShown = (namespaceId: string) => isNamespaceAllowed(input.namespaceAccess, namespaceId);
  const beyondOrganization = (id: string, itemRole: HubRole | undefined) =>
    itemRole && rankOf(itemRole) > rankOf(role) ? [{ id, role: itemRole }] : [];

  return {
    role,
    graphs: input.graphs
      .filter((graph) => isShown(graph.namespaceId))
      .flatMap((graph) => beyondOrganization(graph.id, roleForGraph(reaches, graph))),
    namespaces: input.namespaceIds
      .filter((id) => isShown(id))
      .flatMap((id) => beyondOrganization(id, roleForNamespace(reaches, id))),
    hiddenGraphs: input.graphs.filter((graph) => !isShown(graph.namespaceId)).map((graph) => graph.id),
    hiddenNamespaces: input.namespaceIds.filter((id) => !isShown(id)),
  };
}
