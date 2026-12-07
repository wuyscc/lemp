import { z } from 'zod';
import type { DbServer } from '#lib/api/databases.js';

// The rules (name and password patterns, reserved names, presets, privilege order) come from
// GET /db-server, which serves internal/core/stack/db/names.go; nothing is copied here.

export const PASSWORD_RULE =
	'Printable ASCII without spaces, quotes (\' "), backticks or backslashes.';

/** The slice of the /db-server payload the schemas need. */
type Rules = Pick<DbServer, 'reserved_names' | 'reserved_db_prefix' | 'name_pattern'>;
type Pw = Pick<DbServer, 'password' | 'password_pattern'>;

const nameMsg = 'use 1-32 lowercase letters, digits or _, starting with a letter';

export function dbNameSchema(r: Rules) {
	return z
		.string()
		.min(1, 'required')
		.regex(new RegExp(r.name_pattern), nameMsg)
		.refine((n) => !r.reserved_names.includes(n), 'this name is reserved')
		.refine((n) => !n.startsWith(r.reserved_db_prefix), `names starting with ${r.reserved_db_prefix} are reserved`);
}

export function dbUserNameSchema(r: Rules) {
	return z
		.string()
		.min(1, 'required')
		.regex(new RegExp(r.name_pattern), nameMsg)
		.refine((n) => !r.reserved_names.includes(n), 'this name is reserved');
}

const pwMessage = (pw: Pw) => `must be ${pw.password.min}-${pw.password.max} printable ASCII characters without spaces, quotes, backticks or backslashes`;

export function passwordSchema(pw: Pw) {
	const re = new RegExp(pw.password_pattern);
	return z.string().refine((p) => re.test(p), pwMessage(pw));
}

export function createDbSchema(r: Rules) {
	return z
		.object({ name: dbNameSchema(r), charset: z.string(), collation: z.string() });
}

/** Password is required unless "generate" is on. The check runs on the flat form fields. */
function checkPassword(v: { generate: boolean; password: string }, ctx: z.RefinementCtx, pw: Pw) {
	if (v.generate) return;
	if (v.password === '') ctx.addIssue({ code: 'custom', path: ['password'], message: 'required, or generate one' });
	else if (!passwordSchema(pw).safeParse(v.password).success)
		ctx.addIssue({ code: 'custom', path: ['password'], message: pwMessage(pw) });
}

export function createUserSchema(r: Rules, pw: Pw) {
	return z
		.object({ name: dbUserNameSchema(r), host: z.string(), generate: z.boolean(), password: z.string() })
		.superRefine((v, ctx) => checkPassword(v, ctx, pw));
}

export function setPasswordSchema(pw: Pw) {
	return z
		.object({ generate: z.boolean(), password: z.string() })
		.superRefine((v, ctx) => checkPassword(v, ctx, pw));
}

/** A grant: a preset, or a comma separated list from the server's privilege allowlist. */
export function grantPrivilegesSchema(presets: string[], list: string[]) {
	return z.string().refine((v) => {
		if (presets.includes(v)) return true;
		const parts = v.split(',').map((x) => x.trim().toUpperCase());
		return parts.length > 0 && parts.every((x) => list.includes(x));
	}, 'must be a preset or a list of allowed privileges');
}

/** Body of POST /db-server/adopt. Reserved and system names are refused by the server as well. */
export function adoptSchema(r: Rules) {
	return z.discriminatedUnion('type', [
		z.object({ type: z.literal('database'), name: dbNameSchema(r) }),
		z.object({ type: z.literal('user'), name: dbUserNameSchema(r), host: z.string() })
	]);
}
