import { cn } from '@/lib/utils';
import { useCheckParams } from '@/hooks/use-check-params';
import { BarChartIcon, CheckIcon, Cross1Icon, GlobeIcon } from '@radix-ui/react-icons';
import { useQueryClient } from '@tanstack/react-query';
import { createConnectQueryKey, useMutation } from '@connectrpc/connect-query';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  createOperationOverrides,
  getCheckOperations,
  removeOperationOverrides,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform-PlatformService_connectquery';
import { SchemaChange } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import Link from 'next/link';
import { usePaginationParams } from '@/hooks/use-pagination-params';
import { useContext } from 'react';
import { GraphContext } from '../layout/graph-layout';
import { Button } from '../ui/button';
import { Switch } from '../ui/switch';
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableWrapper } from '../ui/table';
import { Tooltip, TooltipContent, TooltipTrigger } from '../ui/tooltip';
import { useToast } from '../ui/use-toast';
import { useWorkspace } from '@/hooks/use-workspace';
import { useCurrentOrganization } from '@/hooks/use-current-organization';
import { useOpenUsage } from './use-open-usage';

export const ChangesTable = ({
  changes,
  caption,
  trafficCheckDays,
  createdAt,
  operationHash,
  operationName,
  hasIgnoreAll,
  canOverrideCheckChanges,
}: {
  changes: SchemaChange[];
  caption?: React.ReactNode;
  trafficCheckDays?: number;
  createdAt?: string;
  operationHash?: string;
  operationName?: string;
  hasIgnoreAll?: boolean;
  canOverrideCheckChanges: boolean;
}) => {
  const openUsage = useOpenUsage({ trafficCheckDays, createdAt });
  const { checkId, slug } = useCheckParams();
  const { pageSize: limit, offset } = usePaginationParams();

  if (changes.length === 0) {
    return <p className="py-4 text-center text-sm text-muted-foreground">No changes found</p>;
  }

  return (
    <TableWrapper>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead className="w-[200px]">Change</TableHead>
            <TableHead>Description</TableHead>
            {changes[0].subgraphName && <TableHead>Subgraph</TableHead>}
            {operationHash && !hasIgnoreAll && <TableHead>Overrides</TableHead>}
            <TableHead className="w-2/12 2xl:w-1/12"></TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {changes.map((c, i) => (
            <Row
              key={i}
              {...c}
              hasIgnoreAll={hasIgnoreAll}
              canOverrideCheckChanges={canOverrideCheckChanges}
              operationHash={operationHash}
              operationName={operationName}
              openUsage={openUsage}
              subgraphName={c.subgraphName}
              limit={limit}
              offset={offset}
              checkId={checkId}
              slug={slug}
            />
          ))}
        </TableBody>
        {caption && <TableCaption>{caption}</TableCaption>}
      </Table>
    </TableWrapper>
  );
};

const Row = ({
  changeType,
  message,
  isBreaking,
  path,
  hasOverride,
  hasIgnoreAll,
  operationHash,
  operationName,
  subgraphName,
  openUsage,
  limit,
  offset,
  checkId,
  slug,
  canOverrideCheckChanges,
}: {
  changeType: string;
  message: string;
  isBreaking: boolean;
  path?: string;
  hasOverride?: boolean;
  hasIgnoreAll?: boolean;
  operationHash?: string;
  operationName?: string;
  subgraphName?: string;
  limit: number;
  offset: number;
  checkId: string;
  slug: string;
  canOverrideCheckChanges: boolean;
  openUsage: (changeType: string, path?: string) => void;
}) => {
  const { toast } = useToast();
  const {
    namespace: { name: namespace },
  } = useWorkspace();
  const organizationSlug = useCurrentOrganization()?.slug;
  const graphContext = useContext(GraphContext);
  const client = useQueryClient();

  const invalidateCheckOperations = () => {
    const key = createConnectQueryKey({
      schema: getCheckOperations,
      input: {
        checkId,
        graphName: graphContext?.graph?.name,
        namespace: graphContext?.graph?.namespace,
        limit,
        offset,
      },
      cardinality: 'finite',
    });
    client.invalidateQueries({
      queryKey: key,
    });
  };

  const { mutate: createOverrides, isPending: creatingOverrides } = useMutation(createOperationOverrides, {
    onSuccess: (d) => {
      if (d.response?.code === EnumStatusCode.OK) {
        invalidateCheckOperations();
      } else {
        toast({
          description: d.response?.details ?? 'Could not update overrides. Please try again.',
          duration: 3000,
        });
      }
    },
    onError: () => {
      toast({
        description: 'Could not update overrides. Please try again.',
        duration: 3000,
      });
    },
  });

  const { mutate: removeOverrides, isPending: removingOverrides } = useMutation(removeOperationOverrides, {
    onSuccess: (d) => {
      if (d.response?.code === EnumStatusCode.OK) {
        invalidateCheckOperations();
      } else {
        toast({
          description: d.response?.details ?? 'Could not remove override. Please try again.',
          duration: 3000,
        });
      }
    },
    onError: () => {
      toast({
        description: 'Could not remove override. Please try again.',
        duration: 3000,
      });
    },
  });

  return (
    <TableRow key={changeType + message} className="group">
      <TableCell className={cn(isBreaking ? 'text-destructive' : 'text-muted-foreground')}>
        <div className="flex items-center gap-2">
          {isBreaking ? <Cross1Icon /> : <CheckIcon />}
          <span className="block w-[160px] truncate" title={changeType}>
            {changeType}
          </span>
        </div>
      </TableCell>
      <TableCell>{message}</TableCell>
      <TableCell>{subgraphName}</TableCell>
      {operationHash && !hasIgnoreAll && (
        <TableCell>
          <Tooltip delayDuration={100}>
            <TooltipTrigger asChild>
              <div>
                <Switch
                  checked={hasOverride}
                  disabled={!canOverrideCheckChanges || creatingOverrides || removingOverrides}
                  onCheckedChange={() =>
                    hasOverride
                      ? removeOverrides({
                          graphName: graphContext?.graph?.name,
                          namespace: graphContext?.graph?.namespace,
                          operationHash,
                          checkId,
                          changes: [
                            {
                              changeType,
                              path,
                            },
                          ],
                        })
                      : createOverrides({
                          graphName: graphContext?.graph?.name,
                          namespace: graphContext?.graph?.namespace,
                          operationHash,
                          operationName,
                          checkId,
                          changes: [
                            {
                              changeType,
                              path,
                            },
                          ],
                        })
                  }
                />
              </div>
            </TooltipTrigger>
            <TooltipContent>
              {hasOverride ? (
                <>
                  Override active: future checks will <strong>not</strong> treat this change to {path} as breaking for
                  this operation.
                </>
              ) : (
                <>Toggle to prevent future checks from treating this change to {path} as breaking for this operation.</>
              )}
            </TooltipContent>
          </Tooltip>
        </TableCell>
      )}
      <TableCell>
        <div className="flex items-center gap-x-2">
          <Tooltip delayDuration={100}>
            <TooltipTrigger asChild>
              <Button disabled={!path} variant="ghost" size="icon-sm" asChild className="table-action">
                <Link
                  href={
                    path
                      ? {
                          pathname: `/[organizationSlug]/[namespace]/graph/[slug]/schema`,
                          query: {
                            organizationSlug,
                            namespace,
                            slug,
                            typename: path?.split('.')?.[0],
                          },
                        }
                      : '#'
                  }
                >
                  <GlobeIcon />
                </Link>
              </Button>
            </TooltipTrigger>
            <TooltipContent>
              {path ? 'Open in Explorer' : 'Cannot open in explorer. Path to type unavailable'}
            </TooltipContent>
          </Tooltip>

          <Tooltip delayDuration={100}>
            <TooltipTrigger asChild>
              <Button
                onClick={() => openUsage(changeType, path)}
                variant="ghost"
                size="icon-sm"
                className="table-action"
              >
                <BarChartIcon />
              </Button>
            </TooltipTrigger>
            <TooltipContent>View Usage</TooltipContent>
          </Tooltip>
        </div>
      </TableCell>
    </TableRow>
  );
};
