import { randomBytes } from 'node:crypto';
import { addDays, addYears, min } from 'date-fns';
import { and, asc, eq, inArray, sql } from 'drizzle-orm';
import { PostgresJsDatabase } from 'drizzle-orm/postgres-js';
import { FastifyPluginCallback, FastifyReply, FastifyRequest } from 'fastify';
import fp from 'fastify-plugin';
import { z } from 'zod';
import type { HubGrantGraphs } from '../../db/models.js';
import * as schema from '../../db/schema.js';
import AuthUtils from '../auth-utils.js';
import { hubServiceSecretHeader } from '../constants.js';
import { AuthenticationError } from '../errors/errors.js';
import {
  AuditLogRepository,
  MAX_HUB_AUDIT_LOG_ENTRIES,
  type HubAuditLogEntry,
  type HubAuditLogResult,
} from '../repositories/AuditLogRepository.js';
import {
  type CreateHubGrantError,
  hashHubGrantSecret,
  HubGrantEndedError,
  HubGrantOwnerNotMemberError,
  HubGrantRepository,
  HubGrantSecretTakenError,
  type HubGrantWithOwner,
  type NewHubGrant,
} from '../repositories/HubGrantRepository.js';
import { HubGraphLinkRepository } from '../repositories/HubGraphLinkRepository.js';
import { HubGraphRepository } from '../repositories/HubGraphRepository.js';
import { UserRepository } from '../repositories/UserRepository.js';
import type { HubAccess, HubPerson } from '../services/HubAccess.js';
import {
  bearerToken,
  hasRecentSignIn,
  HubGrantAuthenticator,
  isHubServiceSecret,
  readHubGrantCredential,
  type UsableHubGrant,
} from '../services/HubGrantAuthenticator.js';

export type HubControllerOptions = {
  db: PostgresJsDatabase<typeof schema>;
  authUtils: AuthUtils;
  sessionCookieName: string;
  hubAccess: HubAccess;
  hubGrantAuth: HubGrantAuthenticator;
  serviceSecret: string;
};

type Caller =
  | { credential: 'cookie'; person: HubPerson; hasOwnLogin: boolean }
  | { credential: 'access_token'; person: HubPerson }
  | { credential: 'grant'; person: HubPerson; grant: UsableHubGrant };

const cliAgentName = 'WunderGraph CLI';
const maxWorkDays = 30;
const maxOrganizations = 1000;
const maxAuditLogBytes = 8 * 1024 * 1024;

const id = z.guid().toLowerCase();

const isStorable = (text: string) => !text.includes('\0') && text.isWellFormed();
const text = (max: number) => z.string().min(1).max(max).refine(isStorable);

const accessQuery = z.object({ organizationId: id.optional() });
const organizationQuery = z.object({ organizationId: id });
const grantParams = z.object({ grantId: id });
const graphParams = z.object({ graphId: id });
const schemasQuery = z.object({ organizationId: id, known: id.optional() });
const graphLinkParams = z.object({ hubGraphId: id });
const graphLinkBody = z.object({ organizationId: id, graphId: id.nullable() });
const organizationsBody = z.object({ ids: z.array(id).max(maxOrganizations) });

const graphsLimit = z.discriminatedUnion('kind', [
  z.object({ kind: z.literal('all') }),
  z.object({
    kind: z.literal('chosen'),
    graphs: z.array(z.object({ hubGraphId: id })).max(1000),
  }),
]);

const grantBody = z.discriminatedUnion('kind', [
  z.strictObject({
    kind: z.literal('agent'),
    organizationId: id,
    name: text(100),
    actions: z.array(z.enum(['read', 'edit', 'propose'])).min(1),
    graphs: graphsLimit,
    expiresAt: z.coerce.date(),
    secretHash: z
      .string()
      .regex(/^[\da-f]{64}$/)
      .optional(),
  }),
  z.strictObject({
    kind: z.literal('work'),
    organizationId: id,
    name: text(100).optional(),
    expiresAt: z.coerce.date(),
  }),
]);

const auditLogBody = z.object({ entries: z.array(z.unknown()).max(MAX_HUB_AUDIT_LOG_ENTRIES) });

const storedId = z.guid().regex(/^[^A-F]+$/);

const auditLogEntry = z.strictObject({
  id: storedId,
  organizationId: storedId,
  occurredAt: z.iso
    .datetime({ offset: true })
    .transform((time) => new Date(time))
    .refine((time) => time.getFullYear() >= 2000),
  auditAction: text(100),
  actorId: storedId.optional(),
  actorDisplayName: text(500),
  agentName: text(500).optional(),
  auditableType: text(100).optional(),
  auditableDisplayName: text(500).optional(),
  targetId: storedId.optional(),
  targetType: text(100).optional(),
  targetDisplayName: text(500).optional(),
  targetNamespaceId: storedId.optional(),
  targetNamespaceDisplayName: text(500).optional(),
}) satisfies z.ZodType<HubAuditLogEntry>;

const invalid = (res: FastifyReply, error: z.ZodError) =>
  res.code(400).send({ error: 'invalid_request', details: z.prettifyError(error) });

function notCreated(res: FastifyReply, error: CreateHubGrantError) {
  if (error instanceof HubGrantOwnerNotMemberError) {
    return res.code(403).send({ error: 'not_allowed', reason: 'not_a_member' });
  }

  if (error instanceof HubGrantEndedError) {
    return res.code(409).send({ error: 'already_ended', reason: error.reason });
  }

  if (error instanceof HubGrantSecretTakenError) {
    return res.code(409).send({ error: 'already_taken_over' });
  }

  throw error;
}

const holderOf = (caller: Caller) => ({
  person: caller.person,
  grant: caller.credential === 'grant' ? caller.grant : undefined,
});

function toHeaders(req: FastifyRequest): Headers {
  const headers = new Headers();
  for (const [name, value] of Object.entries(req.headers)) {
    if (typeof value === 'string') {
      headers.set(name, value);
    }
  }
  return headers;
}

function toGrantAnswer(grant: HubGrantWithOwner['grant']) {
  return {
    id: grant.id,
    kind: grant.kind,
    organizationId: grant.organizationId,
    name: grant.name,
    actions: grant.actions,
    graphs: grant.graphs,
    parentId: grant.parentId,
    isAgent: grant.isAgent,
    createdAt: grant.createdAt.toISOString(),
    expiresAt: grant.expiresAt.toISOString(),
    lastUsedAt: grant.lastUsedAt?.toISOString() ?? null,
    revokedAt: grant.revokedAt?.toISOString() ?? null,
  };
}

const plugin: FastifyPluginCallback<HubControllerOptions> = function Hub(fastify, opts, done) {
  const userRepo = new UserRepository(fastify.log, opts.db);

  const callerOf = async (req: FastifyRequest, res: FastifyReply): Promise<Caller> => {
    const headers = toHeaders(req);

    const credential = readHubGrantCredential(headers);
    if (credential) {
      const grant = await opts.hubGrantAuth.usableGrant(credential);
      return { credential: 'grant', person: grant.person, grant };
    }

    const token = bearerToken(headers);
    if (token) {
      const userInfo = await opts.authUtils.getUserInfo(token);
      return {
        credential: 'access_token',
        person: {
          userId: userInfo.sub,
          email: userInfo.email,
          fullName: userInfo.name || userInfo.email,
          idpAlias: userInfo.identity_provider ?? null,
        },
      };
    }

    try {
      const { idpAlias } = await opts.authUtils.parseUserSessionCookie(req);
      const { userSession, userInfo } = await opts.authUtils.readSession(req, res);
      return {
        credential: 'cookie',
        person: {
          userId: userSession.userId,
          email: userInfo.email,
          fullName: userInfo.name || userInfo.email,
          idpAlias: userSession.idpAlias,
        },
        hasOwnLogin: idpAlias !== undefined,
      };
    } catch (error: unknown) {
      if (error instanceof AuthenticationError) {
        opts.authUtils.clearCookie(res, opts.sessionCookieName);
      }
      throw error;
    }
  };

  const callerFromBrowser = async (req: FastifyRequest, res: FastifyReply) => {
    const caller = await callerOf(req, res);
    return caller.credential === 'cookie' ? caller : undefined;
  };

  // A wrong secret is a mistake of the installation. As a 401 it would sign everybody out.
  fastify.addHook('onRequest', (req, res, next) => {
    const given = req.headers[hubServiceSecretHeader];
    if (!isHubServiceSecret(opts.serviceSecret, typeof given === 'string' ? given : undefined)) {
      res.code(403).send({ error: 'wrong_service_secret' });
      return;
    }

    next();
  });

  fastify.setErrorHandler((error: Error & { statusCode?: number }, req, res) => {
    if (error instanceof AuthenticationError) {
      req.log.debug(error);
      return res.code(401).send({ error: 'not_signed_in' });
    }

    if (error.statusCode && error.statusCode < 500) {
      return res.code(error.statusCode).send({ error: 'invalid_request', details: error.message });
    }

    req.log.error(error);
    return res.code(503).send({ error: 'unavailable' });
  });

  fastify.get('/access', async (req, res) => {
    const query = accessQuery.safeParse(req.query);
    if (!query.success) {
      return invalid(res, query.error);
    }

    const { person, grant } = holderOf(await callerOf(req, res));
    const organizationId = query.data.organizationId ?? grant?.organizationId;
    const isWithinGrant = !grant || organizationId === grant.organizationId;

    const [organizations, access] = await Promise.all([
      opts.hubAccess.organizationsOf(person),
      organizationId && isWithinGrant ? opts.hubAccess.accessTo(person, organizationId) : undefined,
    ]);

    let organization;
    if (organizationId) {
      organization = access?.allowed
        ? {
            ...access.organization,
            allowed: true,
            isOrganizationAdmin: access.rbac.isOrganizationAdmin,
            role: access.rights.role ?? null,
            graphs: access.rights.graphs,
            namespaces: access.rights.namespaces,
            hiddenGraphs: access.rights.hiddenGraphs,
            hiddenNamespaces: access.rights.hiddenNamespaces,
          }
        : { id: organizationId, allowed: false, reason: access?.reason ?? 'not_a_member' };
    }

    return {
      person: {
        id: person.userId,
        email: person.email,
        fullName: person.fullName,
        signedInThrough: person.idpAlias,
      },
      organizations: grant ? organizations.filter(({ id }) => id === grant.organizationId) : organizations,
      organization,
      grant: grant && toGrantAnswer(grant),
    };
  });

  fastify.post('/grants', async (req, res) => {
    const body = grantBody.safeParse(req.body);
    if (!body.success) {
      return invalid(res, body.error);
    }

    const { data } = body;
    const caller = await callerOf(req, res);
    const { person, grant: parent } = holderOf(caller);

    if (data.kind === 'agent' && caller.credential !== 'cookie') {
      return res.code(403).send({ error: 'browser_only' });
    }
    if (parent && (parent.kind !== 'agent' || parent.organizationId !== data.organizationId)) {
      return res.code(403).send({ error: 'not_allowed', reason: 'not_a_member' });
    }

    const lastSignedInAt = await userRepo.lastSignedInAt({ userId: person.userId, idpAlias: person.idpAlias });
    if ((caller.credential === 'cookie' && !caller.hasOwnLogin) || !hasRecentSignIn(lastSignedInAt)) {
      return res.code(403).send({ error: 'sign_in_again' });
    }

    const now = new Date();
    const latestEnd = data.kind === 'agent' ? addYears(now, 1) : addDays(now, maxWorkDays);
    if (data.expiresAt <= now || data.expiresAt > latestEnd) {
      return res.code(400).send({
        error: 'invalid_request',
        details: `expiresAt must be in the future and not after ${latestEnd.toISOString()}`,
      });
    }

    const access = await opts.hubAccess.enter(person, data.organizationId);
    if (!access.allowed) {
      return res.code(403).send({ error: 'not_allowed', reason: access.reason });
    }

    const owner = {
      userId: person.userId,
      organizationId: data.organizationId,
      userFullName: person.fullName,
      idpAlias: person.idpAlias,
    };

    await new HubGrantRepository(opts.db).deleteEndedWorkOf(person.userId);

    if (data.kind === 'work') {
      const everything: HubGrantGraphs = { kind: 'all' };
      const work: NewHubGrant = parent
        ? {
            ...owner,
            kind: 'work',
            parentId: parent.id,
            isAgent: true,
            name: parent.name,
            actions: parent.actions,
            graphs: parent.graphs,
            expiresAt: min([data.expiresAt, parent.expiresAt]),
          }
        : {
            ...owner,
            kind: 'work',
            isAgent: caller.credential !== 'cookie',
            name: data.name ?? (caller.credential === 'cookie' ? undefined : cliAgentName),
            actions: ['read', 'edit', 'propose'],
            graphs: everything,
            expiresAt: data.expiresAt,
          };
      const created = await new HubGrantRepository(opts.db).create(work);
      return created.ok ? res.code(201).send({ grant: toGrantAnswer(created.grant) }) : notCreated(res, created.error);
    }

    const secret = data.secretHash ? undefined : `wg_${randomBytes(32).toString('base64url')}`;
    const secretHash = data.secretHash ?? hashHubGrantSecret(secret!);
    const created = await opts.db.transaction(async (tx) => {
      const result = await new HubGrantRepository(tx).create({
        ...owner,
        kind: 'agent',
        isAgent: true,
        name: data.name,
        actions: [...new Set(data.actions)],
        graphs: data.graphs,
        secretHash,
        expiresAt: data.expiresAt,
      });
      if (result.ok && result.isNew) {
        await new AuditLogRepository(tx).addAuditLog({
          organizationId: access.organization.id,
          organizationSlug: access.organization.slug,
          auditAction: 'agent_token.created',
          action: 'created',
          actorId: person.userId,
          actorDisplayName: person.email,
          actorType: 'user',
          auditableType: 'agent_token',
          auditableDisplayName: data.name,
          targetId: person.userId,
          targetType: 'user',
          targetDisplayName: person.email,
        });
      }
      return result;
    });
    if (!created.ok) {
      return notCreated(res, created.error);
    }

    return res.code(created.isNew ? 201 : 200).send({ grant: toGrantAnswer(created.grant), secret });
  });

  fastify.get('/grants', async (req, res) => {
    const query = organizationQuery.safeParse(req.query);
    if (!query.success) {
      return invalid(res, query.error);
    }

    const caller = await callerFromBrowser(req, res);
    if (!caller) {
      return res.code(403).send({ error: 'browser_only' });
    }

    const { organizationId } = query.data;
    const access = await opts.hubAccess.accessTo(caller.person, organizationId);
    if (!access.allowed) {
      return res.code(403).send({ error: 'not_allowed', reason: access.reason });
    }

    const agents = await new HubGrantRepository(opts.db).listAgents({
      organizationId,
      userId: access.rights.role === 'admin' ? undefined : caller.person.userId,
    });
    return {
      grants: agents.map(({ grant, owner }) => ({
        ...toGrantAnswer(grant),
        owner: { id: grant.userId, email: owner.email, fullName: grant.userFullName },
      })),
    };
  });

  fastify.delete('/grants/:grantId', async (req, res) => {
    const params = grantParams.safeParse(req.params);
    if (!params.success) {
      return invalid(res, params.error);
    }

    const { grantId } = params.data;
    const credential = readHubGrantCredential(toHeaders(req));
    const own = credential && (await opts.hubGrantAuth.find(credential));
    const caller = own ? undefined : await callerFromBrowser(req, res);
    if (own ? own.grant.id !== grantId : !caller) {
      return res.code(403).send({ error: 'browser_only' });
    }

    const found = own ?? (await new HubGrantRepository(opts.db).byId(grantId));
    if (!found) {
      return res.code(404).send({ error: 'not_found' });
    }

    const { grant, owner } = found;
    if (caller) {
      const access = await opts.hubAccess.accessTo(caller.person, grant.organizationId);
      if (!access.allowed || (access.rights.role !== 'admin' && grant.userId !== caller.person.userId)) {
        return res.code(404).send({ error: 'not_found' });
      }
    }

    const actor = caller?.person ?? { userId: grant.userId, email: owner.email };
    await opts.db.transaction(async (tx) => {
      const wasOpen = await new HubGrantRepository(tx).revoke(grant.id);
      if (!wasOpen || grant.kind === 'work') {
        return;
      }

      const [organization] = await tx
        .select({ slug: schema.organizations.slug })
        .from(schema.organizations)
        .where(eq(schema.organizations.id, grant.organizationId));
      await new AuditLogRepository(tx).addAuditLog({
        organizationId: grant.organizationId,
        organizationSlug: organization.slug,
        auditAction: 'agent_token.revoked',
        action: 'revoked',
        actorId: actor.userId,
        actorDisplayName: actor.email,
        actorType: 'user',
        agentName: caller ? undefined : (grant.name ?? undefined),
        auditableType: 'agent_token',
        auditableDisplayName: grant.name ?? '',
        targetId: grant.userId,
        targetType: 'user',
        targetDisplayName: owner.email,
      });
    });

    return res.code(204).send();
  });

  fastify.put('/graph-links/:hubGraphId', async (req, res) => {
    const params = graphLinkParams.safeParse(req.params);
    if (!params.success) {
      return invalid(res, params.error);
    }

    const body = graphLinkBody.safeParse(req.body);
    if (!body.success) {
      return invalid(res, body.error);
    }

    const { hubGraphId } = params.data;
    const { organizationId, graphId } = body.data;
    const links = new HubGraphLinkRepository(opts.db);
    if (!graphId) {
      await links.remove({ organizationId, hubGraphId });
      return res.code(204).send();
    }

    const linked = await links.set({ organizationId, hubGraphId, federatedGraphId: graphId });
    return linked.ok ? res.code(204).send() : res.code(404).send({ error: 'not_found' });
  });

  fastify.get('/graphs', async (req, res) => {
    const query = organizationQuery.safeParse(req.query);
    if (!query.success) {
      return invalid(res, query.error);
    }

    const graphs = await new HubGraphRepository(opts.db).list(query.data.organizationId);
    return graphs ? { graphs } : res.code(404).send({ error: 'not_found' });
  });

  fastify.get('/graphs/:graphId/schemas', async (req, res) => {
    const params = graphParams.safeParse(req.params);
    if (!params.success) {
      return invalid(res, params.error);
    }

    const query = schemasQuery.safeParse(req.query);
    if (!query.success) {
      return invalid(res, query.error);
    }

    const schemas = await new HubGraphRepository(opts.db).schemasOf({
      organizationId: query.data.organizationId,
      graphId: params.data.graphId,
      knownSchemaVersionId: query.data.known,
    });
    return schemas ?? res.code(404).send({ error: 'not_found' });
  });

  fastify.get('/members', async (req, res) => {
    const query = organizationQuery.safeParse(req.query);
    if (!query.success) {
      return invalid(res, query.error);
    }

    const members = await opts.hubAccess.rightsOfMembers(query.data.organizationId);
    if (!members) {
      return res.code(404).send({ error: 'not_found' });
    }

    return { rights: members.map((entry) => ({ ...entry, role: entry.role ?? null })) };
  });

  fastify.post('/organizations', async (req, res) => {
    const body = organizationsBody.safeParse(req.body);
    if (!body.success) {
      return invalid(res, body.error);
    }

    const organizations = await opts.db
      .select({
        id: schema.organizations.id,
        slug: schema.organizations.slug,
        name: schema.organizations.name,
        memberIds: sql<string[]>`coalesce(
          json_agg(${schema.organizationsMembers.userId}) filter (where ${schema.organizationsMembers.userId} is not null),
          '[]'
        )`,
      })
      .from(schema.organizations)
      .leftJoin(
        schema.organizationsMembers,
        and(
          eq(schema.organizationsMembers.organizationId, schema.organizations.id),
          eq(schema.organizationsMembers.active, true),
        ),
      )
      .where(inArray(schema.organizations.id, body.data.ids))
      .groupBy(schema.organizations.id)
      .orderBy(asc(schema.organizations.id));
    return { organizations };
  });

  fastify.post('/audit-logs', { bodyLimit: maxAuditLogBytes }, async (req, res) => {
    const body = auditLogBody.safeParse(req.body);
    if (!body.success) {
      return invalid(res, body.error);
    }

    const parsed = body.data.entries.map((entry) => auditLogEntry.safeParse(entry));
    const stored = await new AuditLogRepository(opts.db).addHubEntries(
      parsed.flatMap((entry) => (entry.success ? [entry.data] : [])),
    );

    let next = 0;
    const results = parsed.map((entry, index): HubAuditLogResult => {
      if (entry.success) {
        return stored[next++];
      }

      const named = z.object({ id: z.string() }).safeParse(body.data.entries[index]);
      return { id: named.success ? named.data.id : '', status: 'refused', reason: 'invalid_entry' };
    });
    return { results };
  });

  done();
};

export default fp(plugin, {
  encapsulate: true,
});
