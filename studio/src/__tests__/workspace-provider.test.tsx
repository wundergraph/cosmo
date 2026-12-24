import { cleanup, render, screen } from '@testing-library/react';
import { NuqsTestingAdapter } from 'nuqs/adapters/testing';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { NamespaceGate } from '@/components/dashboard/namespace-gate';
import { WorkspaceProvider } from '@/components/dashboard/workspace-provider';
import { useWorkspace } from '@/hooks/use-workspace';

const routeParams = vi.hoisted(() => ({ current: {} as Record<string, string> }));

vi.mock('next/navigation', () => ({
  useParams: () => routeParams.current,
}));

// The mocked hooks must return stable references, as the provider's effects depend on them.
const workspaceQuery = {
  isLoading: false,
  data: {
    response: { code: EnumStatusCode.OK },
    namespaces: ['default', 'from-route', 'from-query'].map((name) => ({ id: name, name, graphs: [] })),
  },
};
const applyParams = vi.fn();

const query = vi.hoisted(() => ({ current: {} as object }));

vi.mock('@connectrpc/connect-query', () => ({
  useQuery: () => query.current,
}));

vi.mock('@/components/analytics/use-apply-params', () => ({
  useApplyParams: () => applyParams,
}));

vi.mock('@/hooks/use-onboarding-navigation', () => ({
  useOnboardingNavigation: vi.fn(),
}));

function CurrentNamespace() {
  const { namespace } = useWorkspace();
  return <span data-testid="namespace">{namespace.name}</span>;
}

function renderProvider(searchParams = '') {
  return render(
    <NuqsTestingAdapter searchParams={searchParams}>
      <WorkspaceProvider>
        <CurrentNamespace />
      </WorkspaceProvider>
    </NuqsTestingAdapter>,
  );
}

beforeEach(() => {
  routeParams.current = {};
  query.current = workspaceQuery;
  window.localStorage.clear();
});

afterEach(() => cleanup());

test('that the namespace is read from the route params', () => {
  routeParams.current = { namespace: 'from-route' };

  renderProvider();

  expect(screen.getByTestId('namespace').textContent).toBe('from-route');
});

test('that the namespace is read from the querystring', () => {
  renderProvider('?namespace=from-query');

  expect(screen.getByTestId('namespace').textContent).toBe('from-query');
});

test('that the route params win over the querystring', () => {
  routeParams.current = { namespace: 'from-route' };

  renderProvider('?namespace=from-query');

  expect(screen.getByTestId('namespace').textContent).toBe('from-route');
});

const renderPage = () =>
  render(
    <NuqsTestingAdapter>
      <WorkspaceProvider>
        <NamespaceGate>
          <span>the page</span>
        </NamespaceGate>
      </WorkspaceProvider>
    </NuqsTestingAdapter>,
  );

test('that a workspace that could not be read says so and is read again on request', () => {
  const refetch = vi.fn();
  query.current = { isLoading: false, data: undefined, isError: true, refetch };

  renderPage();

  expect(screen.getByText('Could not load the namespaces')).toBeTruthy();
  expect(screen.queryByText('No namespaces are available')).toBeNull();
  screen.getByRole('button', { name: 'Retry' }).click();
  expect(refetch).toHaveBeenCalledOnce();
});

test('that a person whose login method opens no namespace is told so', () => {
  query.current = { isLoading: false, isError: false, data: { response: { code: EnumStatusCode.OK }, namespaces: [] } };

  renderPage();

  expect(screen.getByText('No namespaces are available')).toBeTruthy();
});

test('that the page is shown when there are namespaces', () => {
  renderPage();

  expect(screen.getByText('the page')).toBeTruthy();
});
