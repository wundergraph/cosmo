import { AuditLogFilters } from '@/components/audit-log-filters';
import { AuditLogStreamDialog } from '@/components/audit-log-stream-dialog';
import { AuditLogTable, Empty } from '@/components/audit-log-table';
import { DatePickerWithRange, DateRangePickerChangeHandler } from '@/components/date-picker-with-range';
import { EmptyState } from '@/components/empty-state';
import { getDashboardLayout } from '@/components/layout/dashboard-layout';
import { Button } from '@/components/ui/button';
import { Loader } from '@/components/ui/loader';
import { Pagination } from '@/components/ui/pagination';
import { Toolbar } from '@/components/ui/toolbar';
import { useAuditLogs } from '@/hooks/use-audit-logs';
import { useFeatureLimit } from '@/hooks/use-feature-limit';
import { useCheckUserAccess } from '@/hooks/use-check-user-access';
import { auditLogDates, auditLogParams } from '@/lib/audit-log';
import { getHubUrl } from '@/lib/hub';
import { NextPageWithLayout } from '@/lib/page';
import { ExclamationTriangleIcon } from '@heroicons/react/24/outline';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { formatISO } from 'date-fns';
import { useQueryStates } from 'nuqs';
import { usePaginationParams } from '@/hooks/use-pagination-params';

const AuditLogPage: NextPageWithLayout = () => {
  const { pageNumber, pageSize: limit } = usePaginationParams();
  const [{ person, agent }, setParams] = useQueryStates(auditLogParams);
  const { data, isLoading, error, refetch } = useAuditLogs();

  if (isLoading) return <Loader fullscreen />;

  if (data?.response?.code === EnumStatusCode.ERROR_NOT_AUTHORIZED) {
    return <Empty unauthorized={true} />;
  }

  if (error || data?.response?.code !== EnumStatusCode.OK) {
    return (
      <EmptyState
        icon={<ExclamationTriangleIcon />}
        title="Could not retrieve audit logs"
        description={data?.response?.details || error?.message || 'Please try again'}
        actions={<Button onClick={() => refetch()}>Retry</Button>}
      />
    );
  }

  if (!data?.logs.length && (person || agent)) {
    return (
      <EmptyState
        title="No audit logs match these filters"
        description="Choose other dates, another person or another agent."
        actions={<Button onClick={() => setParams({ person: null, agent: null, page: null })}>Clear filters</Button>}
      />
    );
  }

  if (!data?.logs.length) return <Empty unauthorized={false} />;

  const noOfPages = Math.ceil(data.count / limit);

  return (
    <div className="flex h-full flex-col gap-y-4">
      <AuditLogTable logs={data?.logs} />
      <Pagination limit={limit} noOfPages={noOfPages} pageNumber={pageNumber} />
    </div>
  );
};

const AuditLogToolbar = () => {
  const [params, setParams] = useQueryStates(auditLogParams);
  const { start, end, range } = auditLogDates(params);

  const onDateRangeChange: DateRangePickerChangeHandler = ({ dateRange, range }) => {
    if (range) {
      setParams({ range, dateRange: null, page: null });
    } else if (dateRange) {
      setParams({
        range: null,
        dateRange: { start: formatISO(dateRange.start), end: formatISO(dateRange.end ?? dateRange.start) },
        page: null,
      });
    }
  };

  const auditLogRetention = useFeatureLimit('analytics-retention', 7);
  const checkUserAccess = useCheckUserAccess();
  const isAdmin = checkUserAccess({ rolesToBe: ['organization-admin'] });

  return (
    <Toolbar>
      <DatePickerWithRange
        range={range}
        dateRange={{ start, end }}
        onChange={onDateRangeChange}
        calendarDaysLimit={auditLogRetention}
      />
      {getHubUrl() && <AuditLogFilters />}
      {isAdmin && (
        <div className="ml-auto">
          <AuditLogStreamDialog />
        </div>
      )}
    </Toolbar>
  );
};

AuditLogPage.getLayout = (page) => {
  return getDashboardLayout(page, 'Audit log', 'Audit log of your organization', undefined, <AuditLogToolbar />);
};

export default AuditLogPage;
