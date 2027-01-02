import { identify } from '@/lib/track';
import type { NextRouter } from 'next/router';
import { Transport } from '@connectrpc/connect';
import { TransportProvider } from '@connectrpc/connect-query';
import { createConnectTransport } from '@connectrpc/connect-web';
import { QueryClient, useQuery, useQueryClient } from '@tanstack/react-query';
import { LoginMethod as ProtoLoginMethod } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { useRouter } from 'next/router';
import { ReactNode, createContext, useEffect, useState } from 'react';
import { useCookieOrganization } from '@/hooks/use-cookie-organization';
import { ExclamationTriangleIcon } from '@heroicons/react/24/outline';
import { setUser as setSentryUser } from '@sentry/nextjs';
import { OrganizationRole } from '@/lib/constants';
import { EmptyState } from '@/components/empty-state';
import { WorkspaceProvider } from '@/components/dashboard/workspace-provider';
import JoinInvitationsPage from '@/pages/account/join';
import { useOsanoConsent } from '@/hooks/use-osano-consent';

const sessionQueryClient = new QueryClient();

export const UserContext = createContext<User | undefined>(undefined);
export const SessionClientContext = createContext<QueryClient>(sessionQueryClient);

const publicPaths = ['/login', '/signup', '/login-method-restricted'];

// The /session endpoint returns the same shape as the platform LoginMethod proto
// message (plain JSON), so reuse the generated type instead of duplicating it.
export type LoginMethod = Omit<ProtoLoginMethod, '$typeName' | '$unknown'>;

export interface User {
  id: string;
  email: string;
  currentOrganization: Organization;
  organizations: Organization[];
  invitations: InvitedOrgs[];
  loginMethod?: LoginMethod;
}

export interface InvitedOrgs {
  id: string;
  name: string;
  slug: string;
  invitedBy: string;
}

export interface Organization {
  id: string;
  name: string;
  slug: string;
  plan?: string;
  loginMethodAllowed?: boolean;
  creatorUserId?: string;
  groups: {
    groupId: string;
    name: string;
    rules: {
      role: OrganizationRole;
      resources: string[];
    }[];
  }[];
  createdAt: string;
  features: {
    id: string;
    enabled?: boolean;
    limit?: number;
  }[];
  billing: {
    plan: string;
    email?: string;
    isBillDue?: boolean;
  };
  acceptedFeatureTerms: {
    featureId: string;
    lastAcceptedBy?: string;
    lastAcceptedAt?: string;
  }[];
  subscription?: {
    status: 'active' | 'canceled' | 'trialing' | 'incomplete' | 'incomplete_expired' | 'past_due';
    currentPeriodEnd: string;
    cancelAtPeriodEnd: boolean;
    trialEnd: string;
  };
  deactivation?: {
    reason?: string;
    initiatedAt: string;
  };
  deletion?: {
    queuedAt: string;
    queuedBy?: string;
  };
}

export interface Session {
  id: string;
  email: string;
  firstName?: string;
  lastName?: string;
  fullName?: string;
  organizations: Organization[];
  invitations: InvitedOrgs[];
  loginMethod?: LoginMethod;
}

export class UnauthorizedError extends Error {
  constructor() {
    super();
    this.name = 'UnauthorizedError';
  }
}

export class SessionUnavailableError extends Error {
  constructor(status: number) {
    super(`The session could not be read: ${status}`);
    this.name = 'SessionUnavailableError';
  }
}

const fetchSession = async (): Promise<Session> => {
  const response = await fetch(process.env.NEXT_PUBLIC_COSMO_CP_URL + '/v1/auth/session', {
    method: 'GET',
    mode: 'cors',
    credentials: 'include',
  });

  if (response.status === 401) {
    throw new UnauthorizedError();
  }

  if (response.status !== 200) {
    throw new SessionUnavailableError(response.status);
  }

  return await response.json();
};

const shouldSeeInvitationsJoinPage = ({
  router,
  invitations,
}: {
  router: NextRouter;
  invitations?: User['invitations'];
}) => router.query.onboarding === 'true' && invitations && invitations.length > 0;

export const AppProvider = ({ children }: { children: ReactNode }) => {
  const router = useRouter();
  const currentOrgSlug = router.query.organizationSlug;
  const isNewUser = router.query.onboarding === 'true';

  // we store the current org slug in a cookie, so that we can redirect to the correct org after login
  // as well as being able to access the cookie on the server.
  const [cookieOrgSlug, setOrgSlugCookie] = useCookieOrganization();

  // On initial load or page reload, the transport is set and available already.
  // So only when the transport changes again, we need to reset queries.
  // URL slug changes -> update cookie -> update verified slug -> changes transport -> updates reset counter -> resets queries
  const [verifiedOrganizationSlug, setVerifiedOrganizationSlug] = useState<string>();
  const [transport, setTransport] = useState<Transport>();
  const [queryResetCounter, setQueryResetCounter] = useState(-1);
  const queryClient = useQueryClient();

  // identify() skips PostHog while opted out, so re-run it once consent is granted.
  const analyticsConsented = useOsanoConsent();

  const [user, setUser] = useState<User>();

  useEffect(() => {
    if (!router.isReady) return;
    if (currentOrgSlug && typeof currentOrgSlug === 'string') {
      setOrgSlugCookie(currentOrgSlug);
    }
  }, [currentOrgSlug, router, setOrgSlugCookie]);

  const { data, error, failureReason, isFetching } = useQuery<Session, Error>(
    {
      queryKey: ['user', router.asPath],
      queryFn: () => fetchSession(),
      retry: (_failureCount, error) => !(error instanceof UnauthorizedError),
    },
    sessionQueryClient,
  );

  useEffect(() => {
    if (isFetching || !router.isReady) return;
    if (error && error instanceof UnauthorizedError && !publicPaths.includes(router.pathname)) {
      const redirectURL = `${process.env.NEXT_PUBLIC_COSMO_STUDIO_URL}${router.asPath}`;
      router.replace(`/login?redirectURL=${encodeURIComponent(redirectURL)}`);
    } else if (data && !error) {
      // Orgs accessible with the current login method (treat missing field as allowed).
      const accessibleOrganizations = data.organizations.filter((org) => org.loginMethodAllowed !== false);

      // If the user has memberships but none are accessible, redirect to the dedicated page.
      if (data.organizations.length > 0 && accessibleOrganizations.length === 0) {
        if (router.pathname !== '/login-method-restricted') {
          router.replace('/login-method-restricted');
        }
        return;
      }

      // Prefer the cookie-selected org if it is accessible; otherwise fall back to first accessible.
      const currentOrg = accessibleOrganizations.find((org) => org.slug === cookieOrgSlug);

      const organization = currentOrg || accessibleOrganizations[0];

      setUser({
        id: data.id,
        email: data.email,
        currentOrganization: {
          ...organization,
        },
        organizations: accessibleOrganizations,
        invitations: data.invitations,
        loginMethod: data.loginMethod,
      });

      if (process.env.NEXT_PUBLIC_SENTRY_ENABLED) {
        setSentryUser({
          id: data.id,
          email: data.email,
          organization: organization.name,
          organizationId: organization.id,
          organizationSlug: organization.slug,
          plan: organization.plan,
        });
      }

      // Identify call for tracking script
      identify({
        id: data.id,
        email: data.email,
        firstName: data.firstName,
        lastName: data.lastName,
        fullName: data.fullName,
        organizationId: organization.id,
        organizationName: organization.name,
        organizationSlug: organization.slug,
        plan: organization.plan,
      });

      setVerifiedOrganizationSlug(organization.slug);

      if (
        (router.pathname === '/' || router.pathname === '/login' || !currentOrg) &&
        router.pathname !== '/account/invitations' &&
        // match onboarding URL `/onboarding/1` etc
        !/^\/onboarding(?:\/\d+)?(?:\/|$)/.test(router.pathname) &&
        !shouldSeeInvitationsJoinPage({ router, invitations: data.invitations })
      ) {
        const url = new URL(window.location.origin + router.basePath + router.asPath);
        const params = new URLSearchParams(url.search);
        router.replace(params.size !== 0 ? `/${organization.slug}?${params}` : `/${organization.slug}`);
      }
    }
  }, [router, data, isFetching, error, cookieOrgSlug, isNewUser, analyticsConsented]);

  useEffect(() => {
    if (!verifiedOrganizationSlug) {
      return;
    }

    const newTransport = createConnectTransport({
      baseUrl: process.env.NEXT_PUBLIC_COSMO_CP_URL!,
      useHttpGet: true,
      interceptors: [
        (next) => async (req) => {
          req.header.set('cosmo-org-slug', verifiedOrganizationSlug);
          return await next(req);
        },
      ],
      // Allow cookies to be sent to the server
      fetch: (input, init) => fetch(input, { ...init, credentials: 'include' }),
    });

    setTransport(newTransport);
  }, [verifiedOrganizationSlug]);

  useEffect(() => {
    if (!transport) {
      return;
    }
    setQueryResetCounter((prev) => prev + 1);
  }, [transport]);

  useEffect(() => {
    if (!queryResetCounter) {
      return;
    }

    queryClient.resetQueries();
  }, [queryResetCounter, queryClient]);

  const isSessionUnavailable = failureReason !== null && !(failureReason instanceof UnauthorizedError);
  if (!user && isSessionUnavailable && !publicPaths.includes(router.pathname)) {
    return (
      <EmptyState
        className="h-screen"
        icon={<ExclamationTriangleIcon />}
        title="Cosmo cannot be reached"
        description="Studio keeps trying and opens this page as soon as Cosmo answers."
      />
    );
  }

  if (!transport) {
    return (
      <UserContext.Provider value={user}>
        <SessionClientContext.Provider value={sessionQueryClient}>
          <WorkspaceProvider>{children}</WorkspaceProvider>
        </SessionClientContext.Provider>
      </UserContext.Provider>
    );
  }

  if (shouldSeeInvitationsJoinPage({ router, invitations: data?.invitations })) {
    return (
      <TransportProvider transport={transport}>
        <UserContext.Provider value={user}>
          <SessionClientContext.Provider value={sessionQueryClient}>
            <JoinInvitationsPage invitations={data?.invitations ?? []} isLoading={isFetching} />
          </SessionClientContext.Provider>
        </UserContext.Provider>
      </TransportProvider>
    );
  }

  return (
    <TransportProvider transport={transport}>
      <UserContext.Provider value={user}>
        <SessionClientContext.Provider value={sessionQueryClient}>
          <WorkspaceProvider>{children}</WorkspaceProvider>
        </SessionClientContext.Provider>
      </UserContext.Provider>
    </TransportProvider>
  );
};
