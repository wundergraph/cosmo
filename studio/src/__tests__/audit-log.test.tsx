import { create } from '@bufbuild/protobuf';
import { cleanup, render, screen } from '@testing-library/react';
import { AuditLogSchema } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { afterEach, describe, expect, test } from 'vitest';
import { AuditLogTable } from '@/components/audit-log-table';
import { auditLogDates, auditLogParams, auditLogTimes, hubActionLabel } from '@/lib/audit-log';

afterEach(() => cleanup());

const hubEntry = {
  id: '1',
  actorType: 'user',
  actorDisplayName: 'ana@acme.com',
  auditAction: 'hub.proposal.created',
  action: 'created',
  auditableDisplayName: 'Add reviews',
  createdAt: '2026-12-24T12:00:00.000Z',
};

describe('AuditLogTable', () => {
  test('An entry of an agent shows the person and the agent in two places', () => {
    render(<AuditLogTable logs={[create(AuditLogSchema, { ...hubEntry, agentName: 'Claude laptop' })]} />);

    expect(screen.getByText('ana@acme.com')).toBeTruthy();
    expect(screen.getByText('through Claude laptop')).toBeTruthy();
  });

  test('An entry that arrived two hours after the action says that it came late', () => {
    render(<AuditLogTable logs={[create(AuditLogSchema, { ...hubEntry, occurredAt: '2026-12-24T10:00:00.000Z' })]} />);

    expect(screen.getByText(/^Came late, arrived/)).toBeTruthy();
  });

  test.each([
    ['agent_token.created', 'created'],
    ['agent_token.revoked', 'revoked'],
  ])('An entry %s names the token and its owner', (auditAction, action) => {
    render(
      <AuditLogTable
        logs={[
          create(AuditLogSchema, {
            ...hubEntry,
            auditAction,
            action,
            auditableDisplayName: 'release bot',
            targetType: 'user',
            targetDisplayName: 'joe@acme.com',
          }),
        ]}
      />,
    );

    const cell = screen.getByText('release bot').closest('td');
    expect(cell?.textContent).toBe(`Agent tokenrelease botofjoe@acme.com${action}${auditAction}`);
  });

  test('An entry that Cosmo wrote itself shows neither an agent nor a late arrival', () => {
    render(<AuditLogTable logs={[create(AuditLogSchema, hubEntry)]} />);

    expect(screen.queryByText(/^through/)).toBeNull();
    expect(screen.queryByText(/^Came late/)).toBeNull();
  });
});

describe('hubActionLabel', () => {
  test.each([
    ['hub.proposal.created', 'Proposal created'],
    ['hub.review.changes_requested', 'Review changes requested'],
  ])('%s reads "%s"', (auditAction, expected) => {
    expect(hubActionLabel(auditAction)).toBe(expected);
  });
});

describe('auditLogTimes', () => {
  test('An entry that arrived one minute after the action is not late', () => {
    expect(auditLogTimes({ createdAt: '2026-12-24T12:01:00.000Z', occurredAt: '2026-12-24T12:00:00.000Z' })).toEqual({
      happenedAt: new Date('2026-12-24T12:00:00.000Z'),
      lateArrival: undefined,
    });
  });

  test('An entry that arrived five minutes after the action is late', () => {
    expect(auditLogTimes({ createdAt: '2026-12-24T12:05:00.000Z', occurredAt: '2026-12-24T12:00:00.000Z' })).toEqual({
      happenedAt: new Date('2026-12-24T12:00:00.000Z'),
      lateArrival: new Date('2026-12-24T12:05:00.000Z'),
    });
  });
});

describe('the dates of the audit log', () => {
  test('Without parameters the page shows the last day up to the end of the current minute', () => {
    expect(auditLogDates({ range: null, dateRange: null }, new Date('2026-12-24T12:00:20.000Z'))).toEqual({
      start: new Date('2026-12-23T12:00:59.999Z'),
      end: new Date('2026-12-24T12:00:59.999Z'),
      range: 24,
    });
  });

  test('Dates in an address that was shared before are still read', () => {
    const dateRange = auditLogParams.dateRange.parse(
      '{"start":"2026-12-01T00:00:00+01:00","end":"2026-12-02T23:59:00+01:00"}',
    );

    expect(auditLogDates({ range: null, dateRange })).toEqual({
      start: new Date('2026-11-30T23:00:00.000Z'),
      end: new Date('2026-12-02T22:59:00.000Z'),
      range: undefined,
    });
  });

  test('Dates in an address that are no dates are ignored', () => {
    expect(auditLogParams.dateRange.parse('{"start":"yesterday","end":"today"}')).toBeNull();
  });
});
