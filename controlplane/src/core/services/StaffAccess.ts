import type { AuthContext } from '../../types/index.js';
import { OrganizationGroupRepository } from '../repositories/OrganizationGroupRepository.js';
import { traced } from '../tracing.js';

/**
 * Staff access lets WunderGraph staff reach every organization. It is granted by membership of one group in the
 * WunderGraph organization, so admins of that organization decide who has it and the audit log records each change.
 * Every check for staff access goes through here, so the rule lives in one place.
 */
@traced
export class StaffAccess {
  constructor(
    private groupRepo: OrganizationGroupRepository,
    private groupId: string | undefined,
  ) {}

  /**
   * API keys never have staff access, even when they belong to the staff access group's organization, so that a
   * leaked CI key cannot reach every organization.
   */
  public hasStaffAccess(actor: { auth: AuthContext['auth']; userId: string | undefined }): Promise<boolean> {
    if (!this.groupId || actor.auth === 'api_key' || !actor.userId) {
      return Promise.resolve(false);
    }

    return this.groupRepo.isActiveMember({ groupId: this.groupId, userId: actor.userId });
  }
}
