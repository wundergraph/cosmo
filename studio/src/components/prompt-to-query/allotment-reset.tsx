import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { formatDateTime } from '@/lib/format-date';
import { currentUsage } from '@/lib/prompt-to-query-allotments';
import { PromptToQueryAllotment } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { formatDistanceToNow } from 'date-fns';

export const AllotmentReset = ({ allotment }: { allotment: PromptToQueryAllotment }) => {
  if (allotment.limit === 0) {
    return null;
  }

  const { resetsAt } = currentUsage(allotment);
  if (!resetsAt) {
    return <span className="text-muted-foreground">Starts with the next request</span>;
  }

  return (
    <Tooltip>
      <TooltipTrigger className="cursor-default">
        Resets {formatDistanceToNow(resetsAt, { addSuffix: true })}
      </TooltipTrigger>
      <TooltipContent>{formatDateTime(resetsAt)}</TooltipContent>
    </Tooltip>
  );
};
