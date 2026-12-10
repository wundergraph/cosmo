import { HandlerContext } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  GetProposalChecksRequest,
  GetProposalChecksResponse,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { OrganizationRepository } from '../../repositories/OrganizationRepository.js';
import { ProposalRepository } from '../../repositories/ProposalRepository.js';
import type { RouterOptions } from '../../routes.js';
import { clamp, enrichLogger, getLogger, handleError, validateDateRanges } from '../../util.js';
import { FederatedGraphRepository } from '../../repositories/FederatedGraphRepository.js';
import type { PlainMessage } from '../../../types/index.js';
import { UnauthorizedError } from '../../errors/errors.js';

export function getProposalChecks(
  opts: RouterOptions,
  req: GetProposalChecksRequest,
  ctx: HandlerContext,
): Promise<PlainMessage<GetProposalChecksResponse>> {
  let logger = getLogger(ctx, opts.logger);

  return handleError<PlainMessage<GetProposalChecksResponse>>(ctx, logger, async () => {
    const authContext = await opts.authenticator.authenticate(ctx.requestHeader);
    logger = enrichLogger(ctx, logger, authContext);

    const proposalRepo = new ProposalRepository(opts.db, authContext.organizationId);
    const orgRepo = new OrganizationRepository(logger, opts.db, opts.billingDefaultPlanId);
    const federatedGraphRepo = new FederatedGraphRepository(logger, opts.db, authContext.organizationId);

    // Check if the proposal exists
    const proposal = await proposalRepo.ById(req.proposalId);
    if (!proposal) {
      return {
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: `Proposal with ID ${req.proposalId} not found`,
        },
        checks: [],
        totalChecksCount: 0,
      };
    }

    const federatedGraph = await federatedGraphRepo.byId(proposal.proposal.federatedGraphId);
    if (!federatedGraph) {
      return {
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: `Federated graph of the proposal not found`,
        },
        checks: [],
        totalChecksCount: 0,
      };
    }

    if (!authContext.rbac.hasFederatedGraphReadAccess(federatedGraph)) {
      throw new UnauthorizedError();
    }

    const breakingChangeRetention = await orgRepo.getEffectiveFeature({
      organizationId: authContext.organizationId,
      featureId: 'breaking-change-retention',
    });

    const { dateRange } = validateDateRanges({
      limit: breakingChangeRetention.limit,
      dateRange: {
        start: req.startDate,
        end: req.endDate,
      },
    });

    if (!dateRange) {
      return {
        response: {
          code: EnumStatusCode.ERR,
          details: 'Invalid date range',
        },
        checks: [],
        totalChecksCount: 0,
      };
    }

    // default to 10 if no limit is provided
    req.limit = clamp(req.limit || 10, 1, 50);
    req.offset = clamp(req.offset || 0, 0, 500_000);

    // Get checks for the proposal
    const { checks, checksCount } = await proposalRepo.getChecksByProposalId({
      proposalId: req.proposalId,
      federatedGraphId: proposal.proposal.federatedGraphId,
      limit: req.limit,
      offset: req.offset,
      startDate: dateRange?.start,
      endDate: dateRange?.end,
      organizationId: authContext.organizationId,
    });

    return {
      response: {
        code: EnumStatusCode.OK,
      },
      checks,
      totalChecksCount: checksCount,
    };
  });
}
