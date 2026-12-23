import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu';
import { TableCell, TableRow } from '@/components/ui/table';
import { formatResetWindow } from '@/lib/prompt-to-query-allotments';
import { EllipsisVerticalIcon } from '@heroicons/react/24/outline';
import { PromptToQueryMemberAllotment } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { AllotmentReset } from './allotment-reset';
import { AllotmentUsage } from './allotment-usage';

export const MemberAllotmentRow = ({
  member,
  isOrganizationUnlimited,
  onEdit,
  onRemove,
}: {
  member: PromptToQueryMemberAllotment;
  isOrganizationUnlimited: boolean;
  onEdit: () => void;
  onRemove: () => void;
}) => {
  const { allotment } = member;

  return (
    <TableRow>
      <TableCell>
        <span className="flex items-center gap-x-2">
          {member.email}
          {!member.active && <Badge variant="destructive">Disabled</Badge>}
        </span>
      </TableCell>
      <TableCell className="whitespace-nowrap">
        {allotment ? (
          <AllotmentUsage label={`Usage of ${member.email}`} allotment={allotment} className="w-48" />
        ) : (
          <span className="text-muted-foreground">
            {isOrganizationUnlimited ? 'Unlimited' : 'Shares organization limit'}
          </span>
        )}
      </TableCell>
      <TableCell className="whitespace-nowrap">
        {allotment?.limit ? (
          formatResetWindow(allotment.resetWindowSeconds)
        ) : (
          <span className="text-muted-foreground">–</span>
        )}
      </TableCell>
      <TableCell className="whitespace-nowrap">
        {allotment?.limit ? <AllotmentReset allotment={allotment} /> : <span className="text-muted-foreground">–</span>}
      </TableCell>
      <TableCell>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="icon-sm" aria-label={`Actions for ${member.email}`}>
              <EllipsisVerticalIcon className="h-4 w-4" />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="w-[180px]">
            <DropdownMenuItem onClick={onEdit}>{allotment ? 'Edit allotment' : 'Set allotment'}</DropdownMenuItem>
            {allotment && <DropdownMenuItem onClick={onRemove}>Remove allotment</DropdownMenuItem>}
          </DropdownMenuContent>
        </DropdownMenu>
      </TableCell>
    </TableRow>
  );
};
