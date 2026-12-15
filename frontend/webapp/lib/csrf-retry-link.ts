import { from, switchMap, throwError } from 'rxjs';
import { ServerError } from '@apollo/client/errors';
import { ErrorLink } from '@apollo/client/link/error';
import { CSRF_HEADER, getCurrentCSRFToken, refreshCSRFToken } from '@/hooks';

// Codes the server's CSRF middleware answers with (frontend/middlewares/csrf.go).
const CSRF_ERROR_CODES = new Set(['CSRF_TOKEN_MISSING', 'CSRF_TOKEN_INVALID', 'CSRF_TOKEN_EXPIRED']);

const isCSRFError = (error: unknown): boolean => {
  if (!ServerError.is(error)) return false;
  try {
    return CSRF_ERROR_CODES.has(JSON.parse(error.bodyText)?.code);
  } catch {
    return false;
  }
};

/**
 * Retries a GraphQL call once, with a new token, when the server rejects its
 * CSRF token. The server keeps tokens in memory, so after the UI pod restarts
 * an open tab's token is unknown, and tokens expire after 24 hours.
 *
 * If another call has already replaced the token this one sent, it retries
 * with that token; otherwise it fetches one, shared by all calls failing at
 * the same time. `ErrorLink` hands a retry's result straight to the caller
 * without calling this handler again, so a call is never retried twice.
 */
export const csrfRetryLink = new ErrorLink(({ error, operation, forward }) => {
  if (!isCSRFError(error)) return;

  const sentToken = (operation.getContext().headers as Record<string, string> | undefined)?.[CSRF_HEADER];
  const currentToken = getCurrentCSRFToken();
  const nextToken = currentToken && currentToken !== sentToken ? Promise.resolve(currentToken) : refreshCSRFToken().then(({ token }) => token);

  return from(nextToken).pipe(switchMap((token) => (token ? forward(operation) : throwError(() => error))));
});
