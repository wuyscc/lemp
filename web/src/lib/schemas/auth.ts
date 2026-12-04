import { z } from 'zod';

// Mirrors loginReq in internal/server/auth.go.
export const loginSchema = z.object({
	username: z.string().min(1, 'required').max(64),
	password: z.string().min(1, 'required').max(256)
});

// Mirrors passwordReq in internal/server/auth.go (new: min=12) plus a client-only confirmation.
export const passwordSchema = z
	.object({
		current: z.string().min(1, 'required').max(256),
		new: z.string().min(12, 'must be at least 12 characters').max(256),
		confirm: z.string()
	})
	.refine((v) => v.new === v.confirm, { path: ['confirm'], message: 'does not match' });
