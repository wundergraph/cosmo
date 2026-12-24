import { describe, expect, test } from 'vitest';
import { envVariables } from '../../src/core/env.schema.js';

const { ALLOWED_REDIRECT_ORIGINS: origins, HUB_SERVICE_SECRET: secret } = envVariables.shape;

describe('The configuration for Hub', () => {
  test.each([
    [undefined, []],
    ['', []],
    ['https://hub.example.com', ['https://hub.example.com']],
    [
      'https://hub.example.com/, https://hub.example.com:8443/a?b=1',
      ['https://hub.example.com', 'https://hub.example.com:8443'],
    ],
  ])('The return addresses %o allow the origins %o', (value, expected) => {
    expect(origins.parse(value)).toEqual(expected);
  });

  test.each(['hub.example.com', 'javascript:alert(1)', '*'])('The return address %o is refused', (value) => {
    expect(origins.safeParse(value).success).toBe(false);
  });

  test('The secret of Hub may be missing or empty, and has at least 32 characters', () => {
    expect(secret.parse(undefined)).toBeUndefined();
    expect(secret.parse('')).toBeUndefined();
    expect(secret.parse('a'.repeat(32))).toBe('a'.repeat(32));
    expect(secret.safeParse('a'.repeat(31)).success).toBe(false);
  });
});
