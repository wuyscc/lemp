import { z } from 'zod';

// Mirrors codeReq, disable2faReq, createTokenReq and login2faReq in internal/panel/server.
export const totpCode = z.string().regex(/^\s*\d{3}\s?\d{3}\s*$/, 'enter the 6-digit code');

export const enableSchema = z.object({ code: totpCode });
export const regenSchema = z.object({ code: totpCode });

// A TOTP code or a recovery code.
export const disableSchema = z.object({
	password: z.string().min(1, 'required').max(256),
	code: z.string().min(1, 'required').max(64)
});

export const mfaSchema = z.object({ code: z.string().min(1, 'required').max(64) });

export const tokenSchema = z.object({
	name: z.string().min(1, 'required').max(64),
	scope: z.enum(['read', 'write']),
	expires_in_days: z.number().int().min(0).max(365)
});
