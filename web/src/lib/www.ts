// Pure text and choices for the www.<domain> alias: DNS status, certificate
// needs, the add-site choice and the notices when www was left out.

export type WWWDNS = 'resolves' | 'missing' | 'unknown';

export type WWWDNSHint = { text: string; tone: 'ok' | 'warn' | 'muted' };

/** What the www.<domain> lookup found, as a short status line. */
export function wwwDNSHint(domain: string, dns: WWWDNS | undefined): WWWDNSHint {
	const alias = `www.${domain}`;
	switch (dns) {
		case 'resolves':
			return { text: `${alias} resolves`, tone: 'ok' };
		case 'missing':
			return { text: `No DNS record for ${alias}`, tone: 'warn' };
		default:
			return { text: 'Could not check DNS', tone: 'muted' };
	}
}

/** Whether a certificate's names cover host (exactly or by a one-label wildcard). */
export function certificateCovers(names: readonly string[], host: string): boolean {
	const h = host.toLowerCase();
	const dot = h.indexOf('.');
	return names.some((n) => {
		const name = n.toLowerCase();
		return name === h || (dot > 0 && name === `*${h.slice(dot)}`);
	});
}

/**
 * The note before turning www on: only when HTTPS is on and the installed
 * certificate does not cover www.<domain>, since the panel then refuses the
 * change. '' otherwise.
 */
export function wwwCertificateNote(domain: string, www: boolean, ssl: boolean, certNames: readonly string[] | undefined): string {
	const alias = `www.${domain}`;
	if (www || !ssl || !certNames || certificateCovers(certNames, alias)) return '';
	return `The current certificate does not cover ${alias}, so serving it needs a new certificate. Turn HTTPS off, turn www on, then set up HTTPS again.`;
}

/**
 * The notice when www was left out because it has no DNS record, or '' when
 * it was not. 'certificate': a certificate request left it out (the site may
 * use HTTPS with that certificate). 'enable': re-enabling the site did.
 */
export function wwwSkippedMessage(domain: string | undefined, skipped: boolean | undefined, after: 'certificate' | 'enable' = 'certificate'): string {
	if (!skipped) return '';
	const alias = domain ? `www.${domain}` : 'The www alias';
	const base = `${alias} was left out: it has no DNS record. Add the record, then turn www on in the site's network settings.`;
	if (after === 'enable') return base;
	return `${base} If the site uses HTTPS, turn HTTPS off first and set it up again afterwards, so the new certificate covers www.`;
}

/** What to tell the user after a save re-enabled a site, or ''. */
export function enableWWWMessage(site: { domain: string; www_skipped?: boolean; www_notice?: string } | null | undefined): string {
	if (!site) return '';
	return wwwSkippedMessage(site.domain, site.www_skipped, 'enable') || site.www_notice || '';
}

/** The add-site choice for www.<domain>. */
export type WWWChoice = 'auto' | 'include' | 'omit';

export const WWW_CHOICES: { value: WWWChoice; label: string }[] = [
	{ value: 'auto', label: 'Detect from DNS' },
	{ value: 'include', label: 'Include' },
	{ value: 'omit', label: 'Leave out' }
];

/** The create body's www value: null lets the server detect it from DNS. */
export const wwwChoiceBody = (choice: WWWChoice): boolean | null => (choice === 'include' ? true : choice === 'omit' ? false : null);
