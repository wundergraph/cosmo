import { Badge } from '@/components/ui/badge';
import { currentUsage, formatRequestLimit } from '@/lib/prompt-to-query-allotments';
import { cn } from '@/lib/utils';
import { PromptToQueryAllotment } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';

export const AllotmentUsage = ({
  allotment,
  label,
  className,
}: {
  allotment: PromptToQueryAllotment;
  /** Names the bar for screen readers. */
  label: string;
  className?: string;
}) => {
  const { limit } = allotment;
  if (limit === 0) {
    return <Badge variant="outline">Blocked</Badge>;
  }

  const { used } = currentUsage(allotment);
  const usedOfLimit = Math.min(used, limit);
  const isLimitReached = used >= limit;
  const usageText = `${used.toLocaleString('en-US')} of ${formatRequestLimit(limit)}`;

  return (
    <div className={cn('space-y-1.5', className)}>
      <span className={cn(isLimitReached && 'text-destructive')}>
        {usageText}
        {isLimitReached && ' (limit reached)'}
      </span>
      <div
        role="progressbar"
        aria-label={label}
        aria-valuemin={0}
        aria-valuemax={limit}
        aria-valuenow={usedOfLimit}
        aria-valuetext={usageText}
        className="h-1.5 overflow-hidden rounded-full bg-secondary"
      >
        <div
          className={cn('h-full rounded-full bg-primary', isLimitReached && 'bg-destructive')}
          style={{ width: `${(usedOfLimit / limit) * 100}%` }}
        />
      </div>
    </div>
  );
};
