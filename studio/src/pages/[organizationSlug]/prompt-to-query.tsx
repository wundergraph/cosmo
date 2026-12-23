import { EmptyState } from '@/components/empty-state';
import { getDashboardLayout } from '@/components/layout/dashboard-layout';
import { MemberAllotments } from '@/components/prompt-to-query/member-allotments';
import { Button } from '@/components/ui/button';
import { Loader } from '@/components/ui/loader';
import { useCurrentOrganization } from '@/hooks/use-current-organization';
import { useIsAdmin } from '@/hooks/use-is-admin';
import { buildUrl } from '@/lib/build-url';
import { NextPageWithLayout } from '@/lib/page';
import { isPromptToQueryActive } from '@/lib/prompt-to-query-allotments';
import { InfoCircledIcon } from '@radix-ui/react-icons';
import Link from 'next/link';

const PromptToQueryPage: NextPageWithLayout = () => {
  const organization = useCurrentOrganization();
  const isAdmin = useIsAdmin();

  if (!organization) {
    return <Loader fullscreen />;
  }

  if (!isAdmin) {
    return (
      <EmptyState
        icon={<InfoCircledIcon className="h-12 w-12" />}
        title="You don't have access"
        description="You need organization admin access to manage Prompt-to-Query allotments."
      />
    );
  }

  if (!isPromptToQueryActive(organization)) {
    return (
      <EmptyState
        icon={<InfoCircledIcon className="h-12 w-12" />}
        title="Prompt-to-Query is not enabled"
        description="Enable Prompt-to-Query and accept its terms in the organization settings to manage member allotments."
        actions={
          <Button asChild>
            <Link href={buildUrl('/:organizationSlug/settings', { organizationSlug: organization.slug })}>
              Go to settings
            </Link>
          </Button>
        }
      />
    );
  }

  return <MemberAllotments />;
};

PromptToQueryPage.getLayout = (page) => {
  return getDashboardLayout(
    page,
    'Prompt-to-Query',
    'Manage how many Prompt-to-Query requests each member of your organization can make.',
  );
};

export default PromptToQueryPage;
