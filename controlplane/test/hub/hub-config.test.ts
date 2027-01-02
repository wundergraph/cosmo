import { describe, expect, test } from 'vitest';
import { envVariables } from '../../src/core/env.schema.js';

const {
  ALLOWED_REDIRECT_ORIGINS: origins,
  HUB_SERVICE_SECRET,
  HUB_WEBHOOK_SECRET,
  HUB_WEBHOOK_URL: address,
} = envVariables.shape;

const url = 'http://localhost:3000';
const otherSettings = {
  ALLOWED_ORIGINS: url,
  WEB_BASE_URL: url,
  CDN_BASE_URL: url,
  AUTH_REDIRECT_URI: url,
  AUTH_JWT_SECRET: 'a'.repeat(32),
  AUTH_ADMISSION_JWT_SECRET: 'a'.repeat(32),
  DB_URL: 'postgresql://localhost:5432/controlplane',
  KC_REALM: 'cosmo',
  KC_CLIENT_ID: 'studio',
  KC_ADMIN_USER: 'admin',
  KC_ADMIN_PASSWORD: 'admin',
  KC_API_URL: url,
  KC_FRONTEND_URL: url,
  CLICKHOUSE_DSN: url,
  S3_STORAGE_URL: url,
};

const messages = (input: object) =>
  envVariables.safeParse({ ...otherSettings, ...input }).error?.issues.map(({ message }) => message);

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

  test.each([
    ['service', HUB_SERVICE_SECRET],
    ['webhook', HUB_WEBHOOK_SECRET],
  ])('The %s secret of Hub may be missing or empty, and has at least 32 characters', (_, secret) => {
    expect(secret.parse(undefined)).toBeUndefined();
    expect(secret.parse('')).toBeUndefined();
    expect(secret.parse('a'.repeat(32))).toBe('a'.repeat(32));
    expect(secret.safeParse('a'.repeat(31)).success).toBe(false);
  });

  test('The address for events may be missing or empty, and must be a web address', () => {
    expect(address.parse(undefined)).toBeUndefined();
    expect(address.parse('')).toBeUndefined();
    expect(address.parse('https://hub.example.com/events')).toBe('https://hub.example.com/events');
    expect(address.safeParse('hub.example.com').success).toBe(false);
  });

  test('The address for events requires the webhook secret', () => {
    expect(messages({ HUB_WEBHOOK_URL: 'https://hub.example.com/events' })).toEqual([
      'HUB_WEBHOOK_URL requires HUB_WEBHOOK_SECRET',
    ]);
    expect(
      messages({ HUB_WEBHOOK_URL: 'https://hub.example.com/events', HUB_WEBHOOK_SECRET: 'a'.repeat(32) }),
    ).toBeUndefined();
  });
});
