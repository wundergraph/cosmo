import { differenceInMinutes, endOfMinute, subHours } from 'date-fns';
import { parseAsInteger, parseAsJson, parseAsString } from 'nuqs';
import { z } from 'zod';
import { getRange } from '@/components/date-picker-with-range';
import { pageParam } from '@/hooks/use-pagination-params';
import { capitalize } from '@/lib/utils';

const LATE_AFTER_MINUTES = 5;

const dateRangeSchema = z.object({
  start: z.iso.datetime({ offset: true }),
  end: z.iso.datetime({ offset: true }),
});

export const auditLogParams = {
  person: parseAsString,
  agent: parseAsString,
  range: parseAsInteger,
  dateRange: parseAsJson(dateRangeSchema),
  page: pageParam,
};

export const auditLogDates = (
  params: { range: number | null; dateRange: z.infer<typeof dateRangeSchema> | null },
  now = new Date(),
) => {
  if (params.dateRange) {
    return { start: new Date(params.dateRange.start), end: new Date(params.dateRange.end), range: undefined };
  }

  const range = getRange(params.range ?? undefined);
  const end = endOfMinute(now);

  return { start: subHours(end, range), end, range };
};

export const auditLogTimes = ({ createdAt, occurredAt }: { createdAt: string; occurredAt?: string }) => {
  const arrivedAt = new Date(createdAt);
  const happenedAt = occurredAt ? new Date(occurredAt) : arrivedAt;
  const isLate = differenceInMinutes(arrivedAt, happenedAt) >= LATE_AFTER_MINUTES;

  return { happenedAt, lateArrival: isLate ? arrivedAt : undefined };
};

export const hubActionLabel = (auditAction: string) => {
  const [, thing, action] = auditAction.replaceAll('_', ' ').split('.');

  return `${capitalize(thing)} ${action}`;
};
