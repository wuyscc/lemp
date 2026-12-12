// Pure text for the www.<domain> alias: DNS status, certificate needs and
// the notice after a certificate left www out.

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

/**
 * What turning www on means for HTTPS: '' when it is off or already on,
 * otherwise what the certificate needs.
 */
export function wwwCertificateNote(domain: string, www: boolean, ssl: boolean, hasCertificate: boolean): string {
	const alias = `www.${domain}`;
	if (www) return '';
	if (ssl && hasCertificate)
		return `HTTPS is on, so serving ${alias} needs a new certificate that covers it. Turn HTTPS off, turn www on, then set up HTTPS again.`;
	return `The certificate must cover ${alias} too. Setting up HTTPS after turning www on requests one that does.`;
}

/** The notice when a certificate request left www out, or '' when it did not. */
export function wwwSkippedMessage(domain: string | undefined, skipped: boolean | undefined): string {
	if (!skipped) return '';
	const alias = domain ? `www.${domain}` : 'The www alias';
	return `${alias} was left out: it has no DNS record. Add the record, then turn www back on in the site's network settings.`;
}
