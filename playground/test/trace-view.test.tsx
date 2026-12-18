// @vitest-environment jsdom
import { readFileSync } from 'node:fs';
import { act } from 'react';
import { createRoot } from 'react-dom/client';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { TraceContext, TraceView } from '../src/components/playground/trace-view';

const traceFixture = JSON.parse(
  readFileSync('../router-tests/operations/testdata/fixtures/query_plans/query_plan_with_trace_no_data.json', 'utf8'),
);
const traceResponse = JSON.stringify(traceFixture);

class ResizeObserverMock {
  observe() {}
  unobserve() {}
  disconnect() {}
}

beforeEach(() => {
  vi.stubGlobal('ResizeObserver', ResizeObserverMock);
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
});

afterEach(() => {
  vi.unstubAllGlobals();
  document.body.replaceChildren();
});

async function renderTraceView(headers: string, response: string) {
  const container = document.createElement('div');
  document.body.append(container);
  const root = createRoot(container);

  await act(async () => {
    root.render(
      <TraceContext.Provider
        value={{
          query: 'query { employees { id } }',
          headers,
          response,
          subgraphs: [],
          clientValidationEnabled: true,
          setClientValidationEnabled: () => {},
          forcedTheme: 'light',
        }}
      >
        <TraceView />
      </TraceContext.Provider>,
    );
  });

  return {
    container,
    cleanup: async () => {
      await act(async () => root.unmount());
      container.remove();
    },
  };
}

describe('TraceView', () => {
  test.each(['x-wg-trace', 'X-WG-TRACE', 'X-Wg-Trace'])('renders the trace tree for %s', async (headerName) => {
    const { container, cleanup } = await renderTraceView(JSON.stringify({ [headerName]: 'true' }), traceResponse);

    expect(container.textContent).toContain('Plan');
    expect(container.textContent).not.toContain('No trace found');
    await cleanup();
  });

  test.each([
    ['no trace header', '{}'],
    ['no header editor content', ''],
    ['conflicting header spellings', '{"x-wg-trace":"","X-WG-TRACE":"true"}'],
    ['an invalid header editor value', '{'],
  ])('renders the returned trace with %s', async (_description, headers) => {
    const { container, cleanup } = await renderTraceView(headers, traceResponse);

    expect(container.textContent).toContain('Plan');
    expect(container.textContent).not.toContain('No trace found');
    await cleanup();
  });

  test('shows the empty state when the response has no trace', async () => {
    const responseWithoutTrace = JSON.stringify({ data: { employees: [{ id: '1' }] } });
    const { container, cleanup } = await renderTraceView('{"X-WG-TRACE":"true"}', responseWithoutTrace);

    expect(container.textContent).toContain('No trace found');
    await cleanup();
  });

  test.each(['x-wg-trace', 'X-WG-TRACE', 'X-Wg-Trace'])(
    'shows the waterfall message when %s requests no load stats',
    async (name) => {
      const headers = JSON.stringify({ [name]: 'exclude_load_stats' });
      const { container, cleanup } = await renderTraceView(headers, traceResponse);
      const waterfallTab = Array.from(container.querySelectorAll('[role="tab"]')).find((tab) =>
        tab.textContent?.includes('Waterfall View'),
      );

      expect(waterfallTab).toBeDefined();
      await act(async () => {
        waterfallTab?.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, button: 0 }));
      });

      expect(container.textContent).toContain('Cannot show waterfall view');
      await cleanup();
    },
  );
});
