import { z } from 'zod';
import type { SiteRules } from '#lib/api/rules.js';

// Mirrors channelReq/channelConfig in internal/server/notify.go and MonitorSettings in monitor.go.
const hostRe = /^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$/;
const chatRe = /^(-?[0-9]{1,20}|@[A-Za-z0-9_]{5,32})$/;
const tokenRe = /^[0-9]{3,15}:[A-Za-z0-9_-]{20,64}$/;

export function webhookUrlOk(raw: string, allowInsecure: boolean): boolean {
	let u: URL;
	try {
		u = new URL(raw);
	} catch {
		return false;
	}
	if (u.username || u.password) return false;
	if (u.protocol === 'https:') return true;
	return u.protocol === 'http:' && allowInsecure && ['localhost', '127.0.0.1', '[::1]'].includes(u.hostname);
}

/** One flat form for all three types; channelBody() shapes the API request. */
export function channelSchema(siteRules: SiteRules) {
	const emailRe = new RegExp(`^[A-Za-z0-9._%+-]{1,64}@${siteRules.domain_pattern}$`);
	return z
		.object({
			name: z.string().trim().min(1, 'is required').max(64, 'must be at most 64 characters'),
			type: z.enum(['email', 'telegram', 'webhook']),
			enabled: z.boolean(),
			// email
			host: z.string(),
			port: z.number('must be a number').int('must be a whole number').min(1, 'must be 1-65535').max(65535, 'must be 1-65535'),
			security: z.enum(['starttls', 'tls']),
			username: z.string().max(128),
			password: z.string().max(256),
			from: z.string(),
			to: z.string(),
			// telegram
			chat_id: z.string(),
			bot_token: z.string().max(128),
			// webhook
			url: z.string().max(2048),
			signing_secret: z.string().max(256),
			allow_insecure: z.boolean()
		})
		.superRefine((v, ctx) => {
			const bad = (path: string, message: string) => ctx.addIssue({ code: 'custom', path: [path], message });
			if (v.type === 'email') {
				if (!hostRe.test(v.host)) bad('host', 'must be a host name or IP address');
				if (!emailRe.test(v.from)) bad('from', 'must be a valid email address');
				if (!emailRe.test(v.to)) bad('to', 'must be a valid email address');
			} else if (v.type === 'telegram') {
				if (!chatRe.test(v.chat_id)) bad('chat_id', 'must be a numeric chat id or @channelname');
				if (v.bot_token && !tokenRe.test(v.bot_token)) bad('bot_token', 'must be a bot token like 123456:ABC...');
			} else if (v.url && !webhookUrlOk(v.url, v.allow_insecure)) {
				bad('url', 'must be an https URL (http only for localhost with "allow insecure")');
			}
		});
}
export type ChannelForm = z.infer<ReturnType<typeof channelSchema>>;

export function channelBody(v: ChannelForm) {
	const base = { name: v.name, type: v.type, enabled: v.enabled };
	if (v.type === 'email')
		return { ...base, config: { host: v.host, port: v.port, security: v.security, username: v.username, from: v.from, to: v.to }, secrets: { password: v.password } };
	if (v.type === 'telegram') return { ...base, config: { chat_id: v.chat_id }, secrets: { bot_token: v.bot_token } };
	return { ...base, config: { allow_insecure: v.allow_insecure }, secrets: { url: v.url, signing_secret: v.signing_secret } };
}

const whole = (min: number, max: number) =>
	z.number('must be a number').int('must be a whole number').min(min, `must be at least ${min}`).max(max, `must be at most ${max}`);

export const settingsSchema = z.object({
	enabled: z.boolean(),
	interval_seconds: whole(30, 3600),
	failures: whole(1, 10),
	disk_percent: whole(50, 99),
	cert_days: whole(1, 60),
	cooldown_minutes: whole(1, 1440)
});

export const monitorPathSchema = z
	.string()
	.refine((p) => p === '' || /^\/[A-Za-z0-9._~%/:@!$&'()*+,;=?-]{0,199}$/.test(p), 'must start with / and use URL path characters only');
