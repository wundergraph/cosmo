import type { ServiceImpl } from '@connectrpc/connect';
import type { PlatformService } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { lru } from 'tiny-lru';
import type { AuthContext, LoginMethod, OrganizationGroupDTO } from '../../types/index.js';
import { OrganizationGroupRepository } from '../repositories/OrganizationGroupRepository.js';
import { OrganizationRepository } from '../repositories/OrganizationRepository.js';
import { OidcRepository } from '../repositories/OidcRepository.js';
import { OrganizationLoginMethodRepository } from '../repositories/OrganizationLoginMethodRepository.js';
import { traced } from '../tracing.js';
import { resolveLogin } from '../util.js';
import { RBACEvaluator } from './RBACEvaluator.js';

export type StaffRole = 'organization-admin' | 'organization-developer' | 'organization-viewer';

export type StaffMembership = {
  role: StaffRole;
  wunderGraphOrganizationId: string;
  wunderGraphOrganizationGroups: Omit<OrganizationGroupDTO, 'membersCount' | 'apiKeysCount'>[];
  // How the staff member signed in, as the WunderGraph organization sees it.
  loginMethod: LoginMethod;
};

// Removing someone from the staff access group takes effect within this time, as for a cached web session.
const staffMembershipCacheTtl = 30 * 1000;

/**
 * Staff access lets WunderGraph staff act in every organization. It is granted by membership of one group
 * in the WunderGraph organization, so admins of that organization decide who has it and the audit log records each
 * change. Every check for staff access goes through here, so the rule lives in one place.
 */
@traced
export class StaffAccess {
  // Keyed by user and IdP alias. Holds misses too, so most users, who aren't staff, are only looked up once.
  #cache = lru<{ staffMembership: StaffMembership | undefined }>(1000, staffMembershipCacheTtl);
  #wunderGraphOrganizationId: string | undefined;

  constructor(
    private deps: {
      groupRepo: OrganizationGroupRepository;
      orgRepo: OrganizationRepository;
      oidcRepo: OidcRepository;
      orgLoginMethodRepo: OrganizationLoginMethodRepository;
    },
    private groupId: string | undefined,
  ) {}

  /**
   * The role a staff member has in every organization, and the organization that grants it, or undefined when the
   * actor doesn't have staff access.
   *
   * API keys never have staff access, even when they belong to the WunderGraph organization, so that a leaked CI key
   * cannot reach every organization. The actor must also have signed in with a login method the WunderGraph
   * organization allows, because staff access applies in organizations whose own login rules are skipped for staff.
   */
  public async staffMembership(actor: {
    auth: AuthContext['auth'];
    userId: string | undefined;
    idpAlias: string | null | undefined;
  }): Promise<StaffMembership | undefined> {
    if (!this.groupId || actor.auth === 'api_key' || !actor.userId) {
      return undefined;
    }

    const cacheKey = `${actor.userId}:${actor.idpAlias ?? ''}`;
    const cached = this.#cache.get(cacheKey);
    if (cached) {
      return cached.staffMembership;
    }

    const staffMembership = await this.lookUpStaffMembership(this.groupId, actor.userId, actor.idpAlias);
    this.#cache.set(cacheKey, { staffMembership });
    return staffMembership;
  }

  private async lookUpStaffMembership(
    groupId: string,
    userId: string,
    idpAlias: string | null | undefined,
  ): Promise<StaffMembership | undefined> {
    const membership = await this.deps.groupRepo.activeMembership({ groupId, userId });
    if (!membership) {
      return undefined;
    }

    const [{ loginMethod, isAllowed }, wunderGraphOrganizationGroups] = await Promise.all([
      resolveLogin(this.deps, {
        organizationId: membership.organizationId,
        idpAlias,
        refusesOtherOrganizationsSso: true,
      }),
      this.deps.orgRepo.getOrganizationMemberGroups({ organizationID: membership.organizationId, userID: userId }),
    ]);
    if (!isAllowed) {
      return undefined;
    }

    const staffOrganizationRbac = new RBACEvaluator(wunderGraphOrganizationGroups, userId);

    let role: StaffRole = 'organization-viewer';
    if (staffOrganizationRbac.isOrganizationAdmin) {
      role = 'organization-admin';
    } else if (staffOrganizationRbac.isOrganizationAdminOrDeveloper) {
      role = 'organization-developer';
    }

    return { role, wunderGraphOrganizationId: membership.organizationId, wunderGraphOrganizationGroups, loginMethod };
  }

  /**
   * Whether the organization owns the staff access group. Its login rules decide who has staff access, so it refuses
   * sign-ins through another organization's SSO, which it cannot vouch for.
   */
  public async isWunderGraphOrganization(organizationId: string): Promise<boolean> {
    if (!this.groupId) {
      return false;
    }

    // The staff access group doesn't move between organizations, so once found it is looked up only once.
    this.#wunderGraphOrganizationId ??= await this.deps.groupRepo.organizationIdOf(this.groupId);
    return this.#wunderGraphOrganizationId === organizationId;
  }
}

/**
 * Staff act only as staff everywhere but the WunderGraph organization, where they are ordinary members. Acting as
 * staff replaces any membership of their own and skips the organization's login-method rules.
 */
export function isActingAsStaff(staffMembership: StaffMembership | undefined, organizationId: string): boolean {
  return staffMembership !== undefined && staffMembership.wunderGraphOrganizationId !== organizationId;
}

/**
 * The group a staff member is treated as belonging to in an organization. It exists only in the auth context, so it
 * never shows up in the organization's own groups.
 */
export function staffGroup(role: StaffRole): Omit<OrganizationGroupDTO, 'membersCount' | 'apiKeysCount'> {
  return {
    groupId: `staff-${role}`,
    name: 'WunderGraph staff',
    description: 'Staff access to every organization',
    builtin: true,
    kcGroupId: null,
    rules: [{ role, namespaces: [], resources: [] }],
  };
}

/**
 * The changes staff may make in an organization while acting as staff. Anything else they can only read, so a new
 * RPC is closed to staff until it is added here.
 */
const staffWriteMethods = new Set<keyof ServiceImpl<typeof PlatformService>>([
  // Support requests about the organization itself.
  'updateOrganizationDetails',
  'updateOrganizationLoginMethods',
  'updateNamespaceLoginMethods',
  'deleteOrganization',
  'restoreOrganization',
  'deleteNamespace',
  'recomposeGraph',
  'recomposeFeatureFlag',
  // Switching on a feature the organization's plan doesn't include, such as for a trial.
  'updateFeatureSettings',
  // Cutting off access during an incident. These only remove access, so nothing outlives staff access.
  'deleteAPIKey',
  'deleteRouterToken',
  'removeOrganizationMember',
  'removeInvitation',
  'deleteOrganizationWebhookConfig',
  'deleteIntegration',
  'deleteAuditLogStreamConfig',
  // Reproducing a customer's problem without changing what they have built.
  'checkFederatedGraph',
  'testAuditLogStreamConfig',
]);

/**
 * RPCs that act on the caller's own account rather than the organization the request is sent from, so staff can call
 * them whichever organization they have open.
 */
const ownAccountMethods = new Set<keyof ServiceImpl<typeof PlatformService>>([
  'createOrganization',
  'acceptOrDeclineInvitation',
  'deleteUser',
  'initializeCosmoUser',
]);

/**
 * Whether staff acting as staff may call a platform RPC, by its method name. Reads are recognised by the naming
 * convention every platform RPC follows: getX, listX, isX and whoAmI.
 */
export function isAllowedWhileActingAsStaff(methodName: string): boolean {
  const method = methodName as keyof ServiceImpl<typeof PlatformService>;
  return (
    /^(get|list|is)[A-Z]/.test(methodName) ||
    methodName === 'whoAmI' ||
    staffWriteMethods.has(method) ||
    ownAccountMethods.has(method)
  );
}
