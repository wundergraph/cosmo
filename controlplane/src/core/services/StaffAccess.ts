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
  // How the staff member signed in, as the WunderGraph organization sees it.
  loginMethod: LoginMethod;
};

/**
 * Staff access lets WunderGraph staff act in every organization. It is granted by membership of one group
 * in the WunderGraph organization, so admins of that organization decide who has it and the audit log records each
 * change. Every check for staff access goes through here, so the rule lives in one place.
 */
@traced
export class StaffAccess {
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
   * organization allows, and not through another organization's SSO, because staff access applies in organizations
   * whose own login rules are skipped for staff.
   */
  public async staffMembership(actor: {
    auth: AuthContext['auth'];
    userId: string | undefined;
    idpAlias: string | null | undefined;
  }): Promise<StaffMembership | undefined> {
    if (!this.groupId || actor.auth === 'api_key' || !actor.userId) {
      return undefined;
    }

    const membership = await this.deps.groupRepo.activeMembership({ groupId: this.groupId, userId: actor.userId });
    if (!membership) {
      return undefined;
    }

    const [{ loginMethod, isAllowed }, wunderGraphOrganizationGroups] = await Promise.all([
      resolveLogin(this.deps, { organizationId: membership.organizationId, idpAlias: actor.idpAlias }),
      this.deps.orgRepo.getOrganizationMemberGroups({
        organizationID: membership.organizationId,
        userID: actor.userId,
      }),
    ]);
    // An alias the WunderGraph organization doesn't know reads as a password login, but it is another organization's
    // SSO, which the WunderGraph organization's rules cannot vouch for.
    const isSignedInThroughAnotherOrganization = Boolean(actor.idpAlias) && loginMethod.type === 'password';
    if (!isAllowed || isSignedInThroughAnotherOrganization) {
      return undefined;
    }

    const staffOrganizationRbac = new RBACEvaluator(wunderGraphOrganizationGroups, actor.userId);

    let role: StaffRole = 'organization-viewer';
    if (staffOrganizationRbac.isOrganizationAdmin) {
      role = 'organization-admin';
    } else if (staffOrganizationRbac.isOrganizationAdminOrDeveloper) {
      role = 'organization-developer';
    }

    return { role, wunderGraphOrganizationId: membership.organizationId, loginMethod };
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
