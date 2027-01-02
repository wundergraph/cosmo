import { afterAll, beforeAll, describe, expect, test, vi } from 'vitest';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { decrypt, encrypt } from '../../src/core/crypto/jwt.js';
import { OidcRepository } from '../../src/core/repositories/OidcRepository.js';
import { OrganizationLoginMethodRepository } from '../../src/core/repositories/OrganizationLoginMethodRepository.js';
import { OrganizationRepository } from '../../src/core/repositories/OrganizationRepository.js';
import { afterAllSetup, beforeAllSetup } from '../../src/core/test-util.js';
import type { UserSession } from '../../src/types/index.js';
import { hubUrl, startSignedInServer, studioUrl } from '../signed-in-server.js';

let dbname = '';
let app: Awaited<ReturnType<typeof startSignedInServer>>;

const session = (cookie?: string) =>
  app.server.inject({ method: 'GET', url: '/v1/auth/session', headers: cookie ? { cookie } : {} });

const readCookie = (cookie: string) =>
  decrypt<UserSession>({ token: cookie.slice(cookie.indexOf('=') + 1), secret: 'secret' });

const clearsSessionCookie = (header: string | string[] | undefined) =>
  [header ?? []].flat().some((cookie) => cookie.startsWith('cosmo_user_session=;'));

const logOut = (cookie?: string) =>
  app.server.inject({ method: 'GET', url: '/v1/auth/logout', headers: cookie ? { cookie } : {} });

describe('The routes under /v1/auth', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
    app = await startSignedInServer({ dbname });
  }, 60_000);

  afterAll(async () => {
    await app.close();
    await afterAllSetup(dbname);
  });

  describe('The session', () => {
    test('A signed-in person gets their name, email and organizations', async () => {
      const alice = app.setup.users.adminAliceCompanyA;
      const { cookie } = await app.signIn(alice.email);

      const answer = await session(cookie);

      expect(answer.statusCode).toBe(200);
      expect(answer.json()).toMatchObject({
        id: alice.userId,
        email: alice.email,
        fullName: 'Test User',
        organizations: [{ id: alice.organizationId, slug: alice.organizationSlug }],
      });
    });

    test('A request without a cookie is answered with 401 and clears the cookie', async () => {
      const answer = await session();

      expect(answer.statusCode).toBe(401);
      expect(clearsSessionCookie(answer.headers['set-cookie'])).toBe(true);
    });

    test.each([
      ['is not a token', 'cosmo_user_session=rubbish'],
      ['has five parts that cannot be decrypted', 'cosmo_user_session=eyJhbGciOiJkaXIiLCJlbmMiOiJBMjU2R0NNIn0..a.b.c'],
    ])('A cookie that %s is answered with 401 and is cleared', async (_, cookie) => {
      const answer = await session(cookie);

      expect(answer.statusCode).toBe(401);
      expect(clearsSessionCookie(answer.headers['set-cookie'])).toBe(true);
    });

    test('A cookie that was encrypted with another secret is answered with 401 and is cleared', async () => {
      const token = await encrypt<UserSession>({ token: { sessionId: 'a', iss: 'b' }, secret: 'another secret' });

      const answer = await session(`cosmo_user_session=${token}`);

      expect(answer.statusCode).toBe(401);
      expect(clearsSessionCookie(answer.headers['set-cookie'])).toBe(true);
    });

    test('While Keycloak is broken the answer is 503, and the same cookie works again afterwards', async () => {
      const { cookie } = await app.signIn(app.setup.users.adminBobCompanyA!.email);

      app.keycloak.setFault({ status: 500 });
      const during = await session(cookie);
      app.keycloak.setFault(undefined);
      const after = await session(cookie);

      expect(during.statusCode).toBe(503);
      expect(clearsSessionCookie(during.headers['set-cookie'])).toBe(false);
      expect(after.statusCode).toBe(200);
    });

    test.each([
      ['Keycloak limits the calls', { status: 429 }, 503],
      ['the realm does not exist', { status: 404, body: { error: 'Realm does not exist' } }, 503],
      ['the token is no longer valid', { status: 401, body: { error: 'invalid_token' } }, 401],
    ])('When %s at the question who is signed in, the answer is %o and then %i', async (_, fault, status) => {
      const { cookie } = await app.signIn(app.setup.users.adminBobCompanyA!.email);

      app.keycloak.setFault({ ...fault, endpoint: 'userinfo' });
      const answer = await session(cookie);
      app.keycloak.setFault(undefined);

      expect(answer.statusCode).toBe(status);
      expect(clearsSessionCookie(answer.headers['set-cookie'])).toBe(status === 401);
    });

    test.each([
      ['Keycloak limits the calls', { status: 429 }, 503],
      ['Keycloak does not know the client', { status: 401, body: { error: 'invalid_client' } }, 503],
      ['the login has ended', { status: 400, body: { error: 'invalid_grant' } }, 401],
    ])('When %s at the renewal, the answer is %o and then %i', async (_, fault, status) => {
      const bob = app.setup.users.adminBobCompanyA!;
      const { cookie } = await app.signIn(bob.email);
      await app.expireAccessToken(bob.userId);

      app.keycloak.setFault({ ...fault, endpoint: 'token' });
      const answer = await session(cookie);
      app.keycloak.setFault(undefined);

      expect(answer.statusCode).toBe(status);
      expect(clearsSessionCookie(answer.headers['set-cookie'])).toBe(status === 401);
    });

    test('While the database is broken the answer is 503 and the cookie is kept', async (testContext) => {
      const memberships = vi
        .spyOn(OrganizationRepository.prototype, 'memberships')
        .mockRejectedValueOnce(new Error('connection terminated'));
      testContext.onTestFinished(() => memberships.mockRestore());
      const { cookie } = await app.signIn(app.setup.users.adminAliceCompanyA.email);

      const answer = await session(cookie);

      expect(answer.statusCode).toBe(503);
      expect(clearsSessionCookie(answer.headers['set-cookie'])).toBe(false);
    });
  });

  describe('The way of signing in', () => {
    test('Each browser keeps its own in the cookie, also after a renewal', async (testContext) => {
      const joe = app.setup.users.devJoeCompanyA!;
      testContext.onTestFinished(() => app.useProvider(joe.userId, undefined));
      const password = await app.signIn(joe.email);
      await app.useProvider(joe.userId, 'company-sso');
      const sso = await app.signIn(joe.email);
      const renewedAlias = async (cookie: string) => {
        const renewed = await app.renew(joe.userId, cookie);
        return (await readCookie(renewed)).idpAlias;
      };

      expect((await readCookie(password.cookie)).idpAlias).toBeNull();
      expect((await readCookie(sso.cookie)).idpAlias).toBe('company-sso');
      expect(await renewedAlias(password.cookie)).toBeNull();
      expect(await renewedAlias(sso.cookie)).toBe('company-sso');
    });

    test('The session and the platform RPCs follow the way of signing in that the cookie carries', async (testContext) => {
      const { userId, email, organizationId, organizationSlug } = app.setup.users.devJoeCompanyA!;
      const { db } = app.setup.server;
      const provider = await new OidcRepository(db).addOidcProvider({
        name: 'Company SSO',
        organizationId,
        endpoint: 'UNUSED',
        alias: 'company-sso',
      });
      const allowOnly = (allowedSsoProviderIds: string[]) =>
        new OrganizationLoginMethodRepository(db).setAllowedLoginMethods({
          organizationId,
          allowPasswordLogin: false,
          allowGoogleLogin: false,
          allowGithubLogin: false,
          allowedSsoProviderIds,
        });
      testContext.onTestFinished(async () => {
        await app.useProvider(userId, undefined);
        await allowOnly([]);
      });
      const password = await app.signIn(email);
      await app.useProvider(userId, 'company-sso');
      const sso = await app.signIn(email);
      await allowOnly([provider.id]);
      const isAllowed = async (cookie: string) => {
        const { organizations, loginMethod } = (await session(cookie)).json();
        const answer = await app.server.inject({
          method: 'POST',
          url: '/wg.cosmo.platform.v1.PlatformService/GetNamespaces',
          headers: { cookie, 'cosmo-org-slug': organizationSlug, 'content-type': 'application/json' },
          payload: '{}',
        });
        return {
          alias: loginMethod.ssoAlias,
          session: organizations[0].loginMethodAllowed,
          platform: answer.json().response.code === EnumStatusCode[EnumStatusCode.OK],
        };
      };

      const bySso = { alias: 'company-sso', session: true, platform: true };
      const byPassword = { alias: '', session: false, platform: false };
      expect(await isAllowed(sso.cookie)).toEqual(bySso);
      expect(await isAllowed(password.cookie)).toEqual(byPassword);
      expect(await isAllowed(sso.cookie)).toEqual(bySso);
    });

    test('A cookie from before the upgrade still works, and its renewal does not claim a way of signing in', async () => {
      const joe = app.setup.users.devJoeCompanyA!;
      const { cookie } = await app.signIn(joe.email);
      const { sessionId, iss } = await readCookie(cookie);
      const token = await encrypt<UserSession>({ token: { sessionId, iss }, secret: 'secret' });

      const renewed = await app.renew(joe.userId, `cosmo_user_session=${token}`);

      expect((await readCookie(renewed)).idpAlias).toBeUndefined();
      expect((await session(renewed)).statusCode).toBe(200);
    });
  });

  describe('The return address after the sign-in', () => {
    test.each([
      ['a page of Hub with a query of its own', `${hubUrl}/acme/graph/shop?a=1&b=2`],
      [
        'a page of Studio with an encoded address in its query',
        `${studioUrl}/acme?return=https%3A%2F%2Fx.test%2F%3Fq%3D1`,
      ],
    ])('A person comes back to %s, whole', async (_, returnTo) => {
      const { location } = await app.signIn(app.setup.users.adminAliceCompanyA.email, returnTo);

      expect(location).toBe(returnTo);
    });

    test.each([
      ['a host that begins like Hub', 'http://hub.cosmo.test.evil.test/'],
      ['another host under the same domain', 'http://other.cosmo.test/'],
      ['Hub with another scheme', 'https://hub.cosmo.test/'],
      ['Hub on another port', 'http://hub.cosmo.test:8080/'],
      ['Hub as the user name of another host', 'http://hub.cosmo.test@evil.test/'],
      ['an address without a scheme', '//evil.test'],
      ['a script', 'javascript:alert(1)'],
    ])('A person lands in Studio when the return address is %s', async (_, returnTo) => {
      const { location } = await app.signIn(app.setup.users.adminAliceCompanyA.email, returnTo);

      expect(location).toBe(studioUrl);
    });
  });

  describe('The log out', () => {
    test('A signed-in person is signed out', async () => {
      const { cookie } = await app.signIn(app.setup.users.viewerTimCompanyA!.email);

      const answer = await logOut(cookie);

      expect(answer.statusCode).toBe(302);
      expect(answer.headers.location).toContain('/protocol/openid-connect/logout');
      expect((await session(cookie)).statusCode).toBe(401);
    });

    test.each([
      ['without a cookie', undefined],
      ['with a cookie that cannot be read', 'cosmo_user_session=rubbish'],
    ])('A person %s lands on the login page', async (_, cookie) => {
      const answer = await logOut(cookie);

      expect(answer.statusCode).toBe(302);
      expect(answer.headers.location).toBe(`${studioUrl}/login`);
      expect(clearsSessionCookie(answer.headers['set-cookie'])).toBe(true);
    });
  });
});
