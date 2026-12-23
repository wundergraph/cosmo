import type { Organization } from '@/components/app-provider';
import { z } from 'zod';

const MAX_INT32 = 2_147_483_647;
const secondsPerUnit = { hours: 3600, days: 86_400 } as const;
export const resetWindowUnits = Object.keys(secondsPerUnit) as ResetWindowUnit[];

export type ResetWindowUnit = keyof typeof secondsPerUnit;

/**
 * Whether Prompt-to-Query is enabled for the organization and its terms were accepted at least once. An
 * acceptance of an older revision of the terms counts, as it does when the control plane generates a query.
 */
export const isPromptToQueryActive = (
  organization: Pick<Organization, 'features' | 'acceptedFeatureTerms'> | undefined,
): boolean =>
  !!organization?.features.some(({ id, enabled }) => id === 'prompt-to-query' && enabled) &&
  organization.acceptedFeatureTerms.some(({ featureId }) => featureId === 'prompt-to-query');

/** Splits a reset window into the largest unit that holds it exactly, e.g. 86400 is 1 day. */
export const splitResetWindow = (seconds: number): { amount: number; unit: ResetWindowUnit } => {
  const unit = resetWindowUnits.findLast((unit) => seconds % secondsPerUnit[unit] === 0) ?? 'hours';
  return { amount: seconds / secondsPerUnit[unit], unit };
};

export const formatResetWindow = (seconds: number): string => {
  const { amount, unit } = splitResetWindow(seconds);
  return `${amount.toLocaleString('en-US')} ${amount === 1 ? unit.slice(0, -1) : unit}`;
};

export const formatRequestLimit = (limit: number): string =>
  `${limit.toLocaleString('en-US')} ${limit === 1 ? 'request' : 'requests'}`;

/**
 * The usage to show at `now`. A window can end while the page is open, and the requests used in it no longer
 * count then.
 */
export const currentUsage = (
  { used, resetsAt }: { used: number; resetsAt?: string },
  now = new Date(),
): { used: number; resetsAt: Date | undefined } => {
  const windowEnd = resetsAt ? new Date(resetsAt) : undefined;
  return windowEnd && windowEnd > now ? { used, resetsAt: windowEnd } : { used: 0, resetsAt: undefined };
};

const limitMessage = 'The limit must be a whole number of 0 or more requests.';
const resetWindowMessage = 'The reset window must be a whole number of 1 or more.';

const allotmentFormSchema = z
  .object({
    limit: z
      .string()
      .trim()
      .regex(/^\d+$/, limitMessage)
      .transform(Number)
      .pipe(z.number().max(MAX_INT32, `The limit cannot be more than ${formatRequestLimit(MAX_INT32)}.`)),
    resetWindowAmount: z
      .string()
      .trim()
      .regex(/^\d+$/, resetWindowMessage)
      .transform(Number)
      .pipe(z.number().min(1, resetWindowMessage)),
    resetWindowUnit: z.enum(resetWindowUnits),
  })
  .transform(({ limit, resetWindowAmount, resetWindowUnit }) => ({
    limit,
    resetWindowSeconds: resetWindowAmount * secondsPerUnit[resetWindowUnit],
  }))
  .refine(({ resetWindowSeconds }) => resetWindowSeconds <= MAX_INT32, 'The reset window is too long.');

export type AllotmentFormValues = z.input<typeof allotmentFormSchema>;

export type AllotmentFormResult =
  | { ok: true; allotment: z.output<typeof allotmentFormSchema> }
  | { ok: false; error: string };

export const parseAllotmentForm = (values: AllotmentFormValues): AllotmentFormResult => {
  const parsed = allotmentFormSchema.safeParse(values);
  return parsed.success ? { ok: true, allotment: parsed.data } : { ok: false, error: parsed.error.issues[0].message };
};
