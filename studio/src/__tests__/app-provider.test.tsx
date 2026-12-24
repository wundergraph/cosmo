import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { cleanup, render, screen, waitFor } from '@testing-library/react';
import { useContext } from 'react';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { AppProvider, UserContext } from '@/components/app-provider';

const router = vi.hoisted(() => ({
  isReady: true,
  basePath: '',
  pathname: '/[organizationSlug]/graphs',
  asPath: '',
  query: { organizationSlug: 'acme' },
  replace: vi.fn(),
}));

vi.mock('next/router', () => ({ useRouter: () => router }));
vi.mock('@/hooks/use-cookie-organization', () => ({ useCookieOrganization: () => ['acme', setOrganizationCookie] }));
vi.mock('@/hooks/use-osano-consent', () => ({ useOsanoConsent: () => false }));
vi.mock('@/lib/track', () => ({ identify: vi.fn() }));
vi.mock('@/pages/account/join', () => ({ default: () => null }));
vi.mock('@/components/dashboard/workspace-provider', () => ({
  WorkspaceProvider: ({ children }: { children: React.ReactNode }) => children,
}));

const setOrganizationCookie = vi.hoisted(() => vi.fn());
const session = {
  id: 'ana',
  email: 'ana@acme.com',
  organizations: [{ id: 'acme', slug: 'acme', name: 'Acme', groups: [], features: [] }],
  invitations: [],
};
const answers = {
  200: () => Response.json(session),
  401: () => new Response(null, { status: 401 }),
  503: () => new Response(null, { status: 503 }),
};
const fetchMock = vi.fn<() => Promise<Response>>();

function Page() {
  return <span>{useContext(UserContext)?.email ?? 'nobody yet'}</span>;
}

const queryClient = new QueryClient();
const studio = () => (
  <QueryClientProvider client={queryClient}>
    <AppProvider>
      <Page />
    </AppProvider>
  </QueryClientProvider>
);

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  vi.stubGlobal('fetch', fetchMock);
  vi.stubEnv('NEXT_PUBLIC_COSMO_CP_URL', 'https://cosmo.acme.com');
  vi.stubEnv('NEXT_PUBLIC_COSMO_STUDIO_URL', 'https://studio.acme.com');
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.unstubAllEnvs();
  fetchMock.mockReset();
  router.replace.mockReset();
});

test('A signed-in person who gets a 200 for the session sees the page as themselves', async () => {
  router.asPath = '/acme/graphs?case=200';
  fetchMock.mockImplementation(async () => answers[200]());

  render(studio());

  await screen.findByText('ana@acme.com');
  expect(router.replace).not.toHaveBeenCalled();
});

test('A signed-out person who gets a 401 for the session goes to the login at once', async () => {
  router.asPath = '/acme/graphs?case=401';
  fetchMock.mockImplementation(async () => answers[401]());

  render(studio());

  await waitFor(() =>
    expect(router.replace).toHaveBeenCalledWith(
      `/login?redirectURL=${encodeURIComponent('https://studio.acme.com/acme/graphs?case=401')}`,
    ),
  );
  expect(fetchMock).toHaveBeenCalledOnce();
});

test('A page that is opened while the session answers 503 for two minutes says so, and gets its person when Cosmo is back', async () => {
  router.asPath = '/acme/graphs?case=503';
  fetchMock.mockImplementation(async () => answers[503]());

  render(studio());
  await vi.advanceTimersByTimeAsync(120_000);

  expect(screen.getByText('Cosmo cannot be reached')).toBeTruthy();
  expect(router.replace).not.toHaveBeenCalled();

  fetchMock.mockImplementation(async () => answers[200]());
  await vi.advanceTimersByTimeAsync(30_000);

  await screen.findByText('ana@acme.com');
});

test('A page that was open before the session answers 503 stays as it was', async () => {
  router.asPath = '/acme/graphs?case=open';
  fetchMock.mockImplementation(async () => answers[200]());
  const { rerender } = render(studio());
  await screen.findByText('ana@acme.com');

  fetchMock.mockImplementation(async () => answers[503]());
  router.asPath = '/acme/graphs?case=open-elsewhere';
  rerender(studio());
  await vi.advanceTimersByTimeAsync(120_000);

  expect(screen.getByText('ana@acme.com')).toBeTruthy();
  expect(router.replace).not.toHaveBeenCalled();
});
