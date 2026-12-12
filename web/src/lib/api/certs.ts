import { api, apiList } from './client.js';

export type CertStatus = 'valid' | 'expiring' | 'expired';

export type Cert = {
	domain: string;
	source: 'acme' | 'custom';
	names: string[];
	issuer: string;
	serial: string;
	fingerprint: string;
	not_before: string;
	not_after: string;
	days_left: number;
	status: CertStatus;
};

export const PER_PAGE = 20;
export const LIFETIME_DAYS = 90; // Let's Encrypt lifetime, the full-scale value of the days-left meter

export const STATUS_LABEL: Record<CertStatus, string> = { valid: 'Valid', expiring: 'Expiring', expired: 'Expired' };
export const SOURCE_LABEL = { acme: "Let's Encrypt", custom: 'Uploaded' } as const;

export const meterValue = (days: number) => Math.max(0, Math.min(100, (days / LIFETIME_DAYS) * 100));
export const daysText = (c: Cert) => (c.days_left < 0 ? `${-c.days_left}d ago` : `${c.days_left}d`);

export const listCerts = (query: string, f: typeof fetch = fetch) => apiList<Cert>(`certificates?${query}`, f);
/** POST /certificates result: www_skipped when www.<domain> had no DNS record and was left out. */
export type IssuedCert = Cert & { www_skipped?: boolean };
export const issueCert = (body: { domain: string; email: string }, f: typeof fetch = fetch) =>
	api<IssuedCert>('POST', 'certificates', body, f);
export const uploadCert = (body: { domain: string; cert: string; key: string }, f: typeof fetch = fetch) =>
	api<void>('POST', 'certificates/upload', body, f);
export const renewCert = (domain: string, f: typeof fetch = fetch) =>
	api<void>('POST', `certificates/${domain}/renew`, undefined, f);
export const deleteCert = (domain: string, f: typeof fetch = fetch) =>
	api<void>('DELETE', `certificates/${domain}`, undefined, f);
