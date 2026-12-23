import { describe, expect, test } from 'vitest';
import { audiences, signJwtHS256 } from '../src/core/crypto/jwt.js';
import { hasGraphToken } from '../src/core/services/Authentication.js';

const bearer = (token: string) => new Headers({ authorization: `Bearer ${token}` });

describe('hasGraphToken', () => {
  test('a request with a graph token in the Authorization header has a graph token', async () => {
    const graphToken = await signJwtHS256({
      secret: 'secret',
      token: {
        federated_graph_id: '00000000-0000-4000-8000-000000000001',
        organization_id: '00000000-0000-4000-8000-000000000002',
        aud: audiences.cosmoGraphKey,
      },
    });

    expect(hasGraphToken(bearer(graphToken))).toBe(true);
  });

  test('a request with an API key in the Authorization header does not have a graph token', () => {
    expect(hasGraphToken(bearer('cosmo_0123456789abcdef'))).toBe(false);
  });

  test('a request with a user access token without a federated graph ID claim does not have a graph token', async () => {
    const accessToken = await signJwtHS256({ secret: 'secret', token: { sub: 'user-id', email: 'user@example.com' } });

    expect(hasGraphToken(bearer(accessToken))).toBe(false);
  });

  test('a request with a bearer token that is not a JWT does not have a graph token', () => {
    expect(hasGraphToken(bearer('not-a-jwt'))).toBe(false);
  });

  test('a request without an Authorization header does not have a graph token', () => {
    expect(hasGraphToken(new Headers({ cookie: 'cosmo_user_session=session' }))).toBe(false);
  });
});
