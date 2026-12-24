import { buildUrl } from '@/lib/build-url';
import { roles } from '@/lib/constants';
import { z } from 'zod';

const hubUrlSchema = z.url({ protocol: /^https?$/ }).regex(/^[^?#]*$/);

// An image that starts without NEXT_PUBLIC_HUB_URL keeps the placeholder of the build, which is no address.
export const parseHubUrl = (hubUrl: string | undefined): string | undefined => {
  const { success, data } = hubUrlSchema.safeParse(hubUrl);

  return success ? data.replace(/\/+$/, '') : undefined;
};

export const getHubUrl = () => parseHubUrl(process.env.NEXT_PUBLIC_HUB_URL);

export const hubOrganizationUrl = (organizationSlug: string | undefined): string | undefined => {
  const hubUrl = getHubUrl();

  return hubUrl && organizationSlug ? buildUrl(`${hubUrl}/:organizationSlug`, { organizationSlug }) : undefined;
};

export const hubAgentsUrl = (organizationSlug: string | undefined): string | undefined => {
  const hubUrl = getHubUrl();

  return hubUrl && organizationSlug
    ? buildUrl(`${hubUrl}/:organizationSlug/agent-mcp`, { organizationSlug })
    : undefined;
};

export const hubGraphUrl = ({
  organizationSlug,
  namespace,
  graph,
}: {
  organizationSlug: string | undefined;
  namespace: string;
  graph: string;
}): string | undefined => {
  const hubUrl = getHubUrl();

  return hubUrl && organizationSlug
    ? buildUrl(`${hubUrl}/:organizationSlug/open`, { organizationSlug, namespace, graph })
    : undefined;
};

export const discoverHubUrl = (): string =>
  buildUrl(getHubUrl() ?? 'https://hub.wundergraph.com/login', {
    utm_source: 'cosmo',
    utm_content: 'onboarding',
    utm_medium: 'internal',
  });

export const offeredRoles = () => (getHubUrl() ? roles : roles.filter((role) => role.category !== 'hub'));
