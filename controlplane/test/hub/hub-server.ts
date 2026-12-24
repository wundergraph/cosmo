import { randomUUID } from 'node:crypto';
import { createClient } from '@connectrpc/connect';
import { createConnectTransport } from '@connectrpc/connect-node';
import { PlatformService } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { addDays } from 'date-fns';
import type { InjectOptions } from 'fastify';
import { expect } from 'vitest';
import { OrganizationGroupRepository } from '../../src/core/repositories/OrganizationGroupRepository.js';
import { OrganizationRepository } from '../../src/core/repositories/OrganizationRepository.js';
import { genID } from '../../src/core/test-util.js';
import type { OrganizationRole } from '../../src/db/models.js';
import { hubServiceSecret, startSignedInServer } from '../signed-in-server.js';

export type HubServer = Awaited<ReturnType<typeof startHubServer>>;

type Headers = Record<string, string>;

export const inDays = (days: number) => addDays(new Date(), days).toISOString();

export const bearer = (token: string): Headers => ({ authorization: `Bearer ${token}` });

export async function startHubServer(input: Parameters<typeof startSignedInServer>[0]) {
  const app = await startSignedInServer(input);
  const { db, log } = app.setup.server;

  const call = (method: InjectOptions['method'], url: string, headers: Headers = {}, payload?: object) =>
    app.server.inject({
      method,
      url: `/v1/hub${url}`,
      headers: { 'cosmo-hub-service-secret': hubServiceSecret, ...headers },
      payload,
    });

  return {
    ...app,
    db,
    call,
    setLink: (hubGraphId: string, link: { organizationId: string; graphId: string | null }) =>
      call('PUT', `/graph-links/${hubGraphId}`, {}, link),
    async linkedTo(organizationId: string, graphId: string) {
      const hubGraphId = randomUUID();
      const answer = await call('PUT', `/graph-links/${hubGraphId}`, {}, { organizationId, graphId });
      expect(answer.statusCode).toBe(204);
      return { hubGraphId };
    },
    access: (headers: Headers, organizationId?: string) =>
      call('GET', organizationId ? `/access?organizationId=${organizationId}` : '/access', headers),
    async createGrant(headers: Headers, grant: object) {
      const answer = await call('POST', '/grants', headers, grant);
      return { status: answer.statusCode, ...answer.json() };
    },
    platform: (headers: Headers) =>
      createClient(
        PlatformService,
        createConnectTransport({
          httpVersion: '1.1',
          baseUrl: app.address,
          interceptors: [
            (next) => (req) => {
              req.header.set('user-agent', 'cosmo-hub');
              for (const [name, value] of Object.entries(headers)) {
                req.header.set(name, value);
              }
              return next(req);
            },
          ],
        }),
      ),
    async setRules(input: {
      userId: string;
      organizationId: string;
      rules: { role: OrganizationRole; namespaces?: string[]; resources?: string[] }[];
    }) {
      const orgRepo = new OrganizationRepository(log, db);
      const groupRepo = new OrganizationGroupRepository(db);
      const { userId, organizationId, rules } = input;
      const member = await orgRepo.addOrganizationMember({ userID: userId, organizationID: organizationId });
      const group = await groupRepo.create({ organizationId, name: genID('group'), description: '', kcGroupId: null });
      await groupRepo.updateGroup({
        organizationId,
        groupId: group.groupId,
        rules: rules.map((rule) => ({ namespaces: [], resources: [], ...rule })),
      });
      await orgRepo.updateMemberGroups({ orgMemberID: member.id, groups: [group.groupId] });
    },
  };
}
