// Helpers for sending the browser to the identity provider without a click.
//
// With SSO, the sign-in page goes straight to the identity provider: there is
// nothing to fill in on Wirety's side. When the provider's own session is still
// alive (e.g. after Wirety's session expired), the round trip needs no
// interaction either, so the dashboard keeps running (and keeps showing
// captive-portal alerts) instead of stopping on the sign-in page.

const RETURN_PATH_KEY = 'auth_return_to';
const AUTO_REAUTH_AT_KEY = 'auth_auto_reauth_at';
const MANUAL_SIGN_IN_KEY = 'auth_manual_sign_in';

// At most one automatic attempt per window: if the user comes back without
// signing in (back button, provider error), the sign-in page shows instead of
// looping through redirects.
const AUTO_REAUTH_WINDOW_MS = 60_000;

/** Remembers the current page so the sign-in flow can bring the user back to it. */
export function rememberReturnPath(): void {
  const path = window.location.pathname + window.location.search + window.location.hash;
  if (path !== '/' && !path.startsWith('/login') && !path.startsWith('/?')) {
    sessionStorage.setItem(RETURN_PATH_KEY, path);
  }
}

/** Returns (and forgets) the page to go back to after signing in, if any. */
export function takeReturnPath(): string | null {
  const path = sessionStorage.getItem(RETURN_PATH_KEY);
  sessionStorage.removeItem(RETURN_PATH_KEY);
  // Only same-origin absolute paths.
  return path && path.startsWith('/') && !path.startsWith('//') ? path : null;
}

/** Reports whether an automatic re-authentication may run now, and records it. */
export function claimAutoReauth(): boolean {
  const last = Number(sessionStorage.getItem(AUTO_REAUTH_AT_KEY) || 0);
  if (Date.now() - last < AUTO_REAUTH_WINDOW_MS) {
    return false;
  }
  sessionStorage.setItem(AUTO_REAUTH_AT_KEY, String(Date.now()));
  return true;
}

/**
 * Keeps the sign-in page from going to the identity provider on its own until
 * the user is signed in again: after signing out (the provider would sign the
 * user straight back in) or after a failed sign-in (it would fail again).
 */
export function requireManualSignIn(): void {
  sessionStorage.setItem(MANUAL_SIGN_IN_KEY, '1');
}

export function manualSignInRequired(): boolean {
  return sessionStorage.getItem(MANUAL_SIGN_IN_KEY) === '1';
}

/** The user is signed in: the next time the session ends, sign in again on its own. */
export function allowAutomaticSignIn(): void {
  sessionStorage.removeItem(MANUAL_SIGN_IN_KEY);
}
