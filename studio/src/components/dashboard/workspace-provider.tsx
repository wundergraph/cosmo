import { useQuery } from '@connectrpc/connect-query';
import { useParams } from 'next/navigation';
import { useQueryState } from 'nuqs';
import { create } from '@bufbuild/protobuf';
import { getWorkspace } from '@wundergraph/cosmo-connect/dist/platform/v1/platform-PlatformService_connectquery';
import { createContext, useCallback, useEffect, useMemo, useState } from 'react';
import {
  type WorkspaceNamespace,
  WorkspaceNamespaceSchema,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { useApplyParams } from '@/components/analytics/use-apply-params';
import { useLocalStorage } from '@/hooks/use-local-storage';
import { useOnboardingNavigation } from '@/hooks/use-onboarding-navigation';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';

const DEFAULT_NAMESPACE_NAME = 'default';

export interface WorkspaceContextType {
  isLoading: boolean;
  hasFailed: boolean;
  retry(): void;
  namespace: WorkspaceNamespace;
  namespaceByName: ReadonlyMap<string, WorkspaceNamespace>;
  setNamespace(namespace: string, applyParams: boolean): void;
}

export const WorkspaceContext = createContext<WorkspaceContextType | null>(null);

export function WorkspaceProvider({ children }: React.PropsWithChildren) {
  const applyParams = useApplyParams();
  const { data, isLoading, isError, refetch } = useQuery(getWorkspace, {});

  // Initialize the namespace
  const { namespace: namespaceParam } = useParams<{ namespace: string }>();
  const [namespaceQuery] = useQueryState('namespace');
  // Graph and subgraph pages use route params, top-level pages use the querystring
  const namespaceSlug = namespaceParam || namespaceQuery;
  const [storedNamespace, setStoredNamespace] = useLocalStorage('wg-namespace', DEFAULT_NAMESPACE_NAME);
  const [namespace, setNamespace] = useState(namespaceSlug || storedNamespace || DEFAULT_NAMESPACE_NAME);
  const [namespaces, setNamespaces] = useState([DEFAULT_NAMESPACE_NAME]);

  // Correct namespace
  useEffect(() => {
    if (data?.response?.code !== EnumStatusCode.OK || !data?.namespaces?.length) {
      return;
    }

    const actualNamespace = namespaceSlug || namespace;
    const currentNamespaces = data.namespaces.map((wns) => wns.name);
    if (!currentNamespaces.some((ns) => ns.toLowerCase() === actualNamespace.toLowerCase())) {
      // The authenticated user doesn't have access to the namespace, pick between the `default` or the
      // first available namespace if the user doesn't have access to the `default` namespace
      const ns = currentNamespaces.find((n) => n === DEFAULT_NAMESPACE_NAME) || currentNamespaces[0];
      if (ns) {
        // Only apply the namespace parameter when we found a valid namespace
        setNamespace(ns);
        setStoredNamespace(ns);
        applyParams({
          namespace: ns,
        });
      }
    } else if (actualNamespace.toLowerCase() !== namespace.toLowerCase()) {
      setNamespace(actualNamespace);
      setStoredNamespace(actualNamespace);
    }

    setNamespaces(currentNamespaces);
  }, [applyParams, data?.response?.code, data?.namespaces, namespace, namespaceSlug, setStoredNamespace]);

  // Memoize context components
  const currentNamespace = useMemo(
    () =>
      isLoading
        ? create(WorkspaceNamespaceSchema, { id: '', name: namespace, graphs: [] })
        : (data?.namespaces.find((wns) => wns.name.toLowerCase() === namespace.toLowerCase()) ??
          create(WorkspaceNamespaceSchema, {
            id: '',
            name: DEFAULT_NAMESPACE_NAME,
            graphs: [],
          })),
    [isLoading, data?.namespaces, namespace],
  );

  const namespaceByName = useMemo(
    () =>
      data?.namespaces.reduce((acc, wns) => {
        acc.set(wns.name, wns);
        return acc;
      }, new Map<string, WorkspaceNamespace>()) ?? new Map<string, WorkspaceNamespace>(),
    [data?.namespaces],
  );

  const setNamespaceCallback = useCallback(
    (newNs: string, applyRouteParams: boolean) => {
      if (!newNs || namespace === newNs || !namespaces.some((ns) => ns.toLowerCase() === newNs.toLowerCase())) {
        return;
      }

      setNamespace(newNs);
      setStoredNamespace(newNs);
      if (applyRouteParams) {
        applyParams({ namespace: newNs });
      }
    },
    [namespace, namespaces, setStoredNamespace, applyParams],
  );

  useOnboardingNavigation();

  // Finally, render :)
  return (
    <WorkspaceContext.Provider
      value={{
        isLoading,
        hasFailed: isError && !data,
        retry: refetch,
        namespace: currentNamespace,
        namespaceByName,
        setNamespace: setNamespaceCallback,
      }}
    >
      {children}
    </WorkspaceContext.Provider>
  );
}
