import { HandlerContext } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  ListAllOrganizationsRequest,
  ListAllOrganizationsResponse,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { UnauthorizedError } from '../../errors/errors.js';
import { OrganizationRepository } from '../../repositories/OrganizationRepository.js';
import type { RouterOptions } from '../../routes.js';
import { enrichLogger, getLogger, handleError, normalizePagination } from '../../util.js';
import type { PlainMessage } from '../../../types/index.js';

export function listAllOrganizations(
  opts: RouterOptions,
  req: ListAllOrganizationsRequest,
  ctx: HandlerContext,
): Promise<PlainMessage<ListAllOrganizationsResponse>> {
  let logger = getLogger(ctx, opts.logger);

  return handleError<PlainMessage<ListAllOrganizationsResponse>>(ctx, logger, async () => {
    const authContext = await opts.authenticator.authenticate(ctx.requestHeader);
    logger = enrichLogger(ctx, logger, authContext);

    // The staff gate opens every read to staff by its name, so this is what keeps the RPC to staff.
    if (!authContext.hasStaffAccess) {
      throw new UnauthorizedError();
    }

    const orgRepo = new OrganizationRepository(logger, opts.db, opts.billingDefaultPlanId);
    const { limit, offset } = normalizePagination({ limit: req.pagination?.limit, offset: req.pagination?.offset });
    const { organizations, totalCount } = await orgRepo.listAll({ limit, offset, query: req.query });

    return {
      response: { code: EnumStatusCode.OK },
      organizations: organizations.map((org) => ({
        id: org.id,
        slug: org.slug,
        name: org.name,
        createdAt: org.createdAt,
        plan: org.plan,
        memberCount: org.activeMemberCount,
        deactivation: org.deactivation,
        deletion: org.deletion,
      })),
      totalCount,
    };
  });
}
