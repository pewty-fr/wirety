import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { ArrowRightEndOnRectangleIcon } from '@heroicons/react/20/solid';
import { XCircleIcon } from '@heroicons/react/24/outline';
import { useAuth } from '../../contexts/AuthContext';
import { claimAutoReauth, manualSignInRequired, rememberReturnPath } from '../../auth/reauth';
import { Alert, Button, Card, PasswordInput, Spinner, TextInput } from '../../components/ui';
import AuthShell, { StatusIcon } from './AuthShell';

export default function LoginPage() {
  const { login, simpleLogin, authConfig, isLoading, oauthError, clearOauthError } = useAuth();
  // Username defaults to "admin" — the bootstrap account configured via AUTH_PASSWORD.
  // In simple-auth mode admins can also create regular users with email + password.
  const [username, setUsername] = useState('admin');
  const [password, setPassword] = useState('');
  const [fieldErrors, setFieldErrors] = useState<{ username?: string; password?: string }>({});
  const [loginError, setLoginError] = useState('');
  const [isSubmitting, setIsSubmitting] = useState(false);
  const passwordRef = useRef<HTMLInputElement>(null);

  const params = new URLSearchParams(window.location.search);
  const sessionExpired = params.get('session_expired') === '1';
  // In the middle of the OAuth callback.
  const hasAuthCode = params.has('code');
  // The identity provider sent the user back without signing them in.
  const providerError = params.has('error');

  // With SSO there is nothing to fill in here: go straight to the identity
  // provider, and back to this page once signed in. When its session is still
  // alive (e.g. Wirety's session expired) the round trip needs no interaction,
  // so the dashboard keeps running (and keeps showing captive-portal alerts).
  // The button stays for when going there on its own would not help: after
  // signing out, after a failed sign-in, or when the user comes back from the
  // provider without signing in.
  const ssoOnly = !!authConfig?.enabled && !authConfig.simple_auth;
  const [redirecting, setRedirecting] = useState(false);
  useEffect(() => {
    if (ssoOnly && !isLoading && !hasAuthCode && !providerError && !oauthError && !manualSignInRequired() && claimAutoReauth()) {
      setRedirecting(true);
      rememberReturnPath();
      login();
    }
  }, [ssoOnly, isLoading, hasAuthCode, providerError, oauthError, login]);

  // Back from the identity provider through the browser's history, the page
  // can be restored as it was left, redirecting: show the sign-in page instead.
  useEffect(() => {
    const onPageShow = (e: PageTransitionEvent) => {
      if (e.persisted) setRedirecting(false);
    };
    window.addEventListener('pageshow', onPageShow);
    return () => window.removeEventListener('pageshow', onPageShow);
  }, []);

  const handleSimpleLogin = async (e: FormEvent) => {
    e.preventDefault();
    if (isSubmitting) return;
    const errors = {
      username: username.trim() ? undefined : 'Enter your username or email.',
      password: password ? undefined : 'Enter your password.',
    };
    setFieldErrors(errors);
    if (errors.username || errors.password) return;
    setLoginError('');
    setIsSubmitting(true);
    const ok = await simpleLogin(username, password);
    if (!ok) {
      setLoginError('Invalid credentials. Please try again.');
      setPassword('');
      passwordRef.current?.focus();
    }
    setIsSubmitting(false);
  };

  // The OAuth callback failed: say why, then back to the sign-in screen.
  if (hasAuthCode && oauthError) {
    return (
      <AuthShell>
        <Card className="space-y-5 p-6 text-center sm:p-8">
          <StatusIcon icon={XCircleIcon} tone="danger" />
          <div className="space-y-1">
            <h1 className="text-lg font-semibold text-ink">Sign-in failed</h1>
            <p className="text-sm text-ink-muted">Your identity provider signed you in, but Wirety could not open a session.</p>
          </div>
          <Alert tone="danger" className="text-left break-words">
            {oauthError}
          </Alert>
          <Button
            className="w-full"
            onClick={() => {
              window.history.replaceState({}, document.title, window.location.pathname);
              clearOauthError();
            }}
          >
            Back to sign-in
          </Button>
        </Card>
      </AuthShell>
    );
  }

  // OAuth callback in progress, session check, or on the way to the identity provider.
  if (isLoading || hasAuthCode || redirecting) {
    return (
      <AuthShell>
        <div role="status" className="flex flex-col items-center gap-3 py-6 text-center">
          <Spinner className="size-6 text-primary-500" />
          <p className="text-sm font-medium text-ink">
            {hasAuthCode
              ? 'Completing sign-in…'
              : redirecting
                ? sessionExpired
                  ? 'Session expired — signing you back in…'
                  : 'Redirecting to your organization’s sign-in…'
                : 'Loading…'}
          </p>
          <p className="text-xs text-ink-muted">Please wait</p>
        </div>
      </AuthShell>
    );
  }

  return (
    <AuthShell footer="WireGuard network management">
      <Card className="p-6 sm:p-8">
        <div className="mb-6 space-y-1">
          <h1 className="text-lg font-semibold tracking-tight text-ink">Sign in</h1>
          <p className="text-sm text-ink-muted">
            {authConfig?.simple_auth ? 'Use your Wirety account.' : 'Use your organization’s account.'}
          </p>
        </div>

        <div className="space-y-4">
          {sessionExpired && (
            <Alert tone="warning">Your session has expired. Please sign in again.</Alert>
          )}
          {oauthError && (
            <Alert tone="danger" title="Sign-in failed" className="break-words">
              {oauthError}
            </Alert>
          )}

          {authConfig?.simple_auth ? (
            <form onSubmit={handleSimpleLogin} noValidate className="space-y-4">
              {loginError && <Alert tone="danger">{loginError}</Alert>}
              <TextInput
                label="Username or email"
                required
                autoComplete="username"
                autoCapitalize="none"
                spellCheck={false}
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                placeholder="admin or your email"
                error={fieldErrors.username}
              />
              <PasswordInput
                ref={passwordRef}
                label="Password"
                required
                autoFocus
                autoComplete="current-password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder="Enter your password"
                error={fieldErrors.password}
              />
              <Button type="submit" className="w-full" loading={isSubmitting}>
                {isSubmitting ? 'Signing in…' : 'Sign in'}
              </Button>
            </form>
          ) : (
            <div className="space-y-3">
              <Button className="w-full" icon={<ArrowRightEndOnRectangleIcon className="size-4" />} onClick={login}>
                Sign in with SSO
              </Button>
              <p className="text-center text-xs text-ink-muted">You will be redirected to your organization’s login page.</p>
            </div>
          )}
        </div>
      </Card>
    </AuthShell>
  );
}
