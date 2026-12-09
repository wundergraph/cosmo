import { createHandlerContext, type HandlerContext } from '@connectrpc/connect';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { PlatformService } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { pino } from 'pino';
import { describe, expect, test, vi } from 'vitest';
import platformService from '../src/core/bufservices/PlatformService.js';
import { AuthenticationError } from '../src/core/errors/errors.js';
import type { RouterOptions } from '../src/core/routes.js';
import type { Authenticator } from '../src/core/services/Authentication.js';
import { RBACEvaluator } from '../src/core/services/RBACEvaluator.js';
import { isAllowedWhileActingAsStaff } from '../src/core/services/StaffAccess.js';
import type { AuthContext } from '../src/types/index.js';

function serviceWith(authenticate: Authenticator['authenticate']) {
  const authenticator = { authenticate, authenticateRouter: vi.fn(), getUserInfo: vi.fn() } as Authenticator;
  return platformService({ authenticator, logger: pino({ level: 'silent' }) } as unknown as RouterOptions);
}

function inviteUserContext(): HandlerContext {
  const method = PlatformService.method.inviteUser;
  return createHandlerContext({
    service: PlatformService,
    method,
    protocolName: 'connect',
    requestMethod: 'POST',
    url: `/${PlatformService.typeName}/${method.name}`,
    requestHeader: new Headers(),
  });
}

/** A member of the organization who is not an admin, so the handler refuses before touching the database. */
const viewerContext = {
  auth: 'cookie',
  userId: 'user',
  userDisplayName: 'user@example.com',
  organizationId: 'organization',
  organizationSlug: 'organization',
  organizationDeactivated: false,
  rbac: new RBACEvaluator([], 'user'),
  hasStaffAccess: false,
  isActingAsStaff: false,
} satisfies AuthContext;

describe('The staff gate on the platform service', () => {
  test('A request that fails to authenticate on a gated RPC gets the authentication error', async () => {
    const service = serviceWith(() =>
      Promise.reject(new AuthenticationError(EnumStatusCode.ERROR_NOT_AUTHENTICATED, 'Not authenticated')),
    );

    const response = await service.inviteUser!({ email: 'user@example.com', groups: [] } as never, inviteUserContext());

    expect(response.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHENTICATED);
  });

  test('A gated RPC authenticates the request once, though both the gate and the handler need the auth context', async () => {
    const authenticate = vi.fn(() => Promise.resolve(viewerContext));
    const service = serviceWith(authenticate);

    await service.inviteUser!({ email: 'user@example.com', groups: [] } as never, inviteUserContext());

    expect(authenticate).toHaveBeenCalledTimes(1);
  });

  // A new RPC marked as having no side effects is open to staff without anyone adding it to a list. This makes it show
  // up in review.
  test('The platform RPCs open to staff acting as staff are the ones in the snapshot', () => {
    const openMethods = PlatformService.methods
      .map((method) => method.localName)
      .filter((name) => isAllowedWhileActingAsStaff(name))
      .sort();

    expect(openMethods).toMatchSnapshot();
  });
});
