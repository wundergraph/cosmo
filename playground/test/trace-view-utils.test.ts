import { describe, expect, test } from 'vitest';
import { hasTraceResponse } from '../src/components/playground/trace-view-utils';

const responseWithTrace = JSON.stringify({
  data: { employees: [{ id: '1' }] },
  extensions: { trace: { version: 1, info: { trace_start_unix: 1 } } },
});

describe('hasTraceResponse', () => {
  test.each(['x-wg-trace', 'X-WG-TRACE', 'X-Wg-Trace'])('recognizes %s', (headerName) => {
    expect(hasTraceResponse(JSON.stringify({ [headerName]: 'true' }), responseWithTrace)).toBe(true);
  });

  test('returns false when the response has no trace', () => {
    const responseWithoutTrace = JSON.stringify({ data: { employees: [{ id: '1' }] } });
    expect(hasTraceResponse('{"X-WG-TRACE":"true"}', responseWithoutTrace)).toBe(false);
  });
});
