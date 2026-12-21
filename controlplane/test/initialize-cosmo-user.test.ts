import { randomUUID } from 'node:crypto';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { PlatformEventName } from '@wundergraph/cosmo-connect/dist/notifications/events_pb';
import { afterAll, afterEach, beforeAll, describe, expect, onTestFinished, test, vi } from 'vitest';
import { afterAllSetup, beforeAllSetup } from '../src/core/test-util.js';
import { UserRepository } from '../src/core/repositories/UserRepository.js';
import { OrganizationRepository } from '../src/core/repositories/OrganizationRepository.js';
import Keycloak from '../src/core/services/Keycloak.js';
import { SetupTest } from './test-util.js';
import { TEST_DIRECT_GRANT_CLIENT_ID } from './keycloak-test-utils.js';

let dbname = '';

describe('initializeCosmoUser', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
  });

  afterEach(() => {
    vi.clearAllMocks();
  });

  afterAll(async () => {
    await afterAllSetup(dbname);
  });

  test.each(['', '     '])('should return `Bad Request` when token is empty or whitespace', async (token: string) => {
    const { client, server } = await SetupTest({ dbname });
    onTestFinished(() => server.close());

    const response = await client.initializeCosmoUser({ token });
    expect(response.response?.code).toBe(EnumStatusCode.ERR_BAD_REQUEST);
  });

  test('that an invalid token returns `Bad Request`', async (testContext) => {
    const { client, server } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const response = await client.initializeCosmoUser({ token: 'not.avalid.token' });
    expect(response.response?.code).toBe(EnumStatusCode.ERR_BAD_REQUEST);
  });

  test('that a request with an invalid access token is rejected', async (testContext) => {
    const { client, server } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const initializeCosmoUserResponse = await client.initializeCosmoUser({
      // The token was obtained from jwt.io
      token:
        'eyJhbGciOiJSUzUxMiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkpvaG4gRG9lIiwiYWRtaW4iOnRydWUsImlhdCI6MTUxNjIzOTAyMn0.jYW04zLDHfR1v7xdrW3lCGZrMIsVe0vWCfVkN2DRns2c3MN-mcp_-RE6TN9umSBYoNV-mnb31wFf8iun3fB6aDS6m_OXAiURVEKrPFNGlR38JSHUtsFzqTOj-wFrJZN4RwvZnNGSMvK3wzzUriZqmiNLsG8lktlEn6KA4kYVaM61_NpmPHWAjGExWv7cjHYupcjMSmR8uMTwN5UuAwgW6FRstCJEfoxwb0WKiyoaSlDuIiHZJ0cyGhhEmmAPiCwtPAwGeaL1yZMcp0p82cpTQ5Qb-7CtRov3N4DcOHgWYk6LomPR5j5cCkePAz87duqyzSMpCB0mCOuE3CU2VMtGeQ',
    });
    expect(initializeCosmoUserResponse?.response?.code).toBe(EnumStatusCode.ERR_BAD_REQUEST);
  });

  test('that a user that already exists in Cosmo is not modified', async (testContext) => {
    const { client, server, keycloakClient, users, realm } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const signIn = createSignInFn({ keycloakBaseUrl: keycloakClient.client.baseUrl, realm });

    const userRepo = new UserRepository(server.log, server.db);
    const orgRepo = new OrganizationRepository(server.log, server.db);

    // Make sure that the user exists in the database
    const user = await userRepo.byEmail(users.adminAliceCompanyA.email);
    expect(user).not.toBeNull();

    // Make sure that the user is a member of at least one organization
    const orgMemberships = await orgRepo.memberships({ userId: user!.id });
    expect(orgMemberships.length).toBe(1);

    // Authenticate the user to get an ID token
    const { access_token: token } = await signIn(users.adminAliceCompanyA.email, 'wunder@123');

    // Initialize the user in the database by accessing the RPC
    const initializeCosmoUserResponse = await client.initializeCosmoUser({ token });
    expect(initializeCosmoUserResponse?.response?.code).toBe(EnumStatusCode.OK);
  });

  test('that the user registered webhook includes the signup details stored in Keycloak', async (testContext) => {
    const { client, server, keycloakClient, realm, platformWebhooks } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const signIn = createSignInFn({ keycloakBaseUrl: keycloakClient.client.baseUrl, realm });
    const userEmail = randomUUID() + '@wg.com';
    const keycloakUserId = await createKeycloakUser(keycloakClient, realm, userEmail, {
      company_name: ['Acme Inc.'],
      use_case: ['migrating_from_apollo'],
      current_setup: ['rest_to_graphql'],
      marketing_opt_in: ['true'],
    });

    const { access_token: token } = await signIn(userEmail, 'wunder@123');
    const response = await client.initializeCosmoUser({ token });
    expect(response.response?.code).toBe(EnumStatusCode.OK);

    expect(platformWebhooks.sentEvents).toEqual([
      {
        eventName: PlatformEventName.USER_REGISTER_SUCCESS,
        eventPayload: {
          user_id: keycloakUserId,
          user_email: userEmail,
          user_first_name: 'Fake',
          user_last_name: 'User',
          utm_source: undefined,
          utm_medium: undefined,
          utm_campaign: undefined,
          utm_content: undefined,
          utm_term: undefined,
          company_name: 'Acme Inc.',
          use_case: 'migrating_from_apollo',
          current_setup: 'rest_to_graphql',
          marketing_opt_in: true,
        },
      },
    ]);
  });

  test('that the user registered webhook reports a declined marketing opt-in as false', async (testContext) => {
    const { client, server, keycloakClient, realm, platformWebhooks } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const signIn = createSignInFn({ keycloakBaseUrl: keycloakClient.client.baseUrl, realm });
    const userEmail = randomUUID() + '@wg.com';
    const keycloakUserId = await createKeycloakUser(keycloakClient, realm, userEmail, {
      marketing_opt_in: ['false'],
    });

    const { access_token: token } = await signIn(userEmail, 'wunder@123');
    const response = await client.initializeCosmoUser({ token });
    expect(response.response?.code).toBe(EnumStatusCode.OK);

    expect(platformWebhooks.sentEvents).toStrictEqual([
      {
        eventName: PlatformEventName.USER_REGISTER_SUCCESS,
        eventPayload: {
          user_id: keycloakUserId,
          user_email: userEmail,
          user_first_name: 'Fake',
          user_last_name: 'User',
          utm_source: undefined,
          utm_medium: undefined,
          utm_campaign: undefined,
          utm_content: undefined,
          utm_term: undefined,
          company_name: undefined,
          use_case: undefined,
          current_setup: undefined,
          marketing_opt_in: false,
        },
      },
    ]);
  });

  test('that the user registered webhook is still sent when the signup details lookup fails', async (testContext) => {
    const { client, server, keycloakClient, realm, platformWebhooks } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const signIn = createSignInFn({ keycloakBaseUrl: keycloakClient.client.baseUrl, realm });
    const userEmail = randomUUID() + '@wg.com';
    const keycloakUserId = await createKeycloakUser(keycloakClient, realm, userEmail, {
      company_name: ['Acme Inc.'],
    });
    vi.spyOn(keycloakClient, 'getUserAttributes').mockRejectedValueOnce(new Error('Keycloak unavailable'));

    const { access_token: token } = await signIn(userEmail, 'wunder@123');
    const response = await client.initializeCosmoUser({ token });
    expect(response.response?.code).toBe(EnumStatusCode.OK);

    expect(platformWebhooks.sentEvents).toEqual([
      {
        eventName: PlatformEventName.USER_REGISTER_SUCCESS,
        eventPayload: {
          user_id: keycloakUserId,
          user_email: userEmail,
          user_first_name: 'Fake',
          user_last_name: 'User',
          utm_source: undefined,
          utm_medium: undefined,
          utm_campaign: undefined,
          utm_content: undefined,
          utm_term: undefined,
        },
      },
    ]);
  });

  test('that a user that does not exists in Cosmo is initialized correctly', async (testContext) => {
    const { client, server, keycloakClient, realm } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const signIn = createSignInFn({ keycloakBaseUrl: keycloakClient.client.baseUrl, realm });

    const userEmail = randomUUID() + '@wg.com';
    const userRepo = new UserRepository(server.log, server.db);
    const orgRepo = new OrganizationRepository(server.log, server.db);

    // To simulate that the was just created in Keycloak without going through any Cosmo process
    // (AKA setting everything in Keycloak), we are going to manually create the user in Keycloak
    const { id: keycloakUserId } = await keycloakClient.client.users.create({
      email: userEmail,
      enabled: true,
      emailVerified: true,
      firstName: 'Fake',
      lastName: 'User',
      realm,
      credentials: [
        {
          type: 'password',
          value: 'wunder@123',
          temporary: false,
        },
      ],
    });

    // Ensure that the user does not exist in the database
    let user = await userRepo.byEmail(userEmail);
    expect(user).toBeNull();

    // Authenticate the new user to get an ID token
    const { access_token: token } = await signIn(userEmail, 'wunder@123');

    // Initialize the user in the database by accessing the RPC
    const initializeCosmoUserResponse = await client.initializeCosmoUser({ token });
    expect(initializeCosmoUserResponse?.response?.code).toBe(EnumStatusCode.OK);

    // Ensure that everything is initialized as expected
    user = await userRepo.byEmail(userEmail);
    expect(user?.id).toBe(keycloakUserId);

    const orgMemberships = await orgRepo.memberships({ userId: keycloakUserId });
    expect(orgMemberships.length).toBe(1);

    // Ensure that the user has been added to the corresponding groups in Keycloak
    const keycloakGroups = await keycloakClient.getKeycloakUserGroups({ realm, userID: keycloakUserId });
    expect(keycloakGroups.length).toBe(1);
    expect(keycloakGroups[0].path).toBe(`/${orgMemberships[0].slug}/admin`);
  });
});

async function createKeycloakUser(
  keycloakClient: Keycloak,
  realm: string,
  email: string,
  attributes?: Record<string, string[]>,
) {
  const { id } = await keycloakClient.client.users.create({
    email,
    enabled: true,
    emailVerified: true,
    firstName: 'Fake',
    lastName: 'User',
    realm,
    attributes,
    credentials: [{ type: 'password', value: 'wunder@123', temporary: false }],
  });
  return id;
}

type AuthResponse = {
  access_token: string;
};

function createSignInFn({ keycloakBaseUrl, realm }: { keycloakBaseUrl: string; realm: string }) {
  return async (username: string, password: string): Promise<AuthResponse> => {
    const response = await fetch(`${keycloakBaseUrl}/realms/${realm}/protocol/openid-connect/token`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
      body: new URLSearchParams({
        grant_type: 'password',
        client_id: TEST_DIRECT_GRANT_CLIENT_ID,
        username,
        password,
        scope: 'openid',
      }),
    });

    if (!response.ok) {
      throw new Error(`Failed to authenticate user: ${response.statusText}`);
    }

    const respObj = (await response.json()) as AuthResponse;
    if (!respObj.access_token) {
      throw new Error('No ID token returned from Keycloak');
    }

    return respObj;
  };
}
