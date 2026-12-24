import { afterEach, describe, expect, test, vi } from 'vitest';
import { discoverHubUrl, hubAgentsUrl, hubGraphUrl, hubOrganizationUrl, offeredRoles, parseHubUrl } from '@/lib/hub';

const hubRolesOffered = () =>
  offeredRoles()
    .map((role) => role.key)
    .filter((key) => key.startsWith('hub-'));

afterEach(() => {
  vi.unstubAllEnvs();
});

describe('parseHubUrl', () => {
  test.each([
    ['https://hub.example.com', 'https://hub.example.com'],
    ['http://hub.localhost:3100/', 'http://hub.localhost:3100'],
    ['https://example.com/hub/', 'https://example.com/hub'],
  ])('%s is an address of Hub', (hubUrl, expected) => {
    expect(parseHubUrl(hubUrl)).toBe(expected);
  });

  test.each([
    undefined,
    '',
    'APP_NEXT_HUB_URL',
    'hub.example.com',
    'javascript:alert(1)',
    'ftp://hub.example.com',
    'https://hub.example.com/?lang=en',
    'https://hub.example.com/#start',
  ])('%s is no address of Hub', (hubUrl) => {
    expect(parseHubUrl(hubUrl)).toBeUndefined();
  });
});

describe('an installation with a Hub', () => {
  test('links to the organization, the graph and the Agents page in its own Hub', () => {
    vi.stubEnv('NEXT_PUBLIC_HUB_URL', 'https://hub.example.com/');

    expect(hubOrganizationUrl('acme')).toBe('https://hub.example.com/acme');
    expect(hubAgentsUrl('acme')).toBe('https://hub.example.com/acme/agent-mcp');
    expect(hubGraphUrl({ organizationSlug: 'acme', namespace: 'pre prod', graph: 'shop&co' })).toBe(
      'https://hub.example.com/acme/open?namespace=pre+prod&graph=shop%26co',
    );
  });

  test('leads from the onboarding card to its own Hub', () => {
    vi.stubEnv('NEXT_PUBLIC_HUB_URL', 'https://hub.example.com');

    expect(discoverHubUrl()).toBe(
      'https://hub.example.com/?utm_source=cosmo&utm_content=onboarding&utm_medium=internal',
    );
  });

  test('offers the three roles for Hub in the group editor', () => {
    vi.stubEnv('NEXT_PUBLIC_HUB_URL', 'https://hub.example.com');

    expect(hubRolesOffered()).toEqual(['hub-admin', 'hub-editor', 'hub-viewer']);
  });
});

describe('an installation whose image still has the placeholder for the address of Hub', () => {
  test('has no links to a Hub of its own', () => {
    vi.stubEnv('NEXT_PUBLIC_HUB_URL', 'APP_NEXT_HUB_URL');

    expect(hubOrganizationUrl('acme')).toBeUndefined();
    expect(hubAgentsUrl('acme')).toBeUndefined();
    expect(hubGraphUrl({ organizationSlug: 'acme', namespace: 'default', graph: 'shop' })).toBeUndefined();
  });

  test('leads from the onboarding card to the hosted Hub', () => {
    vi.stubEnv('NEXT_PUBLIC_HUB_URL', 'APP_NEXT_HUB_URL');

    expect(discoverHubUrl()).toBe(
      'https://hub.wundergraph.com/login?utm_source=cosmo&utm_content=onboarding&utm_medium=internal',
    );
  });

  test('offers no roles for Hub in the group editor', () => {
    vi.stubEnv('NEXT_PUBLIC_HUB_URL', 'APP_NEXT_HUB_URL');

    expect(hubRolesOffered()).toEqual([]);
  });
});
