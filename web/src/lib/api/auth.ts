import { api } from './client.js';
import type { PasskeyChallenge, TotpStatus } from './security.js';

export type Role = 'admin' | 'operator' | 'viewer';
export type User = { id: number; username: string; must_change: boolean; totp_enabled: boolean; passkey_count?: number; role?: Role; disabled?: boolean };
export type LoginResult = { mfa_required?: boolean; mfa_token?: string; mfa_methods?: string[] };
export type TotpSetup = { secret: string; uri: string };

export const me = (f: typeof fetch = fetch) => api<User>('GET', 'auth/me', undefined, f);

export const login = (body: { username: string; password: string }, f: typeof fetch = fetch) =>
	api<LoginResult>('POST', 'auth/login', body, f);

export const login2fa = (body: { mfa_token: string; code?: string; recovery_code?: string }, f: typeof fetch = fetch) =>
	api<void>('POST', 'auth/login/2fa', body, f);

export const beginPasskeyLogin = (body: { mfa_token: string }, f: typeof fetch = fetch) =>
	api<PasskeyChallenge>('POST', 'auth/login/passkey/begin', body, f);

export const finishPasskeyLogin = (
	body: { mfa_token: string; challenge_token: string; credential: unknown },
	f: typeof fetch = fetch
) => api<User>('POST', 'auth/login/passkey/finish', body, f);

export const logout = (f: typeof fetch = fetch) => api<void>('POST', 'auth/logout', undefined, f);

export const changePassword = (body: { current: string; new: string }, f: typeof fetch = fetch) =>
	api<void>('POST', 'auth/password', body, f);

export const changeUsername = (body: { username: string; current: string }, f: typeof fetch = fetch) =>
	api<void>('POST', 'auth/username', body, f);

export const totpStatus = (f: typeof fetch = fetch) => api<TotpStatus>('GET', 'auth/2fa', undefined, f);

export const setup2fa = (f: typeof fetch = fetch) => api<TotpSetup>('POST', 'auth/2fa/setup', undefined, f);

export const enable2fa = (body: { code: string }, f: typeof fetch = fetch) =>
	api<{ recovery_codes: string[] }>('POST', 'auth/2fa/enable', body, f);

export const disable2fa = (body: { password: string; code: string }, f: typeof fetch = fetch) =>
	api<void>('POST', 'auth/2fa/disable', body, f);

export const regenerateRecoveryCodes = (body: { code: string }, f: typeof fetch = fetch) =>
	api<{ recovery_codes: string[] }>('POST', 'auth/2fa/recovery/regenerate', body, f);
