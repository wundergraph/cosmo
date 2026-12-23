import { create } from '@bufbuild/protobuf';
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  PromptToQueryAllotmentSchema,
  PromptToQueryMemberAllotmentSchema,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { AllotmentReset } from '@/components/prompt-to-query/allotment-reset';
import { AllotmentUsage } from '@/components/prompt-to-query/allotment-usage';
import { MemberAllotmentRow } from '@/components/prompt-to-query/member-allotment-row';
import { OrganizationUsage } from '@/components/prompt-to-query/organization-usage';
import { TooltipProvider } from '@/components/ui/tooltip';
import { EditAllotmentDialog } from '@/components/prompt-to-query/edit-allotment-dialog';
import {
  formatResetWindow,
  isPromptToQueryActive,
  parseAllotmentForm,
  splitResetWindow,
} from '@/lib/prompt-to-query-allotments';

const mutation = vi.hoisted(() => ({ mutate: vi.fn(), isPending: false }));
vi.mock('@connectrpc/connect-query', () => ({ useMutation: () => mutation }));
vi.mock('@/components/ui/use-toast', () => ({ toast: vi.fn() }));

globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
};

const accepted = { featureId: 'prompt-to-query', lastAcceptedAt: '2020-01-01T00:00:00.000Z' };

describe('Prompt-to-Query availability', () => {
  test('Prompt-to-Query is active when it is enabled and an old revision of its terms was accepted', () => {
    expect(
      isPromptToQueryActive({
        features: [{ id: 'prompt-to-query', enabled: true }],
        acceptedFeatureTerms: [accepted],
      }),
    ).toBe(true);
  });

  test('Prompt-to-Query is not active when its terms were accepted but the feature is disabled', () => {
    expect(
      isPromptToQueryActive({
        features: [{ id: 'prompt-to-query', enabled: false }],
        acceptedFeatureTerms: [accepted],
      }),
    ).toBe(false);
  });

  test('Prompt-to-Query is not active when only the terms of the generative AI feature were accepted', () => {
    expect(
      isPromptToQueryActive({
        features: [{ id: 'prompt-to-query', enabled: true }],
        acceptedFeatureTerms: [{ featureId: 'ai' }],
      }),
    ).toBe(false);
  });
});

describe('Reset window', () => {
  test('A reset window is shown in the largest unit that holds it exactly', () => {
    expect(splitResetWindow(36 * 3600)).toEqual({ amount: 36, unit: 'hours' });
    expect(formatResetWindow(86_400)).toBe('1 day');
    expect(formatResetWindow(30 * 86_400)).toBe('30 days');
    expect(formatResetWindow(3600)).toBe('1 hour');
  });
});

describe('Allotment form values', () => {
  test('A limit of 0 requests is accepted and the reset window is converted to seconds', () => {
    expect(parseAllotmentForm({ limit: '0', resetWindowAmount: '2', resetWindowUnit: 'hours' })).toEqual({
      ok: true,
      allotment: { limit: 0, resetWindowSeconds: 7200 },
    });
  });

  test.each(['', '-1', '1.5', '1e3', '2147483648'])('A limit of "%s" is refused', (limit) => {
    expect(parseAllotmentForm({ limit, resetWindowAmount: '1', resetWindowUnit: 'days' }).ok).toBe(false);
  });

  test('A reset window of 0 days and a reset window longer than the API can hold are refused', () => {
    expect(parseAllotmentForm({ limit: '1', resetWindowAmount: '0', resetWindowUnit: 'days' }).ok).toBe(false);
    expect(parseAllotmentForm({ limit: '1', resetWindowAmount: '24856', resetWindowUnit: 'days' })).toEqual({
      ok: false,
      error: 'The reset window is too long.',
    });
  });
});

describe('Allotment usage', () => {
  const inThreeDays = () => new Date(Date.now() + 3 * 86_400_000 + 60_000).toISOString();
  const renderUsage = (values: { limit: number; used: number; resetsAt?: string }) => {
    const allotment = create(PromptToQueryAllotmentSchema, { resetWindowSeconds: 7 * 86_400, ...values });
    render(
      <TooltipProvider>
        <AllotmentUsage label="Usage" allotment={allotment} />
        <AllotmentReset allotment={allotment} />
      </TooltipProvider>,
    );
  };

  afterEach(() => cleanup());

  test('A running window shows the requests used of the limit and when it resets', () => {
    renderUsage({ limit: 25, used: 10, resetsAt: inThreeDays() });

    expect(screen.getByText('10 of 25 requests')).toBeDefined();
    expect(screen.getByRole('progressbar').getAttribute('aria-valuenow')).toBe('10');
    expect(screen.getByText('Resets in 3 days')).toBeDefined();
  });

  test('A limit lowered below the requests already used shows the limit as reached with a full bar', () => {
    renderUsage({ limit: 5, used: 10, resetsAt: inThreeDays() });

    expect(screen.getByText('10 of 5 requests (limit reached)')).toBeDefined();
    expect(screen.getByRole('progressbar').getAttribute('aria-valuenow')).toBe('5');
  });

  test('A window that ended while the page was open shows 0 requests used and no reset time', () => {
    renderUsage({ limit: 25, used: 10, resetsAt: new Date(Date.now() - 1000).toISOString() });

    expect(screen.getByText('0 of 25 requests')).toBeDefined();
    expect(screen.getByText('Starts with the next request')).toBeDefined();
  });

  test('A limit of 0 requests shows the member as blocked without a bar or a reset time', () => {
    renderUsage({ limit: 0, used: 0 });

    expect(screen.getByText('Blocked')).toBeDefined();
    expect(screen.queryByRole('progressbar')).toBeNull();
    expect(screen.queryByText('Starts with the next request')).toBeNull();
  });
});

describe('Organization limit', () => {
  const renderMemberWithoutAllotment = (isOrganizationUnlimited: boolean) =>
    render(
      <table>
        <tbody>
          <MemberAllotmentRow
            member={create(PromptToQueryMemberAllotmentSchema, { email: 'ann@example.com', active: true })}
            isOrganizationUnlimited={isOrganizationUnlimited}
            onEdit={vi.fn()}
            onRemove={vi.fn()}
          />
        </tbody>
      </table>,
    );

  afterEach(() => cleanup());

  test('An organization without a limit shows its limit as unlimited without a usage bar', () => {
    render(<OrganizationUsage />);

    expect(screen.getByText('Unlimited')).toBeDefined();
    expect(screen.queryByRole('progressbar')).toBeNull();
  });

  test('A member without an allotment is shown as unlimited when the organization has no limit', () => {
    renderMemberWithoutAllotment(true);

    expect(screen.getByText('Unlimited')).toBeDefined();
  });

  test('A member without an allotment is shown as sharing the organization limit when the organization has one', () => {
    renderMemberWithoutAllotment(false);

    expect(screen.getByText('Shares organization limit')).toBeDefined();
    expect(screen.queryByText('Unlimited')).toBeNull();
  });
});

describe('Edit allotment dialog', () => {
  const member = create(PromptToQueryMemberAllotmentSchema, {
    orgMemberUserId: 'user-1',
    email: 'joe@example.com',
    active: true,
    allotment: { limit: 25, resetWindowSeconds: 86_400 },
  });
  const limitInput = () => screen.getByLabelText('Request limit') as HTMLInputElement;
  const saveButton = () => screen.getByRole('button', { name: 'Save' }) as HTMLButtonElement;

  beforeEach(() => {
    mutation.mutate.mockClear();
    mutation.isPending = false;
  });
  afterEach(() => cleanup());

  test('Saving a changed limit sends the new limit with the unchanged reset window in seconds', () => {
    const onDone = vi.fn();
    render(<EditAllotmentDialog member={member} onClose={vi.fn()} onDone={onDone} />);

    expect(limitInput().value).toBe('25');
    fireEvent.change(limitInput(), { target: { value: '50' } });
    fireEvent.click(saveButton());

    const [input, handlers] = mutation.mutate.mock.calls[0];
    expect(input).toEqual({ orgMemberUserId: 'user-1', limit: 50, resetWindowSeconds: 86_400 });
    act(() => handlers.onSuccess({ response: { code: EnumStatusCode.OK } }));
    expect(onDone).toHaveBeenCalledOnce();
  });

  test('A server refusal is shown in the dialog until a value changes', () => {
    const onDone = vi.fn();
    render(<EditAllotmentDialog member={member} onClose={vi.fn()} onDone={onDone} />);

    fireEvent.click(saveButton());
    act(() =>
      mutation.mutate.mock.calls[0][1].onSuccess({
        response: { code: EnumStatusCode.ERR_NOT_FOUND, details: 'The user is not a member of this organization.' },
      }),
    );

    expect(screen.getByRole('alert').textContent).toBe('The user is not a member of this organization.');
    expect(onDone).not.toHaveBeenCalled();
    fireEvent.change(limitInput(), { target: { value: '26' } });
    expect(screen.queryByRole('alert')).toBeNull();
  });

  test('A member without an allotment opens an empty limit without an error, and it cannot be saved', () => {
    render(
      <EditAllotmentDialog
        member={create(PromptToQueryMemberAllotmentSchema, { orgMemberUserId: 'user-2', email: 'ann@example.com' })}
        onClose={vi.fn()}
        onDone={vi.fn()}
      />,
    );

    expect(limitInput().value).toBe('');
    expect(screen.queryByRole('alert')).toBeNull();
    expect(saveButton().disabled).toBe(true);
  });

  test('Every input is disabled while the allotment is being saved', () => {
    mutation.isPending = true;
    render(<EditAllotmentDialog member={member} onClose={vi.fn()} onDone={vi.fn()} />);

    expect(limitInput().disabled).toBe(true);
    expect((screen.getByLabelText('Resets every') as HTMLInputElement).disabled).toBe(true);
    expect((screen.getByRole('combobox') as HTMLButtonElement).disabled).toBe(true);
  });
});
