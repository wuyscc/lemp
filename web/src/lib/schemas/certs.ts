import { z } from 'zod';
import { domainPat, domainSchema } from './sites.js';

// Mirrors helper.ValidEmail / MaxCertPEM / MaxKeyPEM and the issueReq/uploadReq tags in internal/server/certs.go.
const emailRe = new RegExp(`^[A-Za-z0-9._%+-]{1,64}@${domainPat}$`);
export const MAX_EMAIL = 254;
export const MAX_CERT_PEM = 32 << 10;
export const MAX_KEY_PEM = 16 << 10;

export const issueSchema = z.object({
	domain: domainSchema,
	email: z
		.string()
		.min(1, 'required')
		.max(MAX_EMAIL, `must be at most ${MAX_EMAIL} characters`)
		.refine((e) => emailRe.test(e), 'must be an email address with a lowercase domain')
});

export const uploadSchema = z.object({
	domain: domainSchema,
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
