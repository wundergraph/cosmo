import { setTimeout as sleep } from 'node:timers/promises';
import { Code, ConnectError, type Interceptor } from '@connectrpc/connect';
import pc from 'picocolors';

export const defaultMaxRetries = 3;
const defaultBaseDelayMs = 1000;

export interface RetryOptions {
  // Number of retries after the first attempt. 0 disables retries.
  maxRetries: number;
  // Delay before the first retry. It doubles with every further retry.
  baseDelayMs?: number;
}

/**
 * Reads the number of retries from an environment variable value.
 * Falls back to the default when the value is missing or is not a non-negative integer.
 */
export const parseMaxRetries = (value: string | undefined): number => {
  if (value === undefined || value.trim() === '') {
    return defaultMaxRetries;
  }
  const maxRetries = Number(value);
  return Number.isInteger(maxRetries) && maxRetries >= 0 ? maxRetries : defaultMaxRetries;
};

/**
 * Retries unary calls that fail with Code.Unavailable, with exponential backoff.
 *
 * Connect reports Code.Unavailable when the server can't be reached (ECONNREFUSED, ETIMEDOUT,
 * ENOTFOUND, EAI_AGAIN) or when a gateway in front of it answers with HTTP 429, 502, 503 or 504.
 *
 * All attempts and delays share the deadline of the call, so retries never extend its timeout.
 */
export const createRetryInterceptor = ({ maxRetries, baseDelayMs = defaultBaseDelayMs }: RetryOptions): Interceptor => {
  return (next) => async (req) => {
    // The messages of a streaming request can only be consumed once.
    if (req.stream) {
      return next(req);
    }

    for (let retry = 0; ; retry++) {
      try {
        return await next(req);
      } catch (err) {
        const isUnavailable = err instanceof ConnectError && err.code === Code.Unavailable;
        if (!isUnavailable || retry >= maxRetries || req.signal.aborted) {
          throw err;
        }

        const delayMs = baseDelayMs * 2 ** retry;
        // stderr keeps the output of --json commands machine-readable.
        console.error(
          pc.yellow(
            `Request to the control plane failed (${err.rawMessage}). Retrying in ${delayMs / 1000}s (retry ${retry + 1} of ${maxRetries}).`,
          ),
        );
        await sleep(delayMs, undefined, { signal: req.signal });
      }
    }
  };
};
