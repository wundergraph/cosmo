import { afterAll, beforeAll, describe, expect, test } from 'vitest';
import * as Sentry from '@sentry/node';
import { withRequestSpans, withSpan } from '../src/core/tracing.js';

type TransactionEvent = {
  transaction?: string;
  contexts?: { trace?: { trace_id?: string; span_id?: string } };
  spans?: {
    span_id: string;
    parent_span_id?: string;
    description?: string;
    status?: string;
    data?: Record<string, unknown>;
  }[];
};

/**
 * Append-only, and never cleared: `Sentry.init` is process-wide, so there is one
 * transport for the whole file. Each test selects its own transaction by trace id
 * instead of owning the buffer, so concurrent tests cannot see or clear each other's.
 */
const sentTransactions: TransactionEvent[] = [];

function capturingTransport() {
  return {
    send: (envelope: any) => {
      const items = envelope[1] as [{ type: string }, unknown][];
      for (const [itemHeader, payload] of items) {
        if (itemHeader.type === 'transaction') {
          sentTransactions.push(payload as TransactionEvent);
        }
      }
      return Promise.resolve({});
    },
    flush: () => Promise.resolve(true),
  };
}

/** Waits past the exporter's debounced flush, then returns this trace's transaction. */
async function transactionOf(traceId: string): Promise<TransactionEvent | undefined> {
  await new Promise((resolve) => setTimeout(resolve, 250));
  await Sentry.flush(2000);
  return sentTransactions.find((t) => t.contexts?.trace?.trace_id === traceId);
}

function spanNames(tx: TransactionEvent | undefined): string[] {
  return (tx?.spans ?? []).map((s) => s.description ?? '').sort();
}

/** A promise plus its resolver, for handing control between the two concurrent requests. */
function deferred<T = void>() {
  let settle!: (value: T) => void;
  const promise = new Promise<T>((resolve) => {
    settle = resolve;
  });
  return { promise, resolve: settle };
}

/** Runs `fn` inside a root span, and resolves with that span's trace id. */
async function inRequest(fn: (root: Sentry.Span) => Promise<void>): Promise<string> {
  let traceId = '';
  await Sentry.startSpanManual({ name: 'http.server' }, async (root) => {
    traceId = Sentry.spanToJSON(root).trace_id ?? '';
    await fn(root);
    root.end();
  });
  return traceId;
}

beforeAll(() => {
  Sentry.init({
    dsn: 'https://public@example.invalid/1',
    tracesSampleRate: 1,
    transport: capturingTransport,
    integrations: [],
    defaultIntegrations: false,
  });
});

afterAll(async () => {
  await Sentry.close(2000);
});

describe('request span lifetime', () => {
  test('An abort registered after the request root ends leaves both unfinished and late child spans alone', async () => {
    await Sentry.startSpanManual({ name: 'http.server' }, async (root) => {
      const handler = Sentry.startInactiveSpan({ name: 'fastifyConnectPlugin - route-handler' });
      root.end();

      const backgroundWork = Sentry.startInactiveSpan({ name: 'background work' });
      await withRequestSpans(AbortSignal.abort(), () => Promise.resolve());

      expect(handler.isRecording()).toBe(true);
      expect(backgroundWork.isRecording()).toBe(true);
      handler.end();
      backgroundWork.end();
    });
  });

  test.each(['before', 'after'])(
    'Exports nested spans when HTTP instrumentation ends the root %s Connect signals the abort',
    async (rootEnd) => {
      const controller = new AbortController();
      const traceId = await Sentry.startSpanManual({ name: 'http.server' }, async (root) => {
        const request = Sentry.startInactiveSpan({ name: 'fastify.request' });
        const handler = Sentry.startInactiveSpan({ name: 'fastifyConnectPlugin - route-handler', parentSpan: request });
        await Sentry.withActiveSpan(handler, () =>
          withRequestSpans(controller.signal, async () => {
            await withSpan('Auth.authenticate', async () => {});
            const update = Sentry.startInactiveSpan({ name: 'SubgraphRepository.update' });
            const compose = Sentry.startInactiveSpan({ name: 'FederatedGraphRepository.compose', parentSpan: update });
            const worker = Sentry.startInactiveSpan({
              name: 'ComposeGraphsPool.composeGraphsInWorker',
              parentSpan: compose,
            });

            // Simulate HTTP instrumentation closing the root on disconnect or later, after a deadline.
            if (rootEnd === 'before') {
              root.end();
            }
            controller.abort();
            expect(worker.isRecording()).toBe(false);
            if (rootEnd === 'after') {
              expect(root.isRecording()).toBe(true);
              root.end();
            }
          }),
        );
        return Sentry.spanToJSON(root).trace_id ?? '';
      });

      const tx = await transactionOf(traceId);
      const spans = new Map(tx?.spans?.map((span) => [span.description, span]));
      let parentId = tx?.contexts?.trace?.span_id;
      expect(parentId).toBeDefined();
      for (const name of [
        'fastify.request',
        'fastifyConnectPlugin - route-handler',
        'SubgraphRepository.update',
        'FederatedGraphRepository.compose',
        'ComposeGraphsPool.composeGraphsInWorker',
      ]) {
        const span = spans.get(name);
        expect(span).toMatchObject({
          parent_span_id: parentId,
          status: 'deadline_exceeded',
          data: { 'cosmo.span.ended_by': 'request_aborted' },
        });
        parentId = span?.span_id;
      }

      const auth = spans.get('Auth.authenticate');
      expect(auth?.parent_span_id).toBe(spans.get('fastifyConnectPlugin - route-handler')?.span_id);
      expect(auth?.data?.['cosmo.span.ended_by']).toBeUndefined();
    },
  );

  test('An already-aborted request ends spans opened synchronously before the handler settles', async () => {
    const handler = deferred();
    await inRequest(async () => {
      let work: Sentry.Span | undefined;
      const result = withRequestSpans(AbortSignal.abort(), () => {
        work = Sentry.startInactiveSpan({ name: 'SubgraphRepository.update' });
        return handler.promise;
      });

      expect(work?.isRecording()).toBe(false);
      handler.resolve();
      await result;
    });
  });
});

describe('span export when a request is aborted', () => {
  test('exports spans that completed before the abort', async () => {
    const controller = new AbortController();

    const traceId = await inRequest(async () => {
      await withRequestSpans(controller.signal, async () => {
        await withSpan('Auth.authenticate', async () => {});
        controller.abort();
      });
    });

    expect(spanNames(await transactionOf(traceId))).toContain('Auth.authenticate');
  });

  test('exports a span that is still running when the request aborts', async () => {
    const controller = new AbortController();

    const traceId = await inRequest(async () => {
      await withRequestSpans(controller.signal, async () => {
        await withSpan('Auth.authenticate', async () => {});

        // Never settles: the handler does not observe the abort signal.
        const hung = withSpan('SubgraphRepository.update', () => new Promise(() => {}));
        expect(hung).toBeInstanceOf(Promise);

        controller.abort();
      });
    });

    expect(spanNames(await transactionOf(traceId))).toEqual(['Auth.authenticate', 'SubgraphRepository.update']);
  });

  test('marks force-ended spans as deadline_exceeded so they are distinguishable', async () => {
    const controller = new AbortController();

    const traceId = await inRequest(async () => {
      await withRequestSpans(controller.signal, async () => {
        const hung = withSpan('SubgraphRepository.update', () => new Promise(() => {}));
        expect(hung).toBeInstanceOf(Promise);

        await new Promise((resolve) => setImmediate(resolve));
        controller.abort();
      });
    });

    const tx = await transactionOf(traceId);
    const forced = tx?.spans?.find((s) => s.description === 'SubgraphRepository.update');
    expect(forced?.status).toBe('deadline_exceeded');
  });

  test('reports the whole nested chain of spans open at the abort, not just the outermost', async () => {
    const controller = new AbortController();

    const traceId = await inRequest(async () => {
      await withRequestSpans(controller.signal, async () => {
        const hung = withSpan('SubgraphRepository.update', async () => {
          await withSpan('FederatedGraphRepository.compose', async () => {
            await withSpan('ComposeGraphsPool.composeGraphsInWorker', () => new Promise(() => {}));
          });
        });
        expect(hung).toBeInstanceOf(Promise);

        // Let the nested spans open before the deadline fires.
        await new Promise((resolve) => setImmediate(resolve));
        controller.abort();
      });
    });

    expect(spanNames(await transactionOf(traceId))).toEqual([
      'ComposeGraphsPool.composeGraphsInWorker',
      'FederatedGraphRepository.compose',
      'SubgraphRepository.update',
    ]);
  });

  test('reports spans opened by auto-instrumentation, not only those from withSpan', async () => {
    const controller = new AbortController();

    const traceId = await inRequest(async () => {
      await withRequestSpans(controller.signal, async () => {
        // As an instrumentation would create it: straight on the tracer.
        Sentry.startInactiveSpan({ name: 'pg.query' });
        await new Promise((resolve) => setImmediate(resolve));
        controller.abort();
      });
    });

    expect(spanNames(await transactionOf(traceId))).toContain('pg.query');
  });

  test('ends spans opened under a signal that was already aborted on entry', async () => {
    const controller = new AbortController();
    controller.abort();

    const traceId = await inRequest(async () => {
      await withRequestSpans(controller.signal, async () => {
        const hung = withSpan('A.work', () => new Promise(() => {}));
        expect(hung).toBeInstanceOf(Promise);
        await new Promise((resolve) => setImmediate(resolve));
      });
    });

    expect(spanNames(await transactionOf(traceId))).toContain('A.work');
  });
});

describe('requests sharing one distributed trace', () => {
  test('aborting one request does not end spans belonging to another', async () => {
    // Two requests arriving under the same incoming trace, as a browser pageload trace
    // or an upstream service would produce.
    const incoming = 'a1b2c3d4e5f60718293a4b5c6d7e8f90';
    const header = `${incoming}-1111111111111111-1`;

    const aborted = new AbortController();
    // Hand control between the requests explicitly, so the abort always lands while B.work
    // is open. Left to event-loop ordering, a flip would let B read its span before the
    // abort and the assertions would hold for the wrong reason.
    const bWorkStarted = deferred<Sentry.Span>();
    const bWorkMayFinish = deferred();
    let victim: ReturnType<typeof Sentry.spanToJSON> | undefined;

    await Promise.all([
      Sentry.continueTrace({ sentryTrace: header, baggage: undefined }, () =>
        Sentry.startSpanManual({ name: 'http.server A' }, async (rootA) => {
          await withRequestSpans(aborted.signal, async () => {
            const hung = withSpan('A.work', () => new Promise(() => {}));
            expect(hung).toBeInstanceOf(Promise);

            await bWorkStarted.promise;
            // Dispatches synchronously, so B's span is force-ended here or never.
            aborted.abort();
            bWorkMayFinish.resolve();
          });
          rootA.end();
        }),
      ),
      Sentry.continueTrace({ sentryTrace: header, baggage: undefined }, () =>
        Sentry.startSpanManual({ name: 'http.server B' }, async (rootB) => {
          await withRequestSpans(new AbortController().signal, async () => {
            await Sentry.startSpan({ name: 'B.work' }, async (span) => {
              bWorkStarted.resolve(span);
              await bWorkMayFinish.promise;
              victim = Sentry.spanToJSON(span);
            });
          });
          rootB.end();
        }),
      ),
    ]);

    // Untouched by A's abort: still running, unstatused, unstamped.
    expect(victim?.timestamp).toBe(undefined);
    expect(victim?.status).toBe(undefined);
    expect(victim?.data).toEqual({});
  });
});
