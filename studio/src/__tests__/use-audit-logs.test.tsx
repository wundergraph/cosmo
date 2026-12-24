import { cleanup, renderHook } from '@testing-library/react';
import { NuqsTestingAdapter } from 'nuqs/adapters/testing';
import type { ReactNode } from 'react';
import {
  getAuditLogFilterOptions,
  getAuditLogs,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform-PlatformService_connectquery';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { useAuditLogFilterOptions, useAuditLogs } from '@/hooks/use-audit-logs';

const useQuery = vi.hoisted(() => vi.fn());

vi.mock('@connectrpc/connect-query', () => ({ useQuery }));

beforeEach(() => {
  vi.useFakeTimers({ now: new Date('2026-12-24T12:20:10.000Z') });
});

afterEach(() => {
  cleanup();
  useQuery.mockReset();
  vi.useRealTimers();
});

test.each([
  [
    'a chosen quarter of an hour',
    { dateRange: '{"start":"2026-12-24T10:15:00.000Z","end":"2026-12-24T10:30:00.000Z"}' },
    { start: '2026-12-24T10:15:00.000Z', end: '2026-12-24T10:30:00.000Z' },
  ],
  ['the last hour', { range: '1' }, { start: '2026-12-24T11:20:59.000Z', end: '2026-12-24T12:20:59.000Z' }],
])('that the filters and the table ask for the same dates: %s', (_, searchParams, expected) => {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <NuqsTestingAdapter searchParams={searchParams}>{children}</NuqsTestingAdapter>
  );

  renderHook(
    () => {
      useAuditLogs();
      useAuditLogFilterOptions();
    },
    { wrapper },
  );

  for (const method of [getAuditLogs, getAuditLogFilterOptions]) {
    const input = useQuery.mock.calls.find(([calledMethod]) => calledMethod === method)?.[1];

    expect({
      start: new Date(input.startDate).toISOString(),
      end: new Date(input.endDate).toISOString(),
    }).toEqual(expected);
  }
});
