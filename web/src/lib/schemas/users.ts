import { z } from 'zod';

// Mirrors createUserReq and resetPasswordReq in internal/panel/server/users.go.
export const PANEL_PASSWORD_MIN = 12;
export const PANEL_PASSWORD_MAX = 256;

const password = (generate: boolean, value: string, ctx: z.RefinementCtx) => {
	if (generate) return;
	if (value.length < PANEL_PASSWORD_MIN) ctx.addIssue({ code: 'custom', path: ['password'], message: `must be at least ${PANEL_PASSWORD_MIN} characters` });
	else if (value.length > PANEL_PASSWORD_MAX) ctx.addIssue({ code: 'custom', path: ['password'], message: `must be ${PANEL_PASSWORD_MAX} characters or fewer` });
};

export const createPanelUserSchema = z
	.object({
		username: z
			.string()
			.trim()
			.min(2, 'must be at least 2 characters')
			.max(64, 'must be 64 characters or fewer')
			.regex(/^[a-zA-Z0-9._-]+$/, 'use letters, digits, ., _, or -'),
		role: z.enum(['admin', 'operator', 'viewer']),
		generate: z.boolean(),
		password: z.string()
	})
	.superRefine((v, ctx) => password(v.generate, v.password, ctx));

export const resetPanelPasswordSchema = z
	.object({ generate: z.boolean(), password: z.string() })
	.superRefine((v, ctx) => password(v.generate, v.password, ctx));
