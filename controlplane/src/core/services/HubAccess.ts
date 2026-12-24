import { and, asc, eq } from 'drizzle-orm';
import { PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import * as schema from '../../db/schema.js';
import type { LoginMethod } from '../../types/index.js';
import { NamespaceLoginMethodRepository } from '../repositories/NamespaceLoginMethodRepository.js';
import { OidcRepository } from '../repositories/OidcRepository.js';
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

type Membership = Organization & { isDeactivated: boolean | null; queuedForDeletionAt: Date | null };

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

    return {
      ...entry,
      rights: hubRights({
        groups: entry.rbac.groups,
        namespaceAccess: entry.rbac.idpNamespaceAccess,
        graphs,
        namespaceIds: namespaces.map((namespace) => namespace.id),
      }),
    };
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
    if (membership.isDeactivated || (membership.queuedForDeletionAt && !(await this.isAdmin(person, membership.id)))) {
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
