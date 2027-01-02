import { useQuery } from '@connectrpc/connect-query';
import { keepPreviousData } from '@tanstack/react-query';
import {
  getAuditLogFilterOptions,
  getAuditLogs,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform-PlatformService_connectquery';
import { formatISO } from 'date-fns';
import { useQueryStates } from 'nuqs';
import { usePaginationParams } from '@/hooks/use-pagination-params';
import { auditLogDates, auditLogParams } from '@/lib/audit-log';

export const useAuditLogs = () => {
  const { pageSize, offset } = usePaginationParams();
  const [{ person, agent, range, dateRange }] = useQueryStates(auditLogParams);
  const { start, end } = auditLogDates({ range, dateRange });

  return useQuery(
    getAuditLogs,
    {
      limit: pageSize,
      offset,
      startDate: formatISO(start),
      endDate: formatISO(end),
      actorId: person ?? undefined,
      agentName: agent ?? undefined,
    },
    { placeholderData: keepPreviousData },
  );
};

export const useAuditLogFilterOptions = () => {
  const [{ range, dateRange }] = useQueryStates(auditLogParams);
  const { start, end } = auditLogDates({ range, dateRange });

  return useQuery(
    getAuditLogFilterOptions,
    { startDate: formatISO(start), endDate: formatISO(end) },
    { placeholderData: keepPreviousData, staleTime: 5 * 60 * 1000 },
  );
};
