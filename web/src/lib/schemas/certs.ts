import { z } from 'zod';
import type { SiteRules } from '#lib/api/rules.js';
import { domainSchema } from './sites.js';

// Mirrors helper.ValidEmail / MaxCertPEM / MaxKeyPEM and the issueReq/uploadReq tags in internal/server/certs.go.
export const MAX_EMAIL = 254;
export const MAX_CERT_PEM = 32 << 10;
export const MAX_KEY_PEM = 16 << 10;

export function issueSchema(r: SiteRules) {
	const emailRe = new RegExp(`^[A-Za-z0-9._%+-]{1,64}@${r.domain_pattern}$`);
	return z.object({
		domain: domainSchema(r),
		email: z
			.string()
			.min(1, 'required')
			.max(MAX_EMAIL, `must be at most ${MAX_EMAIL} characters`)
			.refine((e) => emailRe.test(e), 'must be an email address with a lowercase domain')
	});
}

export function uploadSchema(r: SiteRules) {
	return z.object({
		domain: domainSchema(r),
		cert: z
			.string()
			.min(1, 'required')
			.max(MAX_CERT_PEM, `must be at most ${MAX_CERT_PEM} bytes`)
			.refine((c) => c.includes('-----BEGIN CERTIFICATE-----'), 'must be a PEM certificate chain, leaf first'),
		key: z
			.string()
			.min(1, 'required')
			.max(MAX_KEY_PEM, `must be at most ${MAX_KEY_PEM} bytes`)
			.refine((k) => /-----BEGIN [A-Z ]*PRIVATE KEY-----/.test(k), 'must be an unencrypted PEM private key')
	});
}
