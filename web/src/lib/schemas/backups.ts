import { z } from 'zod';
import type { BackupRules, CronRules } from '#lib/api/rules.js';
import { validSchedule } from './cron.js';

const noControl = (s: string) => !/[\u0000-\u001f\u007f-\u009f]/.test(s);

export function passphraseSchema(r: BackupRules) {
	const { min, max } = r.passphrase;
	return z
		.string()
		.refine(
			(p) => p === '' || (new TextEncoder().encode(p).length >= min && new TextEncoder().encode(p).length <= max && noControl(p)),
			`must be ${min}-${max} characters without control characters`
		);
}

export function jobSchema(b: BackupRules, c: CronRules) {
	return z
		.object({
			site_id: z.number().int().min(1, 'choose a site'),
			schedule: z
				.string()
				.refine((s) => validSchedule(s, c), 'must be five numeric cron fields or @hourly, @daily, @weekly, @monthly, @yearly'),
			keep_last: z.number().int('must be a whole number').min(b.keep_last.min).max(b.keep_last.max, `must be at most ${b.keep_last.max}`),
			keep_days: z.number().int('must be a whole number').min(b.keep_days.min).max(b.keep_days.max, `must be at most ${b.keep_days.max}`),
			databases: z.array(z.string()).max(b.max_databases),
			encrypted: z.boolean(),
			passphrase: passphraseSchema(b),
			target_id: z.number().int().min(1).nullable(),
			keep_local: z.boolean(),
			enabled: z.boolean()
		})
		.superRefine((v, ctx) => {
			if (v.target_id !== null && !v.encrypted)
				ctx.addIssue({ code: 'custom', path: ['encrypted'], message: 'is required when archives go to a remote target' });
			if (v.keep_last === 0 && v.keep_days === 0)
				ctx.addIssue({ code: 'custom', path: ['keep_last'], message: 'set keep last or keep days so old archives are pruned' });
		});
}

export function restoreSchema(b: BackupRules) {
	return z
		.object({ files: z.boolean(), db: z.boolean(), passphrase: passphraseSchema(b) })
		.refine((v) => v.files || v.db, { path: ['files'], message: 'choose files, the database or both' });
}

const dotSeg = (p: string) => p.split('/').some((s) => s === '.' || s === '..');

/** One flat form for both target types; targetBody() shapes the API request. */
export function targetSchema(b: BackupRules) {
	const endpointRe = new RegExp(b.target.endpoint);
	const hostRe = new RegExp(b.target.host);
	const bucketRe = new RegExp(b.target.bucket);
	const regionRe = new RegExp(b.target.region);
	const prefixRe = new RegExp(b.target.prefix);
	const userRe = new RegExp(b.target.user);
	const fingerRe = new RegExp(b.target.finger);
	const dirSegRe = new RegExp(b.target.dir_seg);
	const validDir = (d: string) =>
		d.length > 0 && d.length <= 255 && d.replace(/^\//, '').split('/').every((s) => dirSegRe.test(s) && s !== '.' && s !== '..');

	return z
		.object({
			name: z.string().trim().min(1, 'is required').max(64, 'must be at most 64 characters'),
			type: z.enum(['s3', 'sftp']),
			// s3
			endpoint: z.string(),
			region: z.string(),
			bucket: z.string(),
			prefix: z.string(),
			access_key: z.string().max(b.max_cred_len),
			secret_key: z.string().max(b.max_cred_len),
			path_style: z.boolean(),
			insecure: z.boolean(),
			// sftp
			host: z.string(),
			port: z.number().int('must be a whole number').min(1).max(65535, 'must be 1-65535'),
			user: z.string(),
			auth: z.enum(['password', 'key']),
			password: z.string().max(b.max_cred_len),
			private_key: z.string().max(b.max_private_key),
			dir: z.string(),
			host_key: z.string()
		})
		.superRefine((v, ctx) => {
			const bad = (path: string, message: string) => ctx.addIssue({ code: 'custom', path: [path], message });
			if (v.type === 's3') {
				if (!endpointRe.test(v.endpoint)) bad('endpoint', 'must be host or host:port, without scheme, path or credentials');
				if (v.region && !regionRe.test(v.region)) bad('region', 'is not a valid region name');
				if (!bucketRe.test(v.bucket) || v.bucket.includes('..')) bad('bucket', 'is not a valid bucket name');
				if (v.prefix && (!prefixRe.test(v.prefix) || dotSeg(v.prefix))) bad('prefix', 'must be plain path segments (letters, digits, . _ -)');
				if (!v.access_key) bad('access_key', 'is required');
			} else {
				if (!hostRe.test(v.host)) bad('host', 'must be a host name or IPv4 address');
				if (!userRe.test(v.user)) bad('user', 'is not a valid user name');
				if (!validDir(v.dir)) bad('dir', 'must be a plain path without dot segments');
				if (v.auth === 'key' && v.private_key && !v.private_key.trim().startsWith(b.pem_key_start))
					bad('private_key', 'must be a PEM private key');
				if (!fingerRe.test(v.host_key)) bad('host_key', 'is not pinned: test the connection and trust the fingerprint');
			}
		});
}

export type TargetForm = z.infer<ReturnType<typeof targetSchema>>;

export function targetBody(v: TargetForm) {
	if (v.type === 's3')
		return {
			name: v.name,
			type: v.type,
			config: { endpoint: v.endpoint, region: v.region, bucket: v.bucket, prefix: v.prefix, access_key: v.access_key, path_style: v.path_style, insecure: v.insecure },
			secrets: { secret_key: v.secret_key }
		};
	return {
		name: v.name,
		type: v.type,
		config: { host: v.host, port: v.port, user: v.user, dir: v.dir, host_key: v.host_key },
		secrets: v.auth === 'password' ? { password: v.password } : { private_key: v.private_key }
	};
}
