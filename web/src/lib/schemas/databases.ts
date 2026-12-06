import { z } from 'zod';

// Mirrors internal/helper/db.go (identRe, passRe, reserved names) and the dbUserReq tags in internal/server/databases.go.
const identRe = /^[a-z][a-z0-9_]{0,31}$/;
const passRe = /^[A-Za-z0-9!#$%&()*+,./:;<=>?@[\]^_{|}~-]{8,128}$/;

export const PASSWORD_RULE =
	'Printable ASCII without spaces, quotes (\' "), backticks or backslashes.';

type Rules = { reserved_names: string[]; reserved_db_prefix: string };

const nameMsg = 'use 1-32 lowercase letters, digits or _, starting with a letter';

export function dbNameSchema(r: Rules) {
	return z
		.string()
		.min(1, 'required')
		.regex(identRe, nameMsg)
		.refine((n) => !r.reserved_names.includes(n), 'this name is reserved')
		.refine((n) => !n.startsWith(r.reserved_db_prefix), `names starting with ${r.reserved_db_prefix} are reserved`);
}

export function dbUserNameSchema(r: Rules) {
	return z
		.string()
		.min(1, 'required')
		.regex(identRe, nameMsg)
		.refine((n) => !r.reserved_names.includes(n), 'this name is reserved');
}

export function passwordSchema(min: number, max: number) {
	return z
		.string()
		.refine((p) => passRe.test(p), `must be ${min}-${max} printable ASCII characters without spaces, quotes, backticks or backslashes`);
}

export function createDbSchema(r: Rules) {
	return z
		.object({ name: dbNameSchema(r), charset: z.string(), collation: z.string() });
}

type Pw = { min: number; max: number };

/** Password is required unless "generate" is on. The check runs on the flat form fields. */
function checkPassword(v: { generate: boolean; password: string }, ctx: z.RefinementCtx, pw: Pw) {
	if (v.generate) return;
	if (v.password === '') ctx.addIssue({ code: 'custom', path: ['password'], message: 'required, or generate one' });
	else if (!passwordSchema(pw.min, pw.max).safeParse(v.password).success)
		ctx.addIssue({
			code: 'custom',
			path: ['password'],
			message: `must be ${pw.min}-${pw.max} printable ASCII characters without spaces, quotes, backticks or backslashes`
		});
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
