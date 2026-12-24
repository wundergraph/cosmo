import { HandlerContext, ServiceImpl } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { PlatformService } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import type { AuthContext } from '../../types/index.js';
import type { Authenticator } from '../services/Authentication.js';
import { readHubGrantCredential } from '../services/HubGrantAuthenticator.js';
import { isAllowedWhileActingAsStaff } from '../services/StaffAccess.js';
import { UnauthorizedError } from '../errors/errors.js';
import { handleError } from '../util.js';
import type { RouterOptions } from '../routes.js';
import { getAnalyticsView } from './analytics/getAnalyticsView.js';
import { getDashboardAnalyticsView } from './analytics/getDashboardAnalyticsView.js';
import { getFieldUsage } from './analytics/getFieldUsage.js';
import { getGraphFieldUsage } from './analytics/getGraphFieldUsage.js';
import { getGraphMetrics } from './analytics/getGraphMetrics.js';
import { getMetricsErrorRate } from './analytics/getMetricsErrorRate.js';
import { getOperationContent } from './analytics/getOperationContent.js';
import { getOrganizationRequestsCount } from './analytics/getOrganizationRequestsCount.js';
import { getSubgraphMetrics } from './analytics/getSubgraphMetrics.js';
import { getSubgraphMetricsErrorRate } from './analytics/getSubgraphMetricsErrorRate.js';
import { getTrace } from './analytics/getTrace.js';
import { createAPIKey } from './api-key/createAPIKey.js';
import { updateAPIKey } from './api-key/updateAPIKey.js';
import { deleteAPIKey } from './api-key/deleteAPIKey.js';
import { getAPIKeys } from './api-key/getAPIKeys.js';
import { createBillingPortalSession } from './billing/createBillingPortalSession.js';
import { createCheckoutSession } from './billing/createCheckoutSession.js';
import { getBillingPlans } from './billing/getBillingPlans.js';
import { getOrganizationBilling } from './billing/getOrganizationBilling.js';
import { upgradePlan } from './billing/upgradePlan.js';
import { computeCacheWarmerOperations } from './cache-warmer/computeCacheWarmerOperations.js';
import { configureCacheWarmer } from './cache-warmer/configureCacheWarmer.js';
import { getCacheWarmerConfig } from './cache-warmer/getCacheWarmerConfig.js';
import { getCacheWarmerOperations } from './cache-warmer/getCacheWarmerOperations.js';
import { pushCacheWarmerOperation } from './cache-warmer/pushCacheWarmerOperation.js';
import { createIgnoreOverridesForAllOperations } from './check/createIgnoreOverridesForAllOperations.js';
import { createOperationIgnoreAllOverride } from './check/createOperationIgnoreAllOverride.js';
import { createOperationOverrides } from './check/createOperationOverrides.js';
import { forceCheckSuccess } from './check/forceCheckSuccess.js';
import { getAllOverrides } from './check/getAllOverrides.js';
import { getCheckOperations } from './check/getCheckOperations.js';
import { getCheckSummary } from './check/getCheckSummary.js';
import { getChecksByFederatedGraphName } from './check/getChecksByFederatedGraphName.js';
import { getOperationOverrides } from './check/getOperationOverrides.js';
import { isGitHubAppInstalled } from './check/isGitHubAppInstalled.js';
import { removeOperationIgnoreAllOverride } from './check/removeOperationIgnoreAllOverride.js';
import { removeOperationOverrides } from './check/removeOperationOverrides.js';
import { toggleChangeOverridesForAllOperations } from './check/toggleChangeOverridesForAllOperations.js';
import { createContract } from './contract/createContract.js';
import { updateContract } from './contract/updateContract.js';
import { createFeatureFlag } from './feature-flag/createFeatureFlag.js';
import { deleteFeatureFlag } from './feature-flag/deleteFeatureFlag.js';
import { enableFeatureFlag } from './feature-flag/enableFeatureFlag.js';
import { getFeatureFlagByName } from './feature-flag/getFeatureFlagByName.js';
import { getFeatureFlags } from './feature-flag/getFeatureFlags.js';
import { getFeatureFlagsByFederatedGraph } from './feature-flag/getFeatureFlagsByFederatedGraph.js';
import { getFeatureFlagsInLatestCompositionByFederatedGraph } from './feature-flag/getFeatureFlagsInLatestCompositionByFederatedGraph.js';
import { getFeatureSubgraphs } from './feature-flag/getFeatureSubgraphs.js';
import { getFeatureSubgraphsByFederatedGraph } from './feature-flag/getFeatureSubgraphsByFederatedGraph.js';
import { getFeatureSubgraphsByFeatureFlag } from './feature-flag/getFeatureSubgraphsByFeatureFlag.js';
import { recomposeFeatureFlag } from './feature-flag/recomposeFeatureFlag.js';
import { updateFeatureFlag } from './feature-flag/updateFeatureFlag.js';
import { checkFederatedGraph } from './federated-graph/checkFederatedGraph.js';
import { createFederatedGraph } from './federated-graph/createFederatedGraph.js';
import { createFederatedGraphToken } from './federated-graph/createFederatedGraphToken.js';
import { deleteFederatedGraph } from './federated-graph/deleteFederatedGraph.js';
import { deleteRouterToken } from './federated-graph/deleteRouterToken.js';
import { generateRouterToken } from './federated-graph/generateRouterToken.js';
import { getCompositionDetails } from './federated-graph/getCompositionDetails.js';
import { getCompositions } from './federated-graph/getCompositions.js';
import { getFederatedGraphById } from './federated-graph/getFederatedGraphById.js';
import { getFederatedGraphByName } from './federated-graph/getFederatedGraphByName.js';
import { getFederatedGraphChangelog } from './federated-graph/getFederatedGraphChangelog.js';
import { getFederatedGraphSDLByName } from './federated-graph/getFederatedGraphSDLByName.js';
import { getFederatedGraphs } from './federated-graph/getFederatedGraphs.js';
import { getFederatedGraphsBySubgraphLabels } from './federated-graph/getFederatedGraphsBySubgraphLabels.js';
import { getRouterTokens } from './federated-graph/getRouterTokens.js';
import { getRouters } from './federated-graph/getRouters.js';
import { migrateFromApollo } from './federated-graph/migrateFromApollo.js';
import { moveFederatedGraph } from './federated-graph/moveFederatedGraph.js';
import { updateFederatedGraph } from './federated-graph/updateFederatedGraph.js';
import { configureNamespaceGraphPruningConfig } from './linting/configureNamespaceGraphPruningConfig.js';
import { configureNamespaceLintConfig } from './linting/configureNamespaceLintConfig.js';
import { enableGraphPruning } from './linting/enableGraphPruning.js';
import { enableLintingForTheNamespace } from './linting/enableLintingForTheNamespace.js';
import { getNamespaceGraphPruningConfig } from './linting/getNamespaceGraphPruningConfig.js';
import { getNamespaceLintConfig } from './linting/getNamespaceLintConfig.js';
import { getNamespaceChecksConfig } from './check/getNamespaceChecksConfig.js';
import { updateNamespaceChecksConfig } from './check/updateNamespaceChecksConfig.js';
import { createMonograph } from './monograph/createMonograph.js';
import { deleteMonograph } from './monograph/deleteMonograph.js';
import { migrateMonograph } from './monograph/migrateMonograph.js';
import { moveMonograph } from './monograph/moveMonograph.js';
import { publishMonograph } from './monograph/publishMonograph.js';
import { updateMonograph } from './monograph/updateMonograph.js';
import { createOnboarding } from './onboarding/createOnboarding.js';
import { finishOnboarding } from './onboarding/finishOnboarding.js';
import { getOnboarding } from './onboarding/getOnboarding.js';
import { createNamespace } from './namespace/createNamespace.js';
import { deleteNamespace } from './namespace/deleteNamespace.js';
import { getNamespace } from './namespace/getNamespace.js';
import { updateNamespaceLoginMethods } from './namespace/updateNamespaceLoginMethods.js';
import { listNamespaceLoginMethods } from './namespace/listNamespaceLoginMethods.js';
import { getOrganizationLoginMethods } from './organization/getOrganizationLoginMethods.js';
import { updateOrganizationLoginMethods } from './organization/updateOrganizationLoginMethods.js';
import { getNamespaces } from './namespace/getNamespaces.js';
import { renameNamespace } from './namespace/renameNamespace.js';
import { createIntegration } from './notification/createIntegration.js';
import { createOrganizationWebhookConfig } from './notification/createOrganizationWebhookConfig.js';
import { deleteIntegration } from './notification/deleteIntegration.js';
import { getAuditLogStreamConfig } from './audit-log-stream/getAuditLogStreamConfig.js';
import { upsertAuditLogStreamConfig } from './audit-log-stream/upsertAuditLogStreamConfig.js';
import { deleteAuditLogStreamConfig } from './audit-log-stream/deleteAuditLogStreamConfig.js';
import { testAuditLogStreamConfig } from './audit-log-stream/testAuditLogStreamConfig.js';
import { deleteOrganizationWebhookConfig } from './notification/deleteOrganizationWebhookConfig.js';
import { getOrganizationIntegrations } from './notification/getOrganizationIntegrations.js';
import { getOrganizationWebhookConfigs } from './notification/getOrganizationWebhookConfigs.js';
import { getOrganizationWebhookHistory } from './notification/getOrganizationWebhookHistory.js';
import { getOrganizationWebhookMeta } from './notification/getOrganizationWebhookMeta.js';
import { getWebhookDeliveryDetails } from './notification/getWebhookDeliveryDetails.js';
import { redeliverWebhook } from './notification/redeliverWebhook.js';
import { updateIntegrationConfig } from './notification/updateIntegrationConfig.js';
import { updateOrganizationWebhookConfig } from './notification/updateOrganizationWebhookConfig.js';
import { createOrganization } from './organization/createOrganization.js';
import { deleteOrganization } from './organization/deleteOrganization.js';
import { restoreOrganization } from './organization/restoreOrganization.js';
import { getAuditLogs } from './organization/getAuditLogs.js';
import { getAuditLogFilterOptions } from './organization/getAuditLogFilterOptions.js';
import { getOrganizationMembers } from './organization/getOrganizationMembers.js';
import { createOrganizationGroup } from './organization/createOrganizationGroup.js';
import { getOrganizationGroups } from './organization/getOrganizationGroups.js';
import { getOrganizationGroupMembers } from './organization/getOrganizationGroupMembers.js';
import { updateOrganizationGroup } from './organization/updateOrganizationGroup.js';
import { deleteOrganizationGroup } from './organization/deleteOrganizationGroup.js';
import { getPendingOrganizationMembers } from './organization/getPendingOrganizationMembers.js';
import { isMemberLimitReached } from './organization/isMemberLimitReached.js';
import { leaveOrganization } from './organization/leaveOrganization.js';
import { updateFeatureSettings } from './organization/updateFeatureSettings.js';
import { acceptFeatureTerms } from './organization/acceptFeatureTerms.js';
import { updateOrganizationDetails } from './organization/updateOrganizationDetails.js';
import { whoAmI } from './organization/whoAmI.js';
import { getClients } from './persisted-operation/getClients.js';
import { getPersistedOperations } from './persisted-operation/getPersistedOperations.js';
import { publishPersistedOperations } from './persisted-operation/publishPersistedOperations.js';
import { deletePersistedOperation } from './persisted-operation/deletePersistedOperation.js';
import { checkPersistedOperationTraffic } from './persisted-operation/check-persisted-operation-traffic.js';
import { previewDeleteClient } from './persisted-operation/previewDeleteClient.js';
import { deleteClient } from './persisted-operation/deleteClient.js';
import { createGraphCollection } from './graph-collection/createGraphCollection.js';
import { createGraphCollectionOperation } from './graph-collection/createGraphCollectionOperation.js';
import { deleteGraphCollection } from './graph-collection/deleteGraphCollection.js';
import { deleteGraphCollectionOperation } from './graph-collection/deleteGraphCollectionOperation.js';
import { getGraphCollectionOperation } from './graph-collection/getGraphCollectionOperation.js';
import { getGraphCollections } from './graph-collection/getGraphCollections.js';
import { renameGraphCollection } from './graph-collection/renameGraphCollection.js';
import { renameGraphCollectionOperation } from './graph-collection/renameGraphCollectionOperation.js';
import { shareGraphCollection } from './graph-collection/shareGraphCollection.js';
import { updateGraphCollectionOperation } from './graph-collection/updateGraphCollectionOperation.js';
import { createPlaygroundScript } from './playground/createPlaygroundScript.js';
import { deletePlaygroundScript } from './playground/deletePlaygroundScript.js';
import { getPlaygroundDefaultHeaders } from './playground/getPlaygroundDefaultHeaders.js';
import { getPlaygroundScripts } from './playground/getPlaygroundScripts.js';
import { updatePlaygroundDefaultHeaders } from './playground/updatePlaygroundDefaultHeaders.js';
import { updatePlaygroundScript } from './playground/updatePlaygroundScript.js';
import { listRouterCompatibilityVersions } from './router/listRouterCompatibilityVersions.js';
import { getChangelogBySchemaVersion } from './schema-version/getChangelogBySchemaVersion.js';
import { getSdlBySchemaVersion } from './schema-version/getSdlBySchemaVersion.js';
import { createOIDCProvider } from './sso/createOIDCProvider.js';
import { deleteOIDCProvider } from './sso/deleteOIDCProvider.js';
import { getOIDCProvider } from './sso/getOIDCProvider.js';
import { listOIDCProviders } from './sso/listOIDCProviders.js';
import { updateIDPMappers } from './sso/updateIDPMappers.js';
import { addReadme } from './subgraph/addReadme.js';
import { checkSubgraphSchema } from './subgraph/checkSubgraphSchema.js';
import { createFederatedSubgraph } from './subgraph/createFederatedSubgraph.js';
import { createFederatedSubgraphs } from './subgraph/createFederatedSubgraphs.js';
import { deleteFederatedSubgraph } from './subgraph/deleteFederatedSubgraph.js';
import { fixSubgraphSchema } from './subgraph/fixSubgraphSchema.js';
import { getLatestSubgraphSDL } from './subgraph/getLatestSubgraphSDL.js';
import { getSubgraphById } from './subgraph/getSubgraphById.js';
import { getSubgraphByName } from './subgraph/getSubgraphByName.js';
import { getSubgraphMembers } from './subgraph/getSubgraphMembers.js';
import { getSubgraphSDLFromLatestComposition } from './subgraph/getSubgraphSDLFromLatestComposition.js';
import { getSubgraphs } from './subgraph/getSubgraphs.js';
import { moveSubgraph } from './subgraph/moveSubgraph.js';
import { publishFederatedSubgraph } from './subgraph/publishFederatedSubgraph.js';
import { publishFederatedSubgraphs } from './subgraph/publishFederatedSubgraphs.js';
import { getBatchPublishJobStatus } from './subgraph/getBatchPublishJobStatus.js';
import { updateSubgraph } from './subgraph/updateSubgraph.js';
import { acceptOrDeclineInvitation } from './user/acceptOrDeclineInvitation.js';
import { deleteUser } from './user/deleteUser.js';
import { getInvitations } from './user/getInvitations.js';
import { getUserAccessiblePermissions } from './user/getUserAccessiblePermissions.js';
import { getUserAccessibleResources } from './user/getUserAccessibleResources.js';
import { inviteUser } from './user/inviteUser.js';
import { inviteUsers } from './user/inviteUsers.js';
import { removeInvitation } from './user/removeInvitation.js';
import { removeOrganizationMember } from './user/removeOrganizationMember.js';
import { updateOrgMemberGroup } from './user/updateOrgMemberGroup.js';
import { deleteCacheWarmerOperation } from './cache-warmer/deleteCacheWarmerOperation.js';
import { setGraphRouterCompatibilityVersion } from './graph/setGraphRouterCompatibilityVersion.js';
import { getOrganizationBySlug } from './organization/getOrganizationBySlug.js';
import { getProposedSchemaOfCheckedSubgraph } from './check/getProposedSchemaOfCheckedSubgraph.js';
import { getProposalsByFederatedGraph } from './proposal/getProposalsByFederatedGraph.js';
import { getProposalChecks } from './proposal/getProposalChecks.js';
import { updateProposal } from './proposal/updateProposal.js';
import { createProposal } from './proposal/createProposal.js';
import { getProposal } from './proposal/getProposal.js';
import { enableProposalsForNamespace } from './proposal/enableProposalsForNamespace.js';
import { getNamespaceProposalConfig } from './proposal/getNamespaceProposalConfig.js';
import { configureNamespaceProposalConfig } from './proposal/configureNamespaceProposalConfig.js';
import { getOperations } from './analytics/getOperations.js';
import { getOperationClients } from './analytics/getOperationClients.js';
import { getOperationDeprecatedFields } from './analytics/getOperationDeprecatedFields.js';
import { getClientsFromAnalytics } from './federated-graph/getClientsFromAnalytics.js';
import { validateAndFetchPluginData } from './plugin/validateAndFetchPluginData.js';
import { linkSubgraph } from './subgraph/linkSubgraph.js';
import { unlinkSubgraph } from './subgraph/unlinkSubgraph.js';
import { getWorkspace } from './workspace/getWorkspace.js';
import { verifyAPIKeyGraphAccess } from './api-key/verifyAPIKeyGraphAccess.js';
import { getSubgraphCheckExtensionsConfig } from './check-extensions/getSubgraphCheckExtensionsConfig.js';
import { configureSubgraphCheckExtensions } from './check-extensions/configureSubgraphCheckExtensions.js';
import { initializeCosmoUser } from './user/initializeCosmoUser.js';
import { listOrganizations } from './organization/listOrganizations.js';
import { listAllOrganizations } from './organization/listAllOrganizations.js';
import { recomposeGraph } from './graph/recomposeGraph.js';

/**
 * The platform service, closed to staff acting as staff and to grants of Hub except for the RPCs they may call.
 * Checking here, by method name, covers every handler, including ones added later.
 */
export default function (opts: RouterOptions): Partial<ServiceImpl<typeof PlatformService>> {
  const authenticator = authenticateOncePerRequest(opts.authenticator);
  const service = platformService({ ...opts, authenticator });

  return Object.fromEntries(
    Object.entries(service).map(([methodName, method]) => {
      const gatedMethod = async (req: never, ctx: HandlerContext) => {
        authenticator.setCall(ctx.requestHeader, methodName);

        if (readHubGrantCredential(ctx.requestHeader)) {
          const refusal = await refusalOfHubGrant(opts, authenticator, ctx);
          if (refusal) {
            return refusal;
          }
        }

        if (!isAllowedWhileActingAsStaff(methodName) && (await isRequestFromStaffActingAsStaff(authenticator, ctx))) {
          return handleError(ctx, opts.logger, () => {
            throw new UnauthorizedError();
          });
        }
        // The handler reports its own errors.
        return (method as (req: never, ctx: HandlerContext) => unknown)(req, ctx);
      };
      return [methodName, gatedMethod];
    }),
  ) as Partial<ServiceImpl<typeof PlatformService>>;
}

/**
 * Handlers authenticate on their own, so the gate's authentication is shared with the handler's to avoid running it
 * twice for one request.
 */
function authenticateOncePerRequest(
  authenticator: Authenticator,
): Authenticator & { setCall: (headers: Headers, call: string) => void } {
  const authContexts = new WeakMap<Headers, Promise<AuthContext>>();
  const calls = new WeakMap<Headers, string>();
  return {
    setCall(headers, call) {
      calls.set(headers, call);
    },
    authenticate(headers) {
      let authContext = authContexts.get(headers);
      if (!authContext) {
        authContext = authenticator.authenticate(headers, calls.get(headers));
        authContexts.set(headers, authContext);
      }
      return authContext;
    },
    authenticateRouter: (headers) => authenticator.authenticateRouter(headers),
    getUserInfo: (token) => authenticator.getUserInfo(token),
  };
}

/**
 * A request that fails to authenticate is left to its handler, which reports the failure in its own response.
 */
async function isRequestFromStaffActingAsStaff(authenticator: Authenticator, ctx: HandlerContext): Promise<boolean> {
  try {
    const authContext = await authenticator.authenticate(ctx.requestHeader);
    return authContext.isActingAsStaff;
  } catch {
    return false;
  }
}

function refusalOfHubGrant(opts: RouterOptions, authenticator: Authenticator, ctx: HandlerContext) {
  return handleError<{ response?: { code: EnumStatusCode; details?: string } } | undefined>(
    ctx,
    opts.logger,
    async () => {
      await authenticator.authenticate(ctx.requestHeader);
      return undefined;
    },
  );
}

function platformService(opts: RouterOptions): Partial<ServiceImpl<typeof PlatformService>> {
  return {
    /*
    Mutations
    */

    createNamespace: (req, ctx) => {
      return createNamespace(opts, req, ctx);
    },

    deleteNamespace: (req, ctx) => {
      return deleteNamespace(opts, req, ctx);
    },

    renameNamespace: (req, ctx) => {
      return renameNamespace(opts, req, ctx);
    },

    getNamespaces: (req, ctx) => {
      return getNamespaces(opts, req, ctx);
    },

    moveMonograph: (req, ctx) => {
      return moveMonograph(opts, req, ctx);
    },

    migrateMonograph: (req, ctx) => {
      return migrateMonograph(opts, req, ctx);
    },

    moveFederatedGraph: (req, ctx) => {
      return moveFederatedGraph(opts, req, ctx);
    },

    moveSubgraph: (req, ctx) => {
      return moveSubgraph(opts, req, ctx);
    },

    createMonograph: (req, ctx) => {
      return createMonograph(opts, req, ctx);
    },

    createFederatedGraph: (req, ctx) => {
      return createFederatedGraph(opts, req, ctx);
    },

    createContract: (req, ctx) => {
      return createContract(opts, req, ctx);
    },

    updateContract: (req, ctx) => {
      return updateContract(opts, req, ctx);
    },

    createFederatedSubgraph: (req, ctx) => {
      return createFederatedSubgraph(opts, req, ctx);
    },

    createFederatedSubgraphs: (req, ctx) => {
      return createFederatedSubgraphs(opts, req, ctx);
    },

    checkSubgraphSchema: (req, ctx) => {
      return checkSubgraphSchema(opts, req, ctx);
    },

    getProposedSchemaOfCheckedSubgraph: (req, ctx) => {
      return getProposedSchemaOfCheckedSubgraph(opts, req, ctx);
    },

    fixSubgraphSchema: (req, ctx) => {
      return fixSubgraphSchema(opts, req, ctx);
    },

    publishMonograph: (req, ctx) => {
      return publishMonograph(opts, req, ctx);
    },

    publishFederatedSubgraph: (req, ctx) => {
      return publishFederatedSubgraph(opts, req, ctx);
    },

    publishFederatedSubgraphs: (req, ctx) => {
      return publishFederatedSubgraphs(opts, req, ctx);
    },

    getBatchPublishJobStatus: (req, ctx) => {
      return getBatchPublishJobStatus(opts, req, ctx);
    },

    forceCheckSuccess: (req, ctx) => {
      return forceCheckSuccess(opts, req, ctx);
    },

    createOperationOverrides: (req, ctx) => {
      return createOperationOverrides(opts, req, ctx);
    },

    removeOperationOverrides: (req, ctx) => {
      return removeOperationOverrides(opts, req, ctx);
    },

    removeOperationIgnoreAllOverride: (req, ctx) => {
      return removeOperationIgnoreAllOverride(opts, req, ctx);
    },

    createIgnoreOverridesForAllOperations: (req, ctx) => {
      return createIgnoreOverridesForAllOperations(opts, req, ctx);
    },

    toggleChangeOverridesForAllOperations: (req, ctx) => {
      return toggleChangeOverridesForAllOperations(opts, req, ctx);
    },

    createOperationIgnoreAllOverride: (req, ctx) => {
      return createOperationIgnoreAllOverride(opts, req, ctx);
    },

    getOperationOverrides: (req, ctx) => {
      return getOperationOverrides(opts, req, ctx);
    },

    getAllOverrides: (req, ctx) => {
      return getAllOverrides(opts, req, ctx);
    },

    deleteMonograph: (req, ctx) => {
      return deleteMonograph(opts, req, ctx);
    },

    deleteFederatedGraph: (req, ctx) => {
      return deleteFederatedGraph(opts, req, ctx);
    },

    deleteFederatedSubgraph: (req, ctx) => {
      return deleteFederatedSubgraph(opts, req, ctx);
    },

    createFeatureFlag: (req, ctx) => {
      return createFeatureFlag(opts, req, ctx);
    },

    updateFeatureFlag: (req, ctx) => {
      return updateFeatureFlag(opts, req, ctx);
    },

    enableFeatureFlag: (req, ctx) => {
      return enableFeatureFlag(opts, req, ctx);
    },

    deleteFeatureFlag: (req, ctx) => {
      return deleteFeatureFlag(opts, req, ctx);
    },

    updateMonograph: (req, ctx) => {
      return updateMonograph(opts, req, ctx);
    },

    updateFederatedGraph: (req, ctx) => {
      return updateFederatedGraph(opts, req, ctx);
    },

    updateSubgraph: (req, ctx) => {
      return updateSubgraph(opts, req, ctx);
    },

    checkFederatedGraph: (req, ctx) => {
      return checkFederatedGraph(opts, req, ctx);
    },

    createFederatedGraphToken: (req, ctx) => {
      return createFederatedGraphToken(opts, req, ctx);
    },

    inviteUser: (req, ctx) => {
      return inviteUser(opts, req, ctx);
    },

    inviteUsers: (req, ctx) => {
      return inviteUsers(opts, req, ctx);
    },

    createAPIKey: (req, ctx) => {
      return createAPIKey(opts, req, ctx);
    },

    updateAPIKey: (req, ctx) => {
      return updateAPIKey(opts, req, ctx);
    },

    deleteAPIKey: (req, ctx) => {
      return deleteAPIKey(opts, req, ctx);
    },

    removeOrganizationMember: (req, ctx) => {
      return removeOrganizationMember(opts, req, ctx);
    },

    removeInvitation: (req, ctx) => {
      return removeInvitation(opts, req, ctx);
    },

    migrateFromApollo: (req, ctx) => {
      return migrateFromApollo(opts, req, ctx);
    },

    createOrganizationWebhookConfig: (req, ctx) => {
      return createOrganizationWebhookConfig(opts, req, ctx);
    },

    updateOrganizationWebhookConfig: (req, ctx) => {
      return updateOrganizationWebhookConfig(opts, req, ctx);
    },

    deleteOrganizationWebhookConfig: (req, ctx) => {
      return deleteOrganizationWebhookConfig(opts, req, ctx);
    },

    deleteOrganization: (req, ctx) => {
      return deleteOrganization(opts, req, ctx);
    },

    restoreOrganization: (req, ctx) => {
      return restoreOrganization(opts, req, ctx);
    },

    leaveOrganization: (req, ctx) => {
      return leaveOrganization(opts, req, ctx);
    },

    updateOrganizationDetails: (req, ctx) => {
      return updateOrganizationDetails(opts, req, ctx);
    },

    updateOrgMemberGroup: (req, ctx) => {
      return updateOrgMemberGroup(opts, req, ctx);
    },

    deleteRouterToken: (req, ctx) => {
      return deleteRouterToken(opts, req, ctx);
    },

    createIntegration: (req, ctx) => {
      return createIntegration(opts, req, ctx);
    },

    updateIntegrationConfig: (req, ctx) => {
      return updateIntegrationConfig(opts, req, ctx);
    },

    deleteIntegration: (req, ctx) => {
      return deleteIntegration(opts, req, ctx);
    },

    getAuditLogStreamConfig: (req, ctx) => {
      return getAuditLogStreamConfig(opts, req, ctx);
    },

    upsertAuditLogStreamConfig: (req, ctx) => {
      return upsertAuditLogStreamConfig(opts, req, ctx);
    },

    deleteAuditLogStreamConfig: (req, ctx) => {
      return deleteAuditLogStreamConfig(opts, req, ctx);
    },

    testAuditLogStreamConfig: (req, ctx) => {
      return testAuditLogStreamConfig(opts, req, ctx);
    },

    createOIDCProvider: (req, ctx) => {
      return createOIDCProvider(opts, req, ctx);
    },

    deleteOIDCProvider: (req, ctx) => {
      return deleteOIDCProvider(opts, req, ctx);
    },

    publishPersistedOperations: (req, ctx) => {
      return publishPersistedOperations(opts, req, ctx);
    },

    checkPersistedOperationTraffic: (req, ctx) => {
      return checkPersistedOperationTraffic(opts, req, ctx);
    },

    deletePersistedOperation: (req, ctx) => {
      return deletePersistedOperation(opts, req, ctx);
    },

    acceptOrDeclineInvitation: (req, ctx) => {
      return acceptOrDeclineInvitation(opts, req, ctx);
    },

    updateFeatureSettings: (req, ctx) => {
      return updateFeatureSettings(opts, req, ctx);
    },

    acceptFeatureTerms: (req, ctx) => {
      return acceptFeatureTerms(opts, req, ctx);
    },

    addReadme: (req, ctx) => {
      return addReadme(opts, req, ctx);
    },

    enableLintingForTheNamespace: (req, ctx) => {
      return enableLintingForTheNamespace(opts, req, ctx);
    },

    configureNamespaceLintConfig: (req, ctx) => {
      return configureNamespaceLintConfig(opts, req, ctx);
    },

    enableGraphPruning: (req, ctx) => {
      return enableGraphPruning(opts, req, ctx);
    },

    configureNamespaceGraphPruningConfig: (req, ctx) => {
      return configureNamespaceGraphPruningConfig(opts, req, ctx);
    },

    pushCacheWarmerOperation: (req, ctx) => {
      return pushCacheWarmerOperation(opts, req, ctx);
    },

    deleteCacheWarmerOperation: (req, ctx) => {
      return deleteCacheWarmerOperation(opts, req, ctx);
    },

    /*
    Queries
    */
    getSubgraphs: (req, ctx) => {
      return getSubgraphs(opts, req, ctx);
    },

    getFeatureSubgraphs: (req, ctx) => {
      return getFeatureSubgraphs(opts, req, ctx);
    },

    getSubgraphByName: (req, ctx) => {
      return getSubgraphByName(opts, req, ctx);
    },

    initializeCosmoUser: (req, ctx) => {
      return initializeCosmoUser(opts, req, ctx);
    },

    getFederatedGraphs: (req, ctx) => {
      return getFederatedGraphs(opts, req, ctx);
    },

    getFederatedGraphsBySubgraphLabels: (req, ctx) => {
      return getFederatedGraphsBySubgraphLabels(opts, req, ctx);
    },

    listOrganizations: (req, ctx) => {
      return listOrganizations(opts, req, ctx);
    },

    listAllOrganizations: (req, ctx) => {
      return listAllOrganizations(opts, req, ctx);
    },

    getFederatedGraphSDLByName: (req, ctx) => {
      return getFederatedGraphSDLByName(opts, req, ctx);
    },

    getSubgraphSDLFromLatestComposition: (req, ctx) => {
      return getSubgraphSDLFromLatestComposition(opts, req, ctx);
    },

    getLatestSubgraphSDL: (req, ctx) => {
      return getLatestSubgraphSDL(opts, req, ctx);
    },

    getFederatedGraphByName: (req, ctx) => {
      return getFederatedGraphByName(opts, req, ctx);
    },

    getFederatedGraphChangelog: (req, ctx) => {
      return getFederatedGraphChangelog(opts, req, ctx);
    },

    getChecksByFederatedGraphName: (req, ctx) => {
      return getChecksByFederatedGraphName(opts, req, ctx);
    },

    getCheckSummary: (req, ctx) => {
      return getCheckSummary(opts, req, ctx);
    },

    getCheckOperations: (req, ctx) => {
      return getCheckOperations(opts, req, ctx);
    },

    getAnalyticsView: (req, ctx) => {
      return getAnalyticsView(opts, req, ctx);
    },

    getDashboardAnalyticsView: (req, ctx) => {
      return getDashboardAnalyticsView(opts, req, ctx);
    },

    getGraphMetrics: (req, ctx) => {
      return getGraphMetrics(opts, req, ctx);
    },

    getMetricsErrorRate: (req, ctx) => {
      return getMetricsErrorRate(opts, req, ctx);
    },

    getTrace: (req, ctx) => {
      return getTrace(opts, req, ctx);
    },

    isMemberLimitReached: (req, ctx) => {
      return isMemberLimitReached(opts, req, ctx);
    },

    getOrganizationBySlug(req, ctx) {
      return getOrganizationBySlug(opts, req, ctx);
    },

    getOrganizationMembers: (req, ctx) => {
      return getOrganizationMembers(opts, req, ctx);
    },

    getPendingOrganizationMembers: (req, ctx) => {
      return getPendingOrganizationMembers(opts, req, ctx);
    },

    createOrganizationGroup: (req, ctx) => {
      return createOrganizationGroup(opts, req, ctx);
    },

    getOrganizationGroups: (req, ctx) => {
      return getOrganizationGroups(opts, req, ctx);
    },

    getOrganizationGroupMembers: (req, ctx) => {
      return getOrganizationGroupMembers(opts, req, ctx);
    },

    updateOrganizationGroup: (req, ctx) => {
      return updateOrganizationGroup(opts, req, ctx);
    },

    deleteOrganizationGroup: (req, ctx) => {
      return deleteOrganizationGroup(opts, req, ctx);
    },

    getAPIKeys: (req, ctx) => {
      return getAPIKeys(opts, req, ctx);
    },

    whoAmI: (req, ctx) => {
      return whoAmI(opts, req, ctx);
    },

    getOrganizationWebhookConfigs: (req, ctx) => {
      return getOrganizationWebhookConfigs(opts, req, ctx);
    },

    getOrganizationWebhookMeta: (req, ctx) => {
      return getOrganizationWebhookMeta(opts, req, ctx);
    },

    // generates a temporary router token to fetch the router config only. Should only be used while fetching router config.
    generateRouterToken: (req, ctx) => {
      return generateRouterToken(opts, req, ctx);
    },

    getRouterTokens: (req, ctx) => {
      return getRouterTokens(opts, req, ctx);
    },

    getOrganizationIntegrations: (req, ctx) => {
      return getOrganizationIntegrations(opts, req, ctx);
    },

    isGitHubAppInstalled: (req, ctx) => {
      return isGitHubAppInstalled(opts, req, ctx);
    },

    getFieldUsage: (req, ctx) => {
      return getFieldUsage(opts, req, ctx);
    },

    getGraphFieldUsage: (req, ctx) => {
      return getGraphFieldUsage(opts, req, ctx);
    },

    getOperationContent: (req, ctx) => {
      return getOperationContent(opts, req, ctx);
    },

    getOIDCProvider: (req, ctx) => {
      return getOIDCProvider(opts, req, ctx);
    },

    listOIDCProviders: (req, ctx) => {
      return listOIDCProviders(opts, req, ctx);
    },

    getPersistedOperations: (req, ctx) => {
      return getPersistedOperations(opts, req, ctx);
    },

    getRouters: (req, ctx) => {
      return getRouters(opts, req, ctx);
    },

    getClients: (req, ctx) => {
      return getClients(opts, req, ctx);
    },

    previewDeleteClient: (req, ctx) => {
      return previewDeleteClient(opts, req, ctx);
    },

    deleteClient: (req, ctx) => {
      return deleteClient(opts, req, ctx);
    },

    getOrganizationRequestsCount: (req, ctx) => {
      return getOrganizationRequestsCount(opts, req, ctx);
    },

    // returns the pending invites of a user
    getInvitations: (req, ctx) => {
      return getInvitations(opts, req, ctx);
    },

    getCompositions: (req, ctx) => {
      return getCompositions(opts, req, ctx);
    },

    getCompositionDetails: (req, ctx) => {
      return getCompositionDetails(opts, req, ctx);
    },

    getSdlBySchemaVersion: (req, ctx) => {
      return getSdlBySchemaVersion(opts, req, ctx);
    },

    getChangelogBySchemaVersion: (req, ctx) => {
      return getChangelogBySchemaVersion(opts, req, ctx);
    },

    getUserAccessibleResources: (req, ctx) => {
      return getUserAccessibleResources(opts, req, ctx);
    },

    getSubgraphMembers: (req, ctx) => {
      return getSubgraphMembers(opts, req, ctx);
    },

    getBillingPlans: (req, ctx) => {
      return getBillingPlans(opts, req, ctx);
    },

    getOrganizationBilling: (req, ctx) => {
      return getOrganizationBilling(opts, req, ctx);
    },

    getAuditLogs: (req, ctx) => {
      return getAuditLogs(opts, req, ctx);
    },

    getAuditLogFilterOptions: (req, ctx) => {
      return getAuditLogFilterOptions(opts, req, ctx);
    },

    createOrganization: (req, ctx) => {
      return createOrganization(opts, req, ctx);
    },

    createCheckoutSession: (req, ctx) => {
      return createCheckoutSession(opts, req, ctx);
    },

    upgradePlan: (req, ctx) => {
      return upgradePlan(opts, req, ctx);
    },

    createBillingPortalSession: (req, ctx) => {
      return createBillingPortalSession(opts, req, ctx);
    },

    getSubgraphMetrics: (req, ctx) => {
      return getSubgraphMetrics(opts, req, ctx);
    },

    getSubgraphMetricsErrorRate: (req, ctx) => {
      return getSubgraphMetricsErrorRate(opts, req, ctx);
    },

    getNamespaceLintConfig: (req, ctx) => {
      return getNamespaceLintConfig(opts, req, ctx);
    },

    getNamespaceChecksConfig: (req, ctx) => {
      return getNamespaceChecksConfig(opts, req, ctx);
    },

    updateNamespaceChecksConfig: (req, ctx) => {
      return updateNamespaceChecksConfig(opts, req, ctx);
    },

    getNamespaceGraphPruningConfig: (req, ctx) => {
      return getNamespaceGraphPruningConfig(opts, req, ctx);
    },

    getUserAccessiblePermissions: (req, ctx) => {
      return getUserAccessiblePermissions(opts, req, ctx);
    },

    getFeatureFlags: (req, ctx) => {
      return getFeatureFlags(opts, req, ctx);
    },

    getFeatureFlagByName: (req, ctx) => {
      return getFeatureFlagByName(opts, req, ctx);
    },

    getFeatureSubgraphsByFeatureFlag: (req, ctx) => {
      return getFeatureSubgraphsByFeatureFlag(opts, req, ctx);
    },

    deleteUser: (req, ctx) => {
      return deleteUser(opts, req, ctx);
    },

    getFeatureFlagsByFederatedGraph: (req, ctx) => {
      return getFeatureFlagsByFederatedGraph(opts, req, ctx);
    },

    getFeatureFlagsInLatestCompositionByFederatedGraph: (req, ctx) => {
      return getFeatureFlagsInLatestCompositionByFederatedGraph(opts, req, ctx);
    },

    getFeatureSubgraphsByFederatedGraph: (req, ctx) => {
      return getFeatureSubgraphsByFederatedGraph(opts, req, ctx);
    },

    getOrganizationWebhookHistory: (req, ctx) => {
      return getOrganizationWebhookHistory(opts, req, ctx);
    },

    getWebhookDeliveryDetails: (req, ctx) => {
      return getWebhookDeliveryDetails(opts, req, ctx);
    },

    redeliverWebhook: (req, ctx) => {
      return redeliverWebhook(opts, req, ctx);
    },

    updateIDPMappers: (req, ctx) => {
      return updateIDPMappers(opts, req, ctx);
    },

    createPlaygroundScript: (req, ctx) => {
      return createPlaygroundScript(opts, req, ctx);
    },

    getPlaygroundScripts: (req, ctx) => {
      return getPlaygroundScripts(opts, req, ctx);
    },

    updatePlaygroundScript: (req, ctx) => {
      return updatePlaygroundScript(opts, req, ctx);
    },

    deletePlaygroundScript: (req, ctx) => {
      return deletePlaygroundScript(opts, req, ctx);
    },

    getGraphCollections: (req, ctx) => {
      return getGraphCollections(opts, req, ctx);
    },
    getGraphCollectionOperation: (req, ctx) => {
      return getGraphCollectionOperation(opts, req, ctx);
    },
    createGraphCollection: (req, ctx) => {
      return createGraphCollection(opts, req, ctx);
    },
    renameGraphCollection: (req, ctx) => {
      return renameGraphCollection(opts, req, ctx);
    },
    shareGraphCollection: (req, ctx) => {
      return shareGraphCollection(opts, req, ctx);
    },
    deleteGraphCollection: (req, ctx) => {
      return deleteGraphCollection(opts, req, ctx);
    },
    createGraphCollectionOperation: (req, ctx) => {
      return createGraphCollectionOperation(opts, req, ctx);
    },
    updateGraphCollectionOperation: (req, ctx) => {
      return updateGraphCollectionOperation(opts, req, ctx);
    },
    renameGraphCollectionOperation: (req, ctx) => {
      return renameGraphCollectionOperation(opts, req, ctx);
    },
    deleteGraphCollectionOperation: (req, ctx) => {
      return deleteGraphCollectionOperation(opts, req, ctx);
    },
    getPlaygroundDefaultHeaders: (req, ctx) => {
      return getPlaygroundDefaultHeaders(opts, req, ctx);
    },

    updatePlaygroundDefaultHeaders: (req, ctx) => {
      return updatePlaygroundDefaultHeaders(opts, req, ctx);
    },

    getCacheWarmerOperations: (req, ctx) => {
      return getCacheWarmerOperations(opts, req, ctx);
    },

    computeCacheWarmerOperations: (req, ctx) => {
      return computeCacheWarmerOperations(opts, req, ctx);
    },

    configureCacheWarmer: (req, ctx) => {
      return configureCacheWarmer(opts, req, ctx);
    },

    getCacheWarmerConfig: (req, ctx) => {
      return getCacheWarmerConfig(opts, req, ctx);
    },

    // subgraph check extensions

    getSubgraphCheckExtensionsConfig: (req, ctx) => {
      return getSubgraphCheckExtensionsConfig(opts, req, ctx);
    },

    configureSubgraphCheckExtensions: (req, ctx) => {
      return configureSubgraphCheckExtensions(opts, req, ctx);
    },

    // apis used by the terraform provider

    getSubgraphById: (req, ctx) => {
      return getSubgraphById(opts, req, ctx);
    },

    getFederatedGraphById: (req, ctx) => {
      return getFederatedGraphById(opts, req, ctx);
    },

    getNamespace: (req, ctx) => {
      return getNamespace(opts, req, ctx);
    },

    getWorkspace: (req, ctx) => {
      return getWorkspace(opts, req, ctx);
    },

    listRouterCompatibilityVersions: () => {
      return listRouterCompatibilityVersions();
    },

    setGraphRouterCompatibilityVersion: (req, ctx) => {
      return setGraphRouterCompatibilityVersion(opts, req, ctx);
    },

    getProposalsByFederatedGraph: (req, ctx) => {
      return getProposalsByFederatedGraph(opts, req, ctx);
    },

    getProposalChecks: (req, ctx) => {
      return getProposalChecks(opts, req, ctx);
    },

    updateProposal: (req, ctx) => {
      return updateProposal(opts, req, ctx);
    },

    createProposal: (req, ctx) => {
      return createProposal(opts, req, ctx);
    },

    getProposal: (req, ctx) => {
      return getProposal(opts, req, ctx);
    },

    enableProposalsForNamespace: (req, ctx) => {
      return enableProposalsForNamespace(opts, req, ctx);
    },

    configureNamespaceProposalConfig: (req, ctx) => {
      return configureNamespaceProposalConfig(opts, req, ctx);
    },

    getNamespaceProposalConfig: (req, ctx) => {
      return getNamespaceProposalConfig(opts, req, ctx);
    },

    updateNamespaceLoginMethods: (req, ctx) => {
      return updateNamespaceLoginMethods(opts, req, ctx);
    },
    listNamespaceLoginMethods: (req, ctx) => {
      return listNamespaceLoginMethods(opts, req, ctx);
    },
    getOrganizationLoginMethods: (req, ctx) => {
      return getOrganizationLoginMethods(opts, req, ctx);
    },
    updateOrganizationLoginMethods: (req, ctx) => {
      return updateOrganizationLoginMethods(opts, req, ctx);
    },

    getOperations: (req, ctx) => {
      return getOperations(opts, req, ctx);
    },

    getClientsFromAnalytics: (req, ctx) => {
      return getClientsFromAnalytics(opts, req, ctx);
    },

    getOperationClients: (req, ctx) => {
      return getOperationClients(opts, req, ctx);
    },

    getOperationDeprecatedFields: (req, ctx) => {
      return getOperationDeprecatedFields(opts, req, ctx);
    },

    validateAndFetchPluginData: (req, ctx) => {
      return validateAndFetchPluginData(opts, req, ctx);
    },

    linkSubgraph: (req, ctx) => {
      return linkSubgraph(opts, req, ctx);
    },

    unlinkSubgraph: (req, ctx) => {
      return unlinkSubgraph(opts, req, ctx);
    },

    verifyAPIKeyGraphAccess: (req, ctx) => {
      return verifyAPIKeyGraphAccess(opts, req, ctx);
    },

    recomposeGraph: (req, ctx) => {
      return recomposeGraph(opts, req, ctx);
    },

    recomposeFeatureFlag: (req, ctx) => {
      return recomposeFeatureFlag(opts, req, ctx);
    },

    getOnboarding: (req, ctx) => {
      return getOnboarding(opts, req, ctx);
    },

    createOnboarding: (req, ctx) => {
      return createOnboarding(opts, req, ctx);
    },

    finishOnboarding: (req, ctx) => {
      return finishOnboarding(opts, req, ctx);
    },
  };
}
