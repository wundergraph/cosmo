import { and, asc, eq, sql } from 'drizzle-orm';
import { PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import * as schema from '../../db/schema.js';
import type { LoginMethod, OrganizationGroupDTO } from '../../types/index.js';
import { NamespaceLoginMethodRepository } from '../repositories/NamespaceLoginMethodRepository.js';
import { OidcRepository } from '../repositories/OidcRepository.js';
import { OrganizationGroupRepository } from '../repositories/OrganizationGroupRepository.js';
import { OrganizationLoginMethodRepository } from '../repositories/OrganizationLoginMethodRepository.js';
import { OrganizationRepository } from '../repositories/OrganizationRepository.js';
import { traced } from '../tracing.js';
import { resolveLogin } from '../util.js';
import { hubRights, type HubRights } from './HubRights.js';
import { RBACEvaluator } from './RBACEvaluator.js';
import type { StaffAccess } from './StaffAccess.js';

export type HubPerson = {
  userId: string;
  email: string;
  fullName: string;
  idpAlias: string | null;
};

export type HubRefusalReason = 'login_method' | 'deactivated' | 'not_a_member';

type Organization = { id: string; slug: string; name: string };

type Refusal = { allowed: false; reason: HubRefusalReason };

export type HubOrganization = Organization & ({ allowed: true } | Refusal);

export type HubEntry = {
  allowed: true;
  organization: Organization;
  loginMethod: LoginMethod;
  rbac: RBACEvaluator;
};

export type HubOrganizationAccess = HubEntry & { rights: HubRights };

export type HubMemberRights = Pick<HubRights, 'role' | 'graphs' | 'namespaces'> & {
  memberIds: string[];
  isOrganizationAdmin: boolean;
};

type OrganizationState = { isDeactivated: boolean | null; queuedForDeletionAt: Date | null };

type Membership = Organization & OrganizationState;

const isClosed = (organization: OrganizationState, isOrganizationAdmin: boolean) =>
  organization.isDeactivated || (organization.queuedForDeletionAt !== null && !isOrganizationAdmin);

const evaluatorOf = (groupIds: string[], rulesByGroupId: Map<string, OrganizationGroupDTO['rules']>) =>
  new RBACEvaluator(
    groupIds.map((groupId) => ({
      groupId,
      name: '',
      description: '',
      builtin: false,
      kcGroupId: null,
      rules: rulesByGroupId.get(groupId) ?? [],
    })),
  );

@traced
export class HubAccess {
  constructor(
    private db: PostgresJsDatabase<typeof schema>,
    private deps: {
      orgRepo: OrganizationRepository;
      oidcRepo: OidcRepository;
      orgLoginMethodRepo: OrganizationLoginMethodRepository;
      namespaceLoginMethodRepo: NamespaceLoginMethodRepository;
      staffAccess: StaffAccess;
    },
  ) {}

  public async organizationsOf(person: HubPerson): Promise<HubOrganization[]> {
    const memberships = await this.memberships({ userId: person.userId });

    return Promise.all(
      memberships.map(async ({ id, slug, name, ...state }) => {
        const login = await this.login(person, { id, slug, name, ...state });
        return login.allowed
          ? { id, slug, name, allowed: true as const }
          : { id, slug, name, allowed: false as const, reason: login.reason };
      }),
    );
  }

  public async enter(person: HubPerson, organizationId: string): Promise<HubEntry | Refusal> {
    const [membership] = await this.memberships({ userId: person.userId, organizationId });
    if (!membership) {
      return { allowed: false, reason: 'not_a_member' };
    }

    const login = await this.login(person, membership);
    if (!login.allowed) {
      return login;
    }

    const [groups, namespaceAccess] = await Promise.all([
      this.deps.orgRepo.getOrganizationMemberGroups({ organizationID: organizationId, userID: person.userId }),
      this.deps.namespaceLoginMethodRepo.allowedNamespaces({ organizationId, loginMethod: login.loginMethod }),
    ]);

    return {
      allowed: true,
      organization: { id: membership.id, slug: membership.slug, name: membership.name },
      loginMethod: login.loginMethod,
      rbac: new RBACEvaluator(groups, person.userId, /* isApiKey */ false, namespaceAccess),
    };
  }

  public async accessTo(person: HubPerson, organizationId: string): Promise<HubOrganizationAccess | Refusal> {
    const entry = await this.enter(person, organizationId);
    if (!entry.allowed) {
      return entry;
    }

    return {
      ...entry,
      rights: hubRights({
        groups: entry.rbac.groups,
        namespaceAccess: entry.rbac.idpNamespaceAccess,
        ...(await this.graphsAndNamespaces(organizationId)),
      }),
    };
  }

  public async rightsOfMembers(organizationId: string): Promise<HubMemberRights[] | undefined> {
    const { organizations, organizationsMembers, organizationGroupMembers } = schema;
    const [organization] = await this.db
      .select({ isDeactivated: organizations.isDeactivated, queuedForDeletionAt: organizations.queuedForDeletionAt })
      .from(organizations)
      .where(eq(organizations.id, organizationId));
    if (!organization) {
      return undefined;
    }

    const [members, everything] = await Promise.all([
      this.db
        .select({
          userId: organizationsMembers.userId,
          groupIds: sql<string[]>`coalesce(
            json_agg(${organizationGroupMembers.groupId} order by ${organizationGroupMembers.groupId})
              filter (where ${organizationGroupMembers.groupId} is not null),
            '[]'
          )`,
        })
        .from(organizationsMembers)
        .leftJoin(organizationGroupMembers, eq(organizationGroupMembers.organizationMemberId, organizationsMembers.id))
        .where(and(eq(organizationsMembers.organizationId, organizationId), eq(organizationsMembers.active, true)))
        .groupBy(organizationsMembers.userId),
      this.graphsAndNamespaces(organizationId),
    ]);
    const rulesByGroupId = await new OrganizationGroupRepository(this.db).getRulesOfGroups([
      ...new Set(members.flatMap(({ groupIds }) => groupIds)),
    ]);

    const entries = new Map<string, HubMemberRights>();
    for (const sameGroups of Map.groupBy(members, ({ groupIds }) => groupIds.join(',')).values()) {
      const member = evaluatorOf(sameGroups[0].groupIds, rulesByGroupId);
      const { groups, isOrganizationAdmin } = isClosed(organization, member.isOrganizationAdmin)
        ? evaluatorOf([], rulesByGroupId)
        : member;
      const { role, graphs, namespaces } = hubRights({ groups, namespaceAccess: { kind: 'all' }, ...everything });
      const rights = { isOrganizationAdmin, role, graphs, namespaces };

      const key = JSON.stringify(rights);
      const entry = entries.get(key) ?? { memberIds: [], ...rights };
      entry.memberIds.push(...sameGroups.map(({ userId }) => userId));
      entries.set(key, entry);
    }

    return [...entries.values()];
  }

  private async graphsAndNamespaces(organizationId: string) {
    const [graphs, namespaces] = await Promise.all([
      this.db
        .select({
          id: schema.federatedGraphs.id,
          targetId: schema.targets.id,
          namespaceId: schema.targets.namespaceId,
        })
        .from(schema.federatedGraphs)
        .innerJoin(schema.targets, eq(schema.targets.id, schema.federatedGraphs.targetId))
        .where(eq(schema.targets.organizationId, organizationId))
        .orderBy(asc(schema.federatedGraphs.id)),
      this.db
        .select({ id: schema.namespaces.id })
        .from(schema.namespaces)
        .where(eq(schema.namespaces.organizationId, organizationId))
        .orderBy(asc(schema.namespaces.id)),
    ]);

    return { graphs, namespaceIds: namespaces.map((namespace) => namespace.id) };
  }

  private memberships(input: { userId: string; organizationId?: string }): Promise<Membership[]> {
    return this.db
      .select({
        id: schema.organizations.id,
        slug: schema.organizations.slug,
        name: schema.organizations.name,
        isDeactivated: schema.organizations.isDeactivated,
        queuedForDeletionAt: schema.organizations.queuedForDeletionAt,
      })
      .from(schema.organizationsMembers)
      .innerJoin(schema.organizations, eq(schema.organizations.id, schema.organizationsMembers.organizationId))
      .where(
        and(
          eq(schema.organizationsMembers.userId, input.userId),
          eq(schema.organizationsMembers.active, true),
          input.organizationId ? eq(schema.organizations.id, input.organizationId) : undefined,
        ),
      )
      .orderBy(asc(schema.organizations.createdAt), asc(schema.organizations.id))
      .execute();
  }

  private async login(
    person: HubPerson,
    membership: Membership,
  ): Promise<{ allowed: true; loginMethod: LoginMethod } | Refusal> {
    if (isClosed(membership, membership.queuedForDeletionAt !== null && (await this.isAdmin(person, membership.id)))) {
      return { allowed: false, reason: 'deactivated' };
    }

    const { loginMethod, isAllowed } = await resolveLogin(this.deps, {
      organizationId: membership.id,
      idpAlias: person.idpAlias,
      refusesOtherOrganizationsSso: await this.deps.staffAccess.isWunderGraphOrganization(membership.id),
    });
    return isAllowed ? { allowed: true, loginMethod } : { allowed: false, reason: 'login_method' };
  }

  private async isAdmin(person: HubPerson, organizationId: string): Promise<boolean> {
    const member = await this.deps.orgRepo.getOrganizationMember({
      organizationID: organizationId,
      userID: person.userId,
    });
    return member?.rbac.isOrganizationAdmin ?? false;
  }
}
