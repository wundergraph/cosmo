import { ConfirmDialog } from '@/components/playground/graph-collections/dialogs/confirm-dialog';
import { toast } from '@/components/ui/use-toast';
import { useMutation } from '@connectrpc/connect-query';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { deletePromptToQueryAllotment } from '@wundergraph/cosmo-connect/dist/platform/v1/platform-PlatformService_connectquery';
import { PromptToQueryMemberAllotment } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';

const reportFailure = (details?: string) =>
  toast({ description: details || 'Could not remove the allotment. Please try again.', duration: 3000 });

export const RemoveAllotmentDialog = ({
  member,
  onClose,
  onDone,
}: {
  member: PromptToQueryMemberAllotment;
  onClose: () => void;
  onDone: () => void;
}) => {
  const { mutate, isPending } = useMutation(deletePromptToQueryAllotment);

  return (
    <ConfirmDialog
      title="Remove allotment?"
      description={`${member.email} will no longer have their own limit. Any organization limit still applies.`}
      confirmLabel="Remove"
      isPending={isPending}
      onClose={onClose}
      onConfirm={() =>
        mutate(
          { orgMemberUserId: member.orgMemberUserId },
          {
            onSuccess: ({ response }) => {
              if (response?.code !== EnumStatusCode.OK) {
                reportFailure(response?.details);
                return;
              }

              toast({ description: 'Allotment removed successfully.', duration: 3000 });
              onDone();
            },
            onError: () => reportFailure(),
          },
        )
      }
    />
  );
};
