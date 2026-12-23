import { cleanup, render, screen } from '@testing-library/react';
import { afterEach, expect, test, vi } from 'vitest';
import { ChangesTable } from '@/components/checks/changes-table';

vi.mock('@/hooks/use-check-params', () => ({ useCheckParams: () => ({ checkId: 'check-id', slug: 'main' }) }));
vi.mock('@/hooks/use-pagination-params', () => ({ usePaginationParams: () => ({ pageSize: 10, offset: 0 }) }));
vi.mock('@/components/checks/use-open-usage', () => ({ useOpenUsage: () => vi.fn() }));

afterEach(cleanup);

test('The changes table shows a "No changes found" message instead of the table when there are no changes', () => {
  render(<ChangesTable changes={[]} caption="0 Impacting Changes" canOverrideCheckChanges={false} />);

  expect(screen.getByText('No changes found')).toBeTruthy();
  expect(screen.queryByRole('table')).toBeNull();
});
