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
export const STATUS_DOT: Record<CertStatus, string> = { valid: 'bg-ok', expiring: 'bg-primary', expired: 'bg-destructive' };
export const SOURCE_LABEL = { acme: "Let's Encrypt", custom: 'Uploaded' } as const;

export const meterValue = (days: number) => Math.max(0, Math.min(100, (days / LIFETIME_DAYS) * 100));
export const daysText = (c: Cert) => (c.days_left < 0 ? `${-c.days_left}d ago` : `${c.days_left}d`);
