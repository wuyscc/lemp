import { z } from 'zod';
import { validSchedule } from './cron.js';

// Mirrors jobReq in internal/server/backups.go and helper.ValidBackupPassphrase.
export const MIN_PASSPHRASE = 12;
export const MAX_PASSPHRASE = 128;
const noControl = (s: string) => !/[\u0000-\u001f\u007f-\u009f]/.test(s);

export const passphraseSchema = z
	.string()
	.refine((p) => p === '' || (new TextEncoder().encode(p).length >= MIN_PASSPHRASE && new TextEncoder().encode(p).length <= MAX_PASSPHRASE && noControl(p)),
		`must be ${MIN_PASSPHRASE}-${MAX_PASSPHRASE} characters without control characters`);

export const jobSchema = z
	.object({
		site_id: z.number().int().min(1, 'choose a site'),
		schedule: z.string().refine(validSchedule, 'must be five numeric cron fields or @hourly, @daily, @weekly, @monthly, @yearly'),
		keep_last: z.number().int('must be a whole number').min(0).max(365, 'must be at most 365'),
		keep_days: z.number().int('must be a whole number').min(0).max(3650, 'must be at most 3650'),
		databases: z.array(z.string()).max(20),
		encrypted: z.boolean(),
		passphrase: passphraseSchema,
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

export const restoreSchema = z
	.object({ files: z.boolean(), db: z.boolean(), passphrase: passphraseSchema })
	.refine((v) => v.files || v.db, { path: ['files'], message: 'choose files, the database or both' });

// Mirrors helper.TargetSpec.Check (internal/helper/target.go) and targetReq in internal/server/backup_targets.go.
const endpointRe = /^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?){0,10}(:[0-9]{1,5})?$/;
const hostRe = /^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?){0,10}$/;
const bucketRe = /^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/;
const regionRe = /^[a-z0-9-]{1,32}$/;
const prefixRe = /^[A-Za-z0-9._-]{1,64}(\/[A-Za-z0-9._-]{1,64}){0,7}$/;
const userRe = /^[A-Za-z0-9._-]{1,64}$/;
const fingerRe = /^SHA256:[A-Za-z0-9+/]{43}$/;
const dotSeg = (p: string) => p.split('/').some((s) => s === '.' || s === '..');
const validDir = (d: string) =>
	d.length > 0 && d.length <= 255 && d.replace(/^\//, '').split('/').every((s) => /^[A-Za-z0-9._-]+$/.test(s) && s !== '.' && s !== '..');

/** One flat form for both target types; targetBody() shapes the API request. */
export const targetSchema = z
	.object({
		name: z.string().trim().min(1, 'is required').max(64, 'must be at most 64 characters'),
		type: z.enum(['s3', 'sftp']),
		// s3
		endpoint: z.string(),
		region: z.string(),
		bucket: z.string(),
		prefix: z.string(),
		access_key: z.string().max(256),
		secret_key: z.string().max(256),
		path_style: z.boolean(),
		insecure: z.boolean(),
		// sftp
		host: z.string(),
		port: z.number().int('must be a whole number').min(1).max(65535, 'must be 1-65535'),
		user: z.string(),
		auth: z.enum(['password', 'key']),
		password: z.string().max(256),
		private_key: z.string().max(16384),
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
			if (v.auth === 'key' && v.private_key && !v.private_key.trim().startsWith('-----BEGIN '))
				bad('private_key', 'must be a PEM private key');
			if (!fingerRe.test(v.host_key)) bad('host_key', 'is not pinned: test the connection and trust the fingerprint');
		}
	});

export type TargetForm = z.infer<typeof targetSchema>;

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
