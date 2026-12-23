import { EmptyState } from '@/components/empty-state';
import { Button } from '@/components/ui/button';
import { ClearableInput } from '@/components/ui/clearable-input';
import { Loader } from '@/components/ui/loader';
import { Pagination } from '@/components/ui/pagination';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow, TableWrapper } from '@/components/ui/table';
import { pageParam, searchParam, usePaginationParams } from '@/hooks/use-pagination-params';
import { useQuery } from '@connectrpc/connect-query';
import { ExclamationTriangleIcon } from '@heroicons/react/24/outline';
import { MagnifyingGlassIcon } from '@radix-ui/react-icons';
import { keepPreviousData } from '@tanstack/react-query';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { getPromptToQueryAllotments } from '@wundergraph/cosmo-connect/dist/platform/v1/platform-PlatformService_connectquery';
import { PromptToQueryMemberAllotment } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { useQueryStates } from 'nuqs';
import { useState } from 'react';
import { useDebounce } from 'use-debounce';
import { EditAllotmentDialog } from './edit-allotment-dialog';
import { MemberAllotmentRow } from './member-allotment-row';
import { OrganizationUsage } from './organization-usage';
import { RemoveAllotmentDialog } from './remove-allotment-dialog';

const DEFAULT_PAGE_SIZE = 20;

type AllotmentDialogState =
  | { kind: 'none' }
  | { kind: 'edit'; member: PromptToQueryMemberAllotment }
  | { kind: 'remove'; member: PromptToQueryMemberAllotment };

export const MemberAllotments = () => {
  const [dialog, setDialog] = useState<AllotmentDialogState>({ kind: 'none' });
  const [, setListParams] = useQueryStates({ page: pageParam, search: searchParam });
  const { pageSize, offset, pageNumber, search } = usePaginationParams({ defaultPageSize: DEFAULT_PAGE_SIZE });
  const [debouncedSearch] = useDebounce(search, 500);

  const { data, isLoading, error, refetch } = useQuery(
    getPromptToQueryAllotments,
    { pagination: { limit: pageSize, offset }, search: debouncedSearch },
    { placeholderData: keepPreviousData },
  );

  // A new search has its own pages, so it starts from the first one.
  const setSearch = (value: string | null) => setListParams({ search: value, page: null });

  const closeDialog = () => setDialog({ kind: 'none' });
  const onDialogDone = () => {
    closeDialog();
    refetch();
  };

  if (isLoading) {
    return <Loader fullscreen />;
  }

  if (error || data?.response?.code !== EnumStatusCode.OK) {
    return (
      <EmptyState
        icon={<ExclamationTriangleIcon />}
        title="Could not retrieve the member allotments of this organization."
        description={data?.response?.details || error?.message || 'Please try again'}
        actions={<Button onClick={() => refetch()}>Retry</Button>}
      />
    );
  }

  return (
    <div className="flex h-full flex-col gap-y-6">
      <OrganizationUsage allotment={data.organizationAllotment} />

      <ClearableInput
        containerClassName="md:max-w-sm"
        icon={<MagnifyingGlassIcon />}
        placeholder="Search by email"
        aria-label="Search by email"
        clearLabel="Clear search"
        value={search}
        onChange={(event) => setSearch(event.target.value)}
        onClear={search ? () => setSearch(null) : undefined}
      />

      <TableWrapper className="max-h-full">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="w-full">Email</TableHead>
              <TableHead>Usage</TableHead>
              <TableHead className="whitespace-nowrap">Resets every</TableHead>
              <TableHead className="whitespace-nowrap">Next reset</TableHead>
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {data.members.map((member) => (
              <MemberAllotmentRow
                key={member.orgMemberUserId}
                member={member}
                isOrganizationUnlimited={!data.organizationAllotment}
                onEdit={() => setDialog({ kind: 'edit', member })}
                onRemove={() => setDialog({ kind: 'remove', member })}
              />
            ))}
            {data.members.length === 0 && (
              <TableRow>
                <TableCell colSpan={5} className="p-8 text-center italic text-muted-foreground">
                  No members found
                </TableCell>
              </TableRow>
            )}
          </TableBody>
        </Table>
      </TableWrapper>
      <Pagination
        limit={pageSize}
        noOfPages={Math.ceil(data.totalCount / pageSize)}
        pageNumber={pageNumber}
        defaultPageSize={DEFAULT_PAGE_SIZE}
      />

      {dialog.kind === 'edit' && (
        <EditAllotmentDialog member={dialog.member} onClose={closeDialog} onDone={onDialogDone} />
      )}
      {dialog.kind === 'remove' && (
        <RemoveAllotmentDialog member={dialog.member} onClose={closeDialog} onDone={onDialogDone} />
      )}
    </div>
  );
};
