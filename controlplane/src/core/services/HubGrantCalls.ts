import type { ServiceImpl } from '@connectrpc/connect';
import type { PlatformService } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import type { HubGrantAction } from '../../db/models.js';

type Call = keyof ServiceImpl<typeof PlatformService>;

const reading: Call[] = [
  'getNamespaces',
  'getFederatedGraphs',
  'getFederatedGraphByName',
  'getSubgraphByName',
  'getSubgraphSDLFromLatestComposition',
  'getCompositionDetails',
  'getSdlBySchemaVersion',
  'getChangelogBySchemaVersion',
  'getProposal',
  'getProposalsByFederatedGraph',
  'getOperations',
  'getClientsFromAnalytics',
];

const proposing: Call[] = ['createProposal', 'updateProposal'];

const publishing: Call[] = [
  'createMonograph',
  'createFederatedGraph',
  'migrateMonograph',
  'createFederatedSubgraphs',
  'publishMonograph',
  'publishFederatedSubgraphs',
];

const connecting: Call[] = [
  'getOrganizationWebhookConfigs',
  'getOrganizationWebhookMeta',
  'createOrganizationWebhookConfig',
  'deleteOrganizationWebhookConfig',
  'deleteMonograph',
  'deleteFederatedGraph',
  'deleteFederatedSubgraph',
];

export const agentCalls: Record<HubGrantAction, ReadonlySet<Call>> = {
  read: new Set(reading),
  edit: new Set(reading),
  propose: new Set([...reading, ...proposing]),
};

export const workCalls: ReadonlySet<Call> = new Set([...reading, ...proposing, ...publishing, ...connecting]);

export const serviceCalls: ReadonlySet<Call> = new Set([
  'getNamespaceProposalConfig',
  'getProposal',
  'getProposalsByFederatedGraph',
  'getOperations',
  'getClientsFromAnalytics',
  'createProposal',
  'updateProposal',
]);

export const isAllowedForService = (call: string): boolean => serviceCalls.has(call as Call);

export const isConnecting = (call: string): boolean => connecting.includes(call as Call);

export function isAllowedForGrant(grant: { isAgent: boolean; actions: HubGrantAction[] }, call: string): boolean {
  const allowed = grant.isAgent ? grant.actions.map((action) => agentCalls[action]) : [workCalls];
  return allowed.some((calls) => calls.has(call as Call));
}
