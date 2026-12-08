import { beginPasskeyLogin, finishPasskeyLogin, type User } from '#lib/api/auth.js';
import { ApiError } from '#lib/api/client.js';
import { beginPasskeyRegister, finishPasskeyRegister, type Passkey } from '#lib/api/security.js';

/** Returns true when the browser supports WebAuthn (PublicKeyCredential). */
export function isWebAuthnSupported(): boolean {
	return (
		typeof window !== 'undefined' &&
		window.isSecureContext &&
		typeof window.PublicKeyCredential !== 'undefined' &&
		typeof navigator?.credentials?.create === 'function' &&
		typeof navigator?.credentials?.get === 'function'
	);
}

function base64urlToBuffer(b64u: string): ArrayBuffer {
	const pad = '='.repeat((4 - (b64u.length % 4)) % 4);
	const b64 = (b64u + pad).replace(/-/g, '+').replace(/_/g, '/');
	const bin = atob(b64);
	const bytes = new Uint8Array(bin.length);
	for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
	return bytes.buffer;
}

function bufferToBase64url(buf: ArrayBuffer): string {
	const bytes = new Uint8Array(buf);
	let bin = '';
	for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
	return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

function normalizePasskeyError(err: unknown, action: 'sign-in' | 'registration'): Error {
	if (err instanceof ApiError) return err;
	if (err instanceof Error) {
		if (err.name === 'NotAllowedError') {
			return new Error(`Passkey ${action} was cancelled or timed out.`);
		}
		return err;
	}
	return new Error(`Passkey ${action} failed.`);
}

async function createPasskeyCredential(options: any): Promise<unknown> {
	const pk = options?.publicKey ?? options;
	const publicKey: PublicKeyCredentialCreationOptions = {
		...pk,
		challenge: base64urlToBuffer(pk.challenge),
		user: {
			...pk.user,
			id: base64urlToBuffer(pk.user.id)
		},
		excludeCredentials: pk.excludeCredentials?.map((c: any) => ({
			...c,
			id: base64urlToBuffer(c.id)
		}))
	};

	const cred = (await navigator.credentials.create({ publicKey })) as PublicKeyCredential | null;
	if (!cred) throw new Error('Passkey registration was cancelled.');

	const res = cred.response as AuthenticatorAttestationResponse;
	return {
		id: cred.id,
		rawId: bufferToBase64url(cred.rawId),
		type: cred.type,
		authenticatorAttachment: cred.authenticatorAttachment ?? undefined,
		response: {
			attestationObject: bufferToBase64url(res.attestationObject),
			clientDataJSON: bufferToBase64url(res.clientDataJSON),
			transports: typeof res.getTransports === 'function' ? res.getTransports() : undefined
		}
	};
}

async function getPasskeyAssertion(options: any): Promise<unknown> {
	const pk = options?.publicKey ?? options;
	const publicKey: PublicKeyCredentialRequestOptions = {
		...pk,
		challenge: base64urlToBuffer(pk.challenge),
		allowCredentials: pk.allowCredentials?.map((c: any) => ({
			...c,
			id: base64urlToBuffer(c.id)
		}))
	};

	const cred = (await navigator.credentials.get({ publicKey })) as PublicKeyCredential | null;
	if (!cred) throw new Error('Passkey sign-in was cancelled.');

	const res = cred.response as AuthenticatorAssertionResponse;
	return {
		id: cred.id,
		rawId: bufferToBase64url(cred.rawId),
		type: cred.type,
		authenticatorAttachment: cred.authenticatorAttachment ?? undefined,
		response: {
			authenticatorData: bufferToBase64url(res.authenticatorData),
			clientDataJSON: bufferToBase64url(res.clientDataJSON),
			signature: bufferToBase64url(res.signature),
			userHandle: res.userHandle ? bufferToBase64url(res.userHandle) : null
		}
	};
}

/** Runs the full passkey MFA sign-in ceremony (`begin -> credentials.get -> finish`). */
export async function authenticateWithPasskey(mfaToken: string, f: typeof fetch = fetch): Promise<User> {
	try {
		const { options, challenge_token } = await beginPasskeyLogin({ mfa_token: mfaToken }, f);
		const credential = await getPasskeyAssertion(options);
		return await finishPasskeyLogin({ mfa_token: mfaToken, challenge_token, credential }, f);
	} catch (err) {
		throw normalizePasskeyError(err, 'sign-in');
	}
}

/** Runs the full passkey registration ceremony (`begin -> credentials.create -> finish`). */
export async function registerPasskey(name: string, f: typeof fetch = fetch): Promise<Passkey> {
	try {
		const { options, challenge_token } = await beginPasskeyRegister(f);
		const credential = await createPasskeyCredential(options);
		return await finishPasskeyRegister({ challenge_token, name: name.trim() || 'Passkey', credential }, f);
	} catch (err) {
		throw normalizePasskeyError(err, 'registration');
	}
}
