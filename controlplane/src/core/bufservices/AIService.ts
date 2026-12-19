import { ServiceImpl } from '@connectrpc/connect';
import { AIService } from '@wundergraph/cosmo-connect/dist/ai/v1/ai_pb';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import * as z from 'zod';
import { UnauthorizedError } from '../errors/errors.js';
import { FederatedGraphRepository } from '../repositories/FederatedGraphRepository.js';
import type { RouterOptions } from '../routes.js';
import { PromptToQueryService } from '../services/PromptToQueryService.js';
import { enrichLogger, getLogger, handleError } from '../util.js';
import { hasGraphToken } from '../services/Authentication.js';

export default function (opts: RouterOptions): Partial<ServiceImpl<typeof AIService>> {
  return {
    generateQuery(req, ctx) {
      let logger = getLogger(ctx, opts.logger);
      return handleError(ctx, logger, async () => {
        /*
         * To prevent double authentication check, and that we don't get an error when the bearer token is an API key,
         * we pre-check whether the requested header contains a valid graph token.
         */
        const authContext = hasGraphToken(ctx.requestHeader)
          ? await opts.authenticator.authenticateRouter(ctx.requestHeader)
          : await opts.authenticator.authenticate(ctx.requestHeader);

        logger = enrichLogger(ctx, logger, authContext);
        if (!opts.promptToQueryClient) {
          return {
            response: {
              code: EnumStatusCode.ERR,
              details: 'The Prompt to Query service have not been configured',
            },
          };
        }

        let federatedGraphId: string;
        if ('federatedGraphId' in authContext) {
          // The graph token of a router names its graph.
          federatedGraphId = authContext.federatedGraphId;
        } else {
          // A user must name the graph, and must be able to read it.
          const requestedGraphId = z.string().uuid().safeParse(req.federatedGraphId);
          if (!requestedGraphId.success) {
            return {
              response: {
                code: EnumStatusCode.ERR_BAD_REQUEST,
                details: 'The federated graph ID is required',
              },
            };
          }

          const fedRepo = new FederatedGraphRepository(logger, opts.db, authContext.organizationId);
          const federatedGraph = await fedRepo.byId(requestedGraphId.data);
          if (!federatedGraph) {
            return {
              response: {
                code: EnumStatusCode.ERR_NOT_FOUND,
                details: 'The requested federated graph was not found',
              },
            };
          }

          if (!authContext.rbac.hasFederatedGraphReadAccess(federatedGraph)) {
            throw new UnauthorizedError();
          }

          federatedGraphId = federatedGraph.id;
        }

        const promptToQueryService = new PromptToQueryService(
          opts.db,
          logger,
          opts.promptToQueryClient,
          authContext.organizationId,
          opts.billingDefaultPlanId,
        );

        return promptToQueryService.generateQuery(federatedGraphId, req.version, req.prompt, ctx.signal);
      });
    },
  };
}
