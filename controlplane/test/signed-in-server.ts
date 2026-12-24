import { createServer } from 'node:http';
import { connect, createServer as createTcpServer, type AddressInfo } from 'node:net';
import { eq } from 'drizzle-orm';
import { expect } from 'vitest';
import build, { type BuildConfig } from '../src/core/build-server.js';
import * as schema from '../src/db/schema.js';
import type Keycloak from '../src/core/services/Keycloak.js';
import { isAlreadyExistsError, keycloakClientOptions, TEST_REALM } from './keycloak-test-utils.js';
import { SetupTest } from './test-util.js';

export const studioUrl = 'http://studio.cosmo.test';
export const hubUrl = 'http://hub.cosmo.test';
export const hubServiceSecret = 'a-service-secret-of-more-than-32-characters';
const callbackUrl = 'http://localhost:3001/v1/auth/callback';
const browserClientId = 'cosmo-test-browser';
const password = 'wunder@123';

async function startKeycloakGateway() {
  let fault: { status: number; body?: object; endpoint?: 'token' | 'userinfo' } | undefined;
  const gateway = createServer(async (req, res) => {
    if (fault && (!fault.endpoint || req.url?.endsWith(`/${fault.endpoint}`))) {
      res.writeHead(fault.status, { 'content-type': 'application/json' }).end(JSON.stringify(fault.body ?? {}));
      return;
    }

    const chunks: Buffer[] = [];
    for await (const chunk of req) {
      chunks.push(chunk);
    }
    const headers = new Headers();
    for (const name of ['authorization', 'content-type']) {
      const value = req.headers[name];
      if (typeof value === 'string') {
        headers.set(name, value);
      }
    }
    const answer = await fetch(keycloakClientOptions.apiUrl + req.url, {
      method: req.method,
      headers,
      body: chunks.length > 0 ? Buffer.concat(chunks) : undefined,
    });
    res.writeHead(answer.status, { 'content-type': answer.headers.get('content-type') ?? 'text/plain' });
    res.end(Buffer.from(await answer.arrayBuffer()));
  });
  await new Promise<void>((resolve) => gateway.listen(0, resolve));

  return {
    url: `http://localhost:${(gateway.address() as AddressInfo).port}`,
    setFault(value: typeof fault) {
      fault = value;
    },
    close: () => new Promise((resolve) => gateway.close(resolve)),
  };
}

async function startOwnRedisDatabase() {
  const select = '*2\r\n$6\r\nSELECT\r\n$1\r\n1\r\n';
  const selected = '+OK\r\n';
  const gateway = createTcpServer((client) => {
    const redis = connect(6379, 'localhost', () => redis.write(select));
    redis.once('data', (answer) => {
      client.write(answer.subarray(selected.length));
      redis.pipe(client);
      client.pipe(redis);
    });
    client.on('error', () => redis.destroy());
    redis.on('error', () => client.destroy());
    client.on('close', () => redis.destroy());
  });
  await new Promise<void>((resolve) => gateway.listen(0, resolve));

  gateway.unref();

  return (gateway.address() as AddressInfo).port;
}

async function startEmptyFileStorage() {
  const storage = createServer((_, res) => {
    res.writeHead(200, { 'content-type': 'application/xml' });
    res.end('<ListBucketResult><KeyCount>0</KeyCount><IsTruncated>false</IsTruncated></ListBucketResult>');
  });
  await new Promise<void>((resolve) => storage.listen(0, resolve));

  return {
    url: `http://localhost:${(storage.address() as AddressInfo).port}`,
    close: () => new Promise((resolve) => storage.close(resolve)),
  };
}

async function createBrowserClient(keycloakClient: Keycloak) {
  await keycloakClient.authenticateClient();
  try {
    await keycloakClient.client.clients.create({
      realm: TEST_REALM,
      clientId: browserClientId,
      enabled: true,
      publicClient: true,
      directAccessGrantsEnabled: true,
      standardFlowEnabled: true,
      redirectUris: [`${callbackUrl}*`],
      // Keycloak sets identity_provider only for a real provider, so the tests carry it in an attribute of the user.
      protocolMappers: [
        {
          name: 'identity_provider',
          protocol: 'openid-connect',
          protocolMapper: 'oidc-usermodel-attribute-mapper',
          config: {
            'user.attribute': 'company_name',
            'claim.name': 'identity_provider',
            'jsonType.label': 'String',
            'id.token.claim': 'true',
            'access.token.claim': 'true',
            'userinfo.token.claim': 'true',
          },
        },
      ],
      attributes: { 'client.use.lightweight.access.token.enabled': 'false', 'post.logout.redirect.uris': '+' },
    });
  } catch (error: unknown) {
    if (!isAlreadyExistsError(error)) {
      throw error;
    }
  }
}

const setCookies = (header: string | string[] | undefined) => (header === undefined ? [] : [header].flat());

export const cookieFrom = (header: string | string[] | undefined, name: string) =>
  setCookies(header)
    .map((cookie) => cookie.split(';')[0])
    .find((cookie) => cookie.startsWith(`${name}=`) && cookie !== `${name}=`);

export async function startSignedInServer(input: {
  dbname: string;
  config?: Partial<BuildConfig>;
  enabledFeatures?: Parameters<typeof SetupTest>[0]['enabledFeatures'];
}) {
  const setup = await SetupTest({
    dbname: input.dbname,
    enableMultiUsers: true,
    enabledFeatures: input.enabledFeatures,
  });
  await createBrowserClient(setup.keycloakClient);
  const keycloak = await startKeycloakGateway();
  const storage = await startEmptyFileStorage();
  // The workers of this server must not take the jobs that another test file waits for.
  const redisPort = await startOwnRedisDatabase();

  const server = await build({
    logger: { level: 'silent' },
    allowedOrigins: [],
    allowedRedirectOrigins: [hubUrl],
    hubServiceSecret,
    auth: {
      secret: 'secret',
      redirectUri: callbackUrl,
      webBaseUrl: studioUrl,
      webErrorPath: '/error',
    },
    database: { url: `postgresql://postgres:changeme@localhost:5432/${input.dbname}` },
    keycloak: {
      loginRealm: 'master',
      realm: TEST_REALM,
      adminUser: 'admin',
      adminPassword: 'changeme',
      apiUrl: keycloak.url,
      frontendUrl: keycloakClientOptions.apiUrl,
      clientId: browserClientId,
    },
    slack: { clientID: '', clientSecret: '' },
    s3Storage: {
      url: `${storage.url}/cosmo`,
      region: 'auto',
      endpoint: storage.url,
      username: 'minio',
      password: 'changeme',
    },
    mailer: {
      smtpEnabled: false,
      smtpHost: '',
      smtpPort: 587,
      smtpUsername: '',
      smtpPassword: '',
      smtpSecure: false,
      smtpRequireTls: true,
    },
    redis: { host: 'localhost', port: redisPort },
    cdnBaseUrl: 'http://localhost:11000',
    admissionWebhook: { secret: 'secret' },
    ...input.config,
  });
  const address = await server.listen({ port: 0 });

  const signIn = async (email: string, returnTo?: string) => {
    const login = await server.inject({
      method: 'GET',
      url: '/v1/auth/login',
      query: returnTo === undefined ? {} : { redirectURL: returnTo },
    });
    const form = await fetch(login.headers.location!, { redirect: 'manual' });
    const action = (await form.text()).match(/action="([^"]+)"/)?.[1].replaceAll('&amp;', '&');
    expect(action, 'the sign-in form of Keycloak').toBeDefined();

    const submitted = await fetch(action!, {
      method: 'POST',
      redirect: 'manual',
      headers: {
        'content-type': 'application/x-www-form-urlencoded',
        cookie: form.headers
          .getSetCookie()
          .map((cookie) => cookie.split(';')[0])
          .join('; '),
      },
      body: new URLSearchParams({ username: email, password }),
    });
    const callback = new URL(submitted.headers.get('location')!);
    const answer = await server.inject({
      method: 'GET',
      url: callback.pathname + callback.search,
      headers: { cookie: cookieFrom(login.headers['set-cookie'], 'cosmo_pkce_code_verifier')! },
    });

    return {
      cookie: cookieFrom(answer.headers['set-cookie'], 'cosmo_user_session')!,
      location: answer.headers.location,
    };
  };

  const useProvider = async (userId: string, alias: string | undefined) => {
    await setup.keycloakClient.authenticateClient();
    const { users } = setup.keycloakClient.client;
    const user = await users.findOne({ realm: TEST_REALM, id: userId });
    await users.update(
      { realm: TEST_REALM, id: userId },
      { ...user, attributes: { ...user?.attributes, company_name: alias ? [alias] : [] } },
    );
  };

  const expireAccessToken = async (userId: string) => {
    const expired = `h.${Buffer.from(JSON.stringify({ exp: 1 })).toString('base64url')}.s`;
    await setup.server.db
      .update(schema.sessions)
      .set({ accessToken: expired })
      .where(eq(schema.sessions.userId, userId));
  };

  const renew = async (userId: string, cookie: string) => {
    await expireAccessToken(userId);
    const answer = await server.inject({ method: 'GET', url: '/v1/auth/session', headers: { cookie } });
    expect(answer.statusCode).toBe(200);
    return cookieFrom(answer.headers['set-cookie'], 'cosmo_user_session')!;
  };

  const cliToken = async (email: string) => {
    const answer = await fetch(`${keycloakClientOptions.apiUrl}/realms/${TEST_REALM}/protocol/openid-connect/token`, {
      method: 'POST',
      body: new URLSearchParams({
        grant_type: 'password',
        client_id: browserClientId,
        scope: 'openid profile email',
        username: email,
        password,
      }),
    });
    return ((await answer.json()) as { access_token: string }).access_token;
  };

  return {
    setup,
    server,
    address,
    keycloak,
    signIn,
    cliToken,
    useProvider,
    renew,
    expireAccessToken,
    async close() {
      await server.close();
      await keycloak.close();
      await storage.close();
      await setup.server.close();
    },
  };
}
