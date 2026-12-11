import { HandlerContext } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  CreateFederatedGraphTokenRequest,
  CreateFederatedGraphTokenResponse,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { PlainMessage } from '../../../types/index.js';
import { signGraphApiToken } from '../../crypto/graph-api-token.js';
import { AuditLogRepository, auditActorType } from '../../repositories/AuditLogRepository.js';
import { FederatedGraphRepository } from '../../repositories/FederatedGraphRepository.js';
import { DefaultNamespace } from '../../repositories/NamespaceRepository.js';
import type { RouterOptions } from '../../routes.js';
import { enrichLogger, getLogger, handleError } from '../../util.js';
import { UnauthorizedError } from '../../errors/errors.js';
import { OrganizationRepository } from '../../repositories/OrganizationRepository.js';

export function createFederatedGraphToken(
  opts: RouterOptions,
  req: CreateFederatedGraphTokenRequest,
  ctx: HandlerContext,
): Promise<PlainMessage<CreateFederatedGraphTokenResponse>> {
  let logger = getLogger(ctx, opts.logger);

  return handleError<PlainMessage<CreateFederatedGraphTokenResponse>>(ctx, logger, async () => {
    const authContext = await opts.authenticator.authenticate(ctx.requestHeader);
    logger = enrichLogger(ctx, logger, authContext);

    const fedGraphRepo = new FederatedGraphRepository(logger, opts.db, authContext.organizationId);
    const auditLogRepo = new AuditLogRepository(opts.db);

    req.namespace = req.namespace || DefaultNamespace;

    if (authContext.organizationDeactivated) {
      throw new UnauthorizedError();
    }

    const graph = await fedGraphRepo.byName(req.graphName, req.namespace);
    if (!graph) {
      return {
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: `Federated graph '${req.graphName}' not found`,
        },
        token: '',
      };
    }

    // check if the user is authorized to perform the action
    await opts.authorizer.authorize({
      db: opts.db,
      graph: {
        targetId: graph.targetId,
        targetType: 'federatedGraph',
      },
      headers: ctx.requestHeader,
      authContext,
    });

    const currToken = await fedGraphRepo.getRouterToken({
      federatedGraphId: graph.id,
      organizationId: authContext.organizationId,
      tokenName: req.tokenName,
    });
    if (currToken) {
      return {
        response: {
          code: EnumStatusCode.ERR_ALREADY_EXISTS,
          details: `Router token '${req.tokenName}' already exists`,
        },
        token: '',
      };
    }

    const orgRepo = new OrganizationRepository(logger, opts.db, opts.billingDefaultPlanId);
    const tokenValue = await signGraphApiToken(
      { orgRepo, jwtSecret: opts.jwtSecret },
      { userId: authContext.userId, organizationId: authContext.organizationId, federatedGraphId: graph.id },
    );

    const token = await fedGraphRepo.createToken({
      token: tokenValue,
      federatedGraphId: graph.id,
      tokenName: req.tokenName,
      createdBy: authContext.userId,
      organizationId: authContext.organizationId,
    });

    await auditLogRepo.addAuditLog({
      organizationId: authContext.organizationId,
      organizationSlug: authContext.organizationSlug,
      auditAction: 'graph_token.created',
      action: 'created',
      actorId: authContext.userId,
      targetId: graph.id,
      targetDisplayName: graph.name,
      targetType: 'federated_graph',
      actorDisplayName: authContext.userDisplayName,
      apiKeyName: authContext.apiKeyName,
      actorType: auditActorType(authContext),
      auditableDisplayName: token.name,
      auditableType: 'graph_token',
      targetNamespaceId: graph.namespaceId,
      targetNamespaceDisplayName: graph.namespace,
    });

    return {
      response: {
        code: EnumStatusCode.OK,
      },
      token: token.token,
    };
  });
}
