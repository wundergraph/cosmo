import { cleanup, render, waitFor } from '@testing-library/react';
import { afterEach, expect, test, vi } from 'vitest';
import LoginPage from '@/pages/login';

const router = vi.hoisted(() => ({
  isReady: true,
  query: {} as Record<string, string>,
  replace: vi.fn(),
}));

vi.mock('next/router', () => ({ useRouter: () => router }));
vi.mock('@/hooks/use-cookie', () => ({ default: () => ['acme-okta'] }));
vi.mock('@/components/auth/auth-components', () => {
  const Part = ({ children }: { children?: React.ReactNode }) => <div>{children}</div>;
  return { AuthCard: Part, AuthLogoHeader: Part, AuthFooter: Part, TrustedCompanies: Part, ProductCosmoStack: Part };
});

afterEach(() => {
  cleanup();
  router.replace.mockClear();
});

const replacedWith = async () => {
  await waitFor(() => expect(router.replace).toHaveBeenCalledOnce());
  return new URL(router.replace.mock.calls[0][0]);
};

test('A person whose last login was with single sign-on keeps the address to return to', async () => {
  router.query = { redirectURL: 'https://hub.example.com/acme?tab=a&view=b' };

  render(<LoginPage />);

  const url = await replacedWith();
  expect(url.pathname).toBe('/login');
  expect(Object.fromEntries(url.searchParams)).toEqual({
    sso: 'acme-okta',
    redirectURL: 'https://hub.example.com/acme?tab=a&view=b',
  });
});

test('A person whose last login was with single sign-on and who has no address to return to gets only the provider', async () => {
  router.query = {};

  render(<LoginPage />);

  const url = await replacedWith();
  expect(Object.fromEntries(url.searchParams)).toEqual({ sso: 'acme-okta' });
});
