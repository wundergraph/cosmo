import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { toast } from '@/components/ui/use-toast';
import {
  AllotmentFormValues,
  parseAllotmentForm,
  ResetWindowUnit,
  resetWindowUnits,
  splitResetWindow,
} from '@/lib/prompt-to-query-allotments';
import { useMutation } from '@connectrpc/connect-query';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { upsertPromptToQueryAllotment } from '@wundergraph/cosmo-connect/dist/platform/v1/platform-PlatformService_connectquery';
import { PromptToQueryMemberAllotment } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { FormEvent, useReducer } from 'react';

const DEFAULT_RESET_WINDOW_SECONDS = 30 * 24 * 60 * 60;

type AllotmentFormState = {
  values: AllotmentFormValues;
  /** Whether the user changed a value, so an untouched form does not open with an error. */
  isEdited: boolean;
  /** The server's refusal, shown until a value changes. */
  serverError?: string;
};

type AllotmentFormAction =
  | { type: 'SET_LIMIT'; value: string }
  | { type: 'SET_RESET_WINDOW_AMOUNT'; value: string }
  | { type: 'SET_RESET_WINDOW_UNIT'; value: ResetWindowUnit }
  | { type: 'SAVE_FAILED'; details: string };

const allotmentFormReducer = (state: AllotmentFormState, action: AllotmentFormAction): AllotmentFormState => {
  switch (action.type) {
    case 'SET_LIMIT':
      return { values: { ...state.values, limit: action.value }, isEdited: true };
    case 'SET_RESET_WINDOW_AMOUNT':
      return { values: { ...state.values, resetWindowAmount: action.value }, isEdited: true };
    case 'SET_RESET_WINDOW_UNIT':
      return { values: { ...state.values, resetWindowUnit: action.value }, isEdited: true };
    case 'SAVE_FAILED':
      return { ...state, serverError: action.details };
  }
};

const initialFormState = ({ allotment }: PromptToQueryMemberAllotment): AllotmentFormState => {
  const { amount, unit } = splitResetWindow(allotment?.resetWindowSeconds ?? DEFAULT_RESET_WINDOW_SECONDS);
  return {
    values: {
      limit: allotment ? String(allotment.limit) : '',
      resetWindowAmount: String(amount),
      resetWindowUnit: unit,
    },
    isEdited: false,
  };
};

export const EditAllotmentDialog = ({
  member,
  onClose,
  onDone,
}: {
  member: PromptToQueryMemberAllotment;
  onClose: () => void;
  onDone: () => void;
}) => {
  const { mutate, isPending } = useMutation(upsertPromptToQueryAllotment);
  const [{ values, isEdited, serverError }, dispatch] = useReducer(allotmentFormReducer, member, initialFormState);

  const parsed = parseAllotmentForm(values);
  const error = serverError ?? (isEdited && !parsed.ok ? parsed.error : undefined);

  const close = () => {
    if (!isPending) {
      onClose();
    }
  };

  const submit = (event: FormEvent) => {
    event.preventDefault();

    if (!parsed.ok || isPending) {
      return;
    }

    mutate(
      { orgMemberUserId: member.orgMemberUserId, ...parsed.allotment },
      {
        onSuccess: ({ response }) => {
          if (response?.code !== EnumStatusCode.OK) {
            dispatch({
              type: 'SAVE_FAILED',
              details: response?.details || 'Could not save the allotment. Please try again.',
            });
            return;
          }

          toast({ description: 'Allotment saved successfully.', duration: 3000 });
          onDone();
        },
        onError: () => dispatch({ type: 'SAVE_FAILED', details: 'Could not save the allotment. Please try again.' }),
      },
    );
  };

  return (
    <Dialog open onOpenChange={(open) => !open && close()}>
      <DialogContent>
        <form onSubmit={submit}>
          <DialogHeader>
            <DialogTitle>{member.allotment ? 'Edit allotment' : 'Set allotment'}</DialogTitle>
            <DialogDescription className="[overflow-wrap:anywhere]">
              Choose how many Prompt-to-Query requests {member.email} can make. Their requests also count toward the
              organization limit.
            </DialogDescription>
          </DialogHeader>

          <div className="my-4 space-y-4">
            <div className="space-y-2">
              <label className="text-sm font-medium" htmlFor="allotment-limit">
                Request limit
              </label>
              <Input
                id="allotment-limit"
                autoFocus
                type="number"
                min={0}
                step={1}
                disabled={isPending}
                value={values.limit}
                onChange={(event) => dispatch({ type: 'SET_LIMIT', value: event.target.value })}
                aria-invalid={!!error}
                aria-describedby={error ? 'allotment-error' : 'allotment-limit-hint'}
              />
              <p id="allotment-limit-hint" className="text-sm text-muted-foreground">
                Use 0 to block this member from using Prompt-to-Query.
              </p>
            </div>

            <div className="space-y-2">
              <label className="text-sm font-medium" htmlFor="allotment-reset-window">
                Resets every
              </label>
              <div className="flex gap-x-2">
                <Input
                  id="allotment-reset-window"
                  type="number"
                  min={1}
                  step={1}
                  disabled={isPending}
                  value={values.resetWindowAmount}
                  onChange={(event) => dispatch({ type: 'SET_RESET_WINDOW_AMOUNT', value: event.target.value })}
                  aria-invalid={!!error}
                  aria-describedby={error ? 'allotment-error' : undefined}
                />
                <Select
                  disabled={isPending}
                  value={values.resetWindowUnit}
                  onValueChange={(value) =>
                    dispatch({ type: 'SET_RESET_WINDOW_UNIT', value: value as ResetWindowUnit })
                  }
                >
                  <SelectTrigger aria-label="Reset window unit" className="w-36">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {resetWindowUnits.map((unit) => (
                      <SelectItem key={unit} value={unit}>
                        {unit}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            </div>

            {error && (
              <p id="allotment-error" role="alert" className="text-sm text-destructive">
                {error}
              </p>
            )}
          </div>

          <DialogFooter>
            <Button type="button" variant="secondary" disabled={isPending} onClick={close}>
              Cancel
            </Button>
            <Button type="submit" disabled={!parsed.ok} isLoading={isPending}>
              Save
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
};
