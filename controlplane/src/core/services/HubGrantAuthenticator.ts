import { createHash, timingSafeEqual } from 'node:crypto';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { subDays } from 'date-fns';
import { and, eq, inArray } from 'drizzle-orm';
import { PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import { z } from 'zod';
import type { HubGrantGraphs } from '../../db/models.js';
import * as schema from '../../db/schema.js';
import type { AuthContext } from '../../types/index.js';
import { hubGrantHeader, hubOrganizationHeader, hubServiceSecretHeader } from '../constants.js';
import { AuthenticationError, UnauthorizedError } from '../errors/errors.js';
import { endOf, HubGrantRepository, type HubGrantWithOwner } from '../repositories/HubGrantRepository.js';
import { traced } from '../tracing.js';
import type { HubAccess, HubEntry, HubPerson } from './HubAccess.js';
import { isAllowedForGrant, isAllowedForService, isConnecting } from './HubGrantCalls.js';
import { RBACEvaluator } from './RBACEvaluator.js';

const maxDaysSinceSignIn = 30;

export type HubGrantCredential = { kind: 'agent'; secret: string } | { kind: 'work'; id: string };

/** Hub itself, without a person, for one organization. */
type HubServiceCredential = { kind: 'service'; organizationId: string };

export type HubCredential = HubGrantCredential | HubServiceCredential;

export type UsableHubGrant = HubGrantWithOwner['grant'] & {
  person: HubPerson;
};

export function bearerToken(headers: Headers): string | undefined {
  return headers.get('authorization')?.replace(/^bearer\s+/i, '') || undefined;
}

export function readHubGrantCredential(headers: Headers): HubGrantCredential | undefined {
  const token = bearerToken(headers);
  if (token) {
    return /^(wg|hub)_/.test(token) ? { kind: 'agent', secret: token } : undefined;
  }

  const id = headers.get(hubGrantHeader);
  return id ? { kind: 'work', id } : undefined;
}

export function readHubCredential(headers: Headers): HubCredential | undefined {
  const organizationId = headers.get(hubOrganizationHeader);
  return organizationId === null ? readHubGrantCredential(headers) : { kind: 'service', organizationId };
}

const digest = (value: string) => createHash('sha256').update(value).digest();

export function isHubServiceSecret(expected: string | undefined, given: string | null | undefined): boolean {
  if (!expected || !given) {
    return false;
  }

  return timingSafeEqual(digest(expected), digest(given));
}

export function hasRecentSignIn(lastSignedInAt: Date | null | undefined): boolean {
  return !!lastSignedInAt && lastSignedInAt > subDays(new Date(), maxDaysSinceSignIn);
}

@traced
export class HubGrantAuthenticator {
  private grantRepo: HubGrantRepository;

  constructor(
    private db: PostgresJsDatabase<typeof schema>,
    private hubAccess: HubAccess,
    private serviceSecret: string | undefined,
  ) {
    this.grantRepo = new HubGrantRepository(db);
  }

  public isCallOfHub(headers: Headers): boolean {
    return isHubServiceSecret(this.serviceSecret, headers.get(hubServiceSecretHeader));
  }

  public async authenticate(
    headers: Headers,
    credential: HubCredential,
    call: string | undefined,
  ): Promise<AuthContext> {
    if (!this.isCallOfHub(headers)) {
      throw notAuthenticated();
    }

    if (credential.kind === 'service') {
      if (['authorization', 'cookie', hubGrantHeader].some((name) => headers.has(name))) {
        throw notAuthenticated();
      }

      return this.authenticateService(credential, call);
    }

    const grant = await this.usableGrant(credential);
    if (!call || !isAllowedForGrant(grant, call)) {
      throw new UnauthorizedError();
    }

    const access = await this.hubAccess.enter(grant.person, grant.organizationId);
    if (!access.allowed || (isConnecting(call) && !access.rbac.isOrganizationAdmin)) {
      throw new UnauthorizedError();
    }

    return {
      auth: 'hub_grant',
      userId: grant.userId,
      userDisplayName: grant.person.email,
      organizationId: access.organization.id,
      organizationSlug: access.organization.slug,
      organizationDeactivated: false,
      loginMethod: access.loginMethod,
      rbac: await this.limitToGraphs(access, grant.graphs),
      hasStaffAccess: false,
      isActingAsStaff: false,
      agentName: grant.name ?? undefined,
      isAgent: grant.isAgent,
    };
  }

  private async authenticateService(
    { organizationId }: HubServiceCredential,
    call: string | undefined,
  ): Promise<AuthContext> {
    if (!call || !isAllowedForService(call) || !z.guid().safeParse(organizationId).success) {
      throw new UnauthorizedError();
    }

    const [organization] = await this.db
      .select({
        id: schema.organizations.id,
        slug: schema.organizations.slug,
        isDeactivated: schema.organizations.isDeactivated,
      })
      .from(schema.organizations)
      .where(eq(schema.organizations.id, organizationId));
    if (!organization || organization.isDeactivated) {
      throw new UnauthorizedError();
    }

    return {
      auth: 'hub_service',
      userId: '',
      userDisplayName: 'Hub',
      organizationId: organization.id,
      organizationSlug: organization.slug,
      organizationDeactivated: false,
      rbac: new RBACEvaluator([
        {
          groupId: 'hub-service',
          name: 'Hub',
          description: 'What Hub may do without a person',
          builtin: true,
          kcGroupId: null,
          rules: [
            { role: 'organization-viewer', namespaces: [], resources: [] },
            { role: 'hub-editor', namespaces: [], resources: [] },
          ],
        },
      ]),
      hasStaffAccess: false,
      isActingAsStaff: false,
    };
  }

  public async usableGrant(credential: HubGrantCredential): Promise<UsableHubGrant> {
    const found = await this.find(credential);
    if (!found || endOf(found.grant) || !hasRecentSignIn(found.owner.lastSignedInAt)) {
      throw notAuthenticated();
    }

    const { grant, owner } = found;
    if (grant.parentId) {
      const parent = await this.grantRepo.agentById(grant.parentId);
      if (!parent || endOf(parent.grant)) {
        throw notAuthenticated();
      }
    }

    await this.grantRepo.markUsed(grant.id);

    return {
      ...grant,
      person: {
        userId: grant.userId,
        email: owner.email,
        fullName: grant.userFullName,
        idpAlias: grant.idpAlias,
      },
    };
  }

  public async find(credential: HubGrantCredential) {
    if (credential.kind === 'agent') {
      return await this.grantRepo.agentBySecret(credential.secret);
    }

    return z.guid().safeParse(credential.id).success ? await this.grantRepo.workById(credential.id) : undefined;
  }

  private async limitToGraphs(access: HubEntry, limit: HubGrantGraphs): Promise<RBACEvaluator> {
    const { organization, rbac } = access;
    if (limit.kind === 'all') {
      return rbac;
    }

    const hubGraphIds = limit.graphs.map((graph) => graph.hubGraphId);
    const graphs =
      hubGraphIds.length === 0
        ? []
        : await this.db
            .selectDistinct({
              id: schema.federatedGraphs.id,
              targetId: schema.targets.id,
              namespaceId: schema.targets.namespaceId,
            })
            .from(schema.hubGraphLinks)
            .innerJoin(schema.federatedGraphs, eq(schema.federatedGraphs.id, schema.hubGraphLinks.federatedGraphId))
            .innerJoin(schema.targets, eq(schema.targets.id, schema.federatedGraphs.targetId))
            .where(
              and(
                eq(schema.hubGraphLinks.organizationId, organization.id),
                eq(schema.targets.organizationId, organization.id),
                inArray(schema.hubGraphLinks.hubGraphId, hubGraphIds),
              ),
            );
    const readable = graphs.filter((graph) => rbac.hasFederatedGraphReadAccess(graph));
    const editable = graphs.filter((graph) => rbac.hasHubEditAccess(graph));
    const subgraphs =
      graphs.length === 0
        ? []
        : await this.db
            .selectDistinct({ targetId: schema.targets.id, namespaceId: schema.targets.namespaceId })
            .from(schema.subgraphsToFederatedGraph)
            .innerJoin(schema.subgraphs, eq(schema.subgraphs.id, schema.subgraphsToFederatedGraph.subgraphId))
            .innerJoin(schema.targets, eq(schema.targets.id, schema.subgraphs.targetId))
            .where(
              inArray(
                schema.subgraphsToFederatedGraph.federatedGraphId,
                graphs.map((graph) => graph.id),
              ),
            );

    const limits = [
      { role: 'graph-viewer' as const, targets: readable },
      {
        role: 'subgraph-viewer' as const,
        targets: subgraphs.filter((subgraph) => rbac.hasSubGraphReadAccess(subgraph)),
      },
      { role: 'hub-editor' as const, targets: editable },
    ];
    const reachable = limits.flatMap(({ targets }) => targets);

    return new RBACEvaluator(
      [
        {
          groupId: 'hub-grant',
          name: 'Hub grant',
          description: 'The graphs of a grant',
          builtin: true,
          kcGroupId: null,
          rules: limits
            .filter(({ targets }) => targets.length > 0)
            .map(({ role, targets }) => ({
              role,
              namespaces: [],
              resources: targets.map((target) => target.targetId),
            })),
        },
      ],
      undefined,
      /* isApiKey */ false,
      reachable.length === 0
        ? { kind: 'none' }
        : { kind: 'restricted', namespaceIds: new Set(reachable.map((target) => target.namespaceId)) },
    );
  }
}

function notAuthenticated() {
  return new AuthenticationError(EnumStatusCode.ERROR_NOT_AUTHENTICATED, 'Not authenticated');
}
