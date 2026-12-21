import * as Sentry from '@sentry/node';

// eslint-disable-next-line @typescript-eslint/ban-types
function wrapMethod(className: string, key: string, original: Function) {
  return function (this: any, ...args: any[]) {
    return Sentry.startSpan({ name: `${className}.${key}` }, () => original.apply(this, args));
  };
}

/**
 * Class decorator that wraps all prototype methods with Sentry spans.
 * Every method call creates a child span named "ClassName.methodName"
 * under the active transaction.
 *
 * When Sentry is disabled, startSpan is a no-op passthrough.
 */
export function traced<T extends new (...args: any[]) => any>(target: T): T {
  const className = target.name;
  const proto = target.prototype;

  for (const key of Object.getOwnPropertyNames(proto)) {
    if (key === 'constructor') {
      continue;
    }
    const descriptor = Object.getOwnPropertyDescriptor(proto, key);
    if (!descriptor || typeof descriptor.value !== 'function') {
      continue;
    }
    Object.defineProperty(proto, key, {
      ...descriptor,
      value: wrapMethod(className, key, descriptor.value),
    });
  }

  return target;
}

/**
 * Wraps a function call with a Sentry span.
 * Use for ad-hoc tracing of service calls, auth, etc.
 */
export function withSpan<T>(name: string, fn: () => Promise<T> | T): Promise<T> | T {
  return Sentry.startSpan({ name }, fn);
}

/**
 * Sentry needs the full chain of ended ancestors to export a child span. On abort,
 * close unfinished spans under this request's local root, including Fastify's
 * instrumentation spans. The underlying work can continue after its span ends.
 */
export async function withRequestSpans<T>(signal: AbortSignal | undefined, fn: () => Promise<T>): Promise<T> {
  const active = Sentry.getActiveSpan();
  const root = active && Sentry.getRootSpan(active);
  if (!signal || !root?.isRecording()) {
    return fn();
  }

  const endOpenSpans = () => {
    // HTTP instrumentation owns the root and can end it just before Connect
    // signals a disconnect. Its children are still available at that point.
    for (const span of Sentry.getSpanDescendants(root).reverse()) {
      if (span === root || !span.isRecording()) {
        continue;
      }
      span.setStatus({ code: 2, message: 'deadline_exceeded' });
      span.setAttribute('cosmo.span.ended_by', 'request_aborted');
      span.end();
    }
  };

  const abortedOnEntry = signal.aborted;
  if (!abortedOnEntry) {
    signal.addEventListener('abort', endOpenSpans, { once: true });
  }

  try {
    const result = fn();
    // An already-aborted signal never fires again, and the handler may never settle.
    if (abortedOnEntry) {
      endOpenSpans();
    }
    return await result;
  } finally {
    signal.removeEventListener('abort', endOpenSpans);
    // The handler may have started more work after the abort.
    if (signal.aborted) {
      endOpenSpans();
    }
  }
}
