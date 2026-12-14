import { ApiError } from '#lib/api/client.js';
import { listCerts, type Cert } from '#lib/api/certs.js';
import type { SiteRules } from '#lib/api/rules.js';
import type { Redirect } from '#lib/api/sites.js';
import type { SuperForm } from '#lib/errors.js';
import { acmeEmailSchema, authBody, domainSchema, siteFormError } from '#lib/schemas/sites.js';
import { certificateCovers } from '#lib/www.js';

export type SitePreset = 'static' | 'php' | 'wordpress' | 'laravel';

export type PresetOption = { value: SitePreset; label: string };

export type ExistingCertState =
	| { kind: 'none' }
	| { kind: 'usable'; cert: Cert; coversWWW: boolean }
	| { kind: 'acme_unusable'; cert: Cert; reason: 'validity' | 'www' }
	| { kind: 'custom_unusable'; cert: Cert; reason: 'validity' | 'www' };

export type CertLookupResult = { domain: string; cert: Cert | null };

export type CertLookupSnapshot = {
	checking: boolean;
	lookup: CertLookupResult | null;
};

function isCurrentlyValid(cert: Cert, now: Date): boolean {
	if (cert.status === 'expired') return false;
	const notBefore = Date.parse(cert.not_before);
	const notAfter = Date.parse(cert.not_after);
	if (Number.isNaN(notBefore) || Number.isNaN(notAfter)) return false;
	const t = now.getTime();
	return notBefore <= t && t < notAfter;
}

export function evaluateExistingCert(
	cert: Cert | null | undefined,
	domain: string,
	opts: { serveWWW: boolean; preset: SitePreset; now?: Date }
): ExistingCertState {
	const d = domain.trim().toLowerCase();
	if (!cert || !d) return { kind: 'none' };

	const now = opts.now ?? new Date();
	const coversDomain = certificateCovers(cert.names, d);
	const coversWWW = certificateCovers(cert.names, `www.${d}`);
	const needsWWW = (opts.preset === 'static' || opts.preset === 'php') && opts.serveWWW;

	if (!isCurrentlyValid(cert, now) || !coversDomain) {
		return {
			kind: cert.source === 'custom' ? 'custom_unusable' : 'acme_unusable',
			cert,
			reason: 'validity'
		};
	}

	if (needsWWW && !coversWWW) {
		return {
			kind: cert.source === 'custom' ? 'custom_unusable' : 'acme_unusable',
			cert,
			reason: 'www'
		};
	}

	return { kind: 'usable', cert, coversWWW };
}

export function siteCreateHTTPSBody(opts: {
	enableHTTPS: boolean;
	email: string;
	certState: ExistingCertState;
}): { ssl: true } | { lets_encrypt: { email: string } } | Record<string, never> {
	if (!opts.enableHTTPS || opts.certState.kind === 'custom_unusable') return {};
	if (opts.certState.kind === 'usable') return { ssl: true };
	return { lets_encrypt: { email: opts.email.trim() } };
}

export function availablePresets(php: string[] | null | undefined): PresetOption[] {
	return [
		{ value: 'static', label: 'Static' },
		...((php?.length ?? 0) > 0
			? ([
					{ value: 'php', label: 'PHP' },
					{ value: 'wordpress', label: 'WordPress' },
					{ value: 'laravel', label: 'Laravel' }
				] satisfies PresetOption[])
			: [])
	];
}

export function defaultPreset(php: string[] | null | undefined): SitePreset {
	return (php?.length ?? 0) > 0 ? 'php' : 'static';
}

export function isInstallerPreset(preset: SitePreset): preset is 'wordpress' | 'laravel' {
	return preset === 'wordpress' || preset === 'laravel';
}

export function resolveSelectedPHP(preset: SitePreset, currentPHP: string, availablePHP: string[] | null | undefined): string {
	if (preset !== 'static' && !currentPHP) return availablePHP?.[0] ?? '';
	return currentPHP;
}

/**
 * Returns `defaultEmail` when the create dialog is open and the user has not
 * entered a custom email yet, or `null` when no backfill should occur.
 */
export function backfillACMEEmail(defaultEmail: string, currentEmail: string, isOpen: boolean): string | null {
	if (!isOpen || currentEmail !== '' || defaultEmail === '') return null;
	return defaultEmail;
}

export function buildDatabaseNames(dbName: string, dbUser: string): { db_name?: string; db_user?: string } {
	const name = dbName.trim();
	const user = dbUser.trim();
	return {
		...(name ? { db_name: name } : {}),
		...(user ? { db_user: user } : {})
	};
}

export type DirectSiteCreateInput = {
	domain: string;
	user: string;
	preset: 'static' | 'php';
	selectedPHP: string;
	root: string;
	redirects: Redirect[];
	auth_enabled: boolean;
	auth_user: string;
	auth_password: string;
	serveWWW: boolean;
	createDB: boolean;
	databaseAvailable: boolean;
	dbName: string;
	dbUser: string;
	enableHTTPS: boolean;
	email: string;
	certState: ExistingCertState;
};

export function buildDirectSitePayload(input: DirectSiteCreateInput) {
	return {
		domain: input.domain,
		user: input.user,
		php_version: input.preset === 'static' ? '' : input.selectedPHP,
		root: input.root,
		redirects: input.redirects,
		basic_auth: authBody(input),
		www: input.serveWWW,
		...(input.preset === 'php' && input.createDB && input.databaseAvailable
			? { db: true, ...buildDatabaseNames(input.dbName, input.dbUser) }
			: {}),
		...siteCreateHTTPSBody({ enableHTTPS: input.enableHTTPS, email: input.email, certState: input.certState })
	};
}

export type InstallerToolCreateInput = {
	preset: 'wordpress' | 'laravel';
	domain: string;
	selectedPHP: string;
	user: string;
	createDB: boolean;
	databaseAvailable: boolean;
	dbName: string;
	dbUser: string;
	enableHTTPS: boolean;
	email: string;
	certState: ExistingCertState;
};

export function buildInstallerToolPayload(input: InstallerToolCreateInput): {
	tool: 'wp_install' | 'laravel_new';
	body: Record<string, unknown>;
} {
	const tool = input.preset === 'wordpress' ? 'wp_install' : 'laravel_new';
	return {
		tool,
		body: {
			domain: input.domain,
			php: input.selectedPHP || undefined,
			user: input.user || undefined,
			...(input.preset === 'wordpress' || (input.createDB && input.databaseAvailable)
				? buildDatabaseNames(input.dbName, input.dbUser)
				: {}),
			...siteCreateHTTPSBody({ enableHTTPS: input.enableHTTPS, email: input.email, certState: input.certState }),
			...(input.preset === 'laravel' && input.createDB && input.databaseAvailable ? { db: true } : {})
		}
	};
}

export type UnifiedSiteCreateInput = DirectSiteCreateInput | InstallerToolCreateInput;

export function buildSiteCreateRequest(
	input: UnifiedSiteCreateInput
):
	| { kind: 'site'; body: ReturnType<typeof buildDirectSitePayload> }
	| { kind: 'tool'; tool: 'wp_install' | 'laravel_new'; body: Record<string, unknown> } {
	switch (input.preset) {
		case 'wordpress':
		case 'laravel':
			return { kind: 'tool', ...buildInstallerToolPayload(input) };
		case 'static':
		case 'php':
			return { kind: 'site', body: buildDirectSitePayload(input) };
	}
}

export function validateInstallerInputs(opts: {
	domain: string;
	enableHTTPS: boolean;
	canUseExistingCert: boolean;
	email: string;
	rules: SiteRules;
}): { ok: true; domain: string; email: string } | { ok: false; domainError: string; emailError: string } {
	const d = domainSchema(opts.rules).safeParse(opts.domain);
	if (!d.success) {
		return { ok: false, domainError: d.error.issues[0].message, emailError: '' };
	}
	const email = opts.email.trim();
	if (opts.enableHTTPS && !opts.canUseExistingCert && !acmeEmailSchema(opts.rules).safeParse(email).success) {
		return { ok: false, domainError: '', emailError: 'Enter an email address with a lowercase domain.' };
	}
	return { ok: true, domain: d.data, email };
}

export function extractDBFieldErrors(error: unknown): Record<string, string> {
	if (!(error instanceof ApiError)) return {};
	const dbError: Record<string, string> = {};
	for (const field of error.fields) {
		if (field.field === 'db_name' || field.field === 'db_user') {
			dbError[field.field] = field.message;
		}
	}
	return dbError;
}

export function mapInstallerError(error: unknown): {
	domainError: string;
	emailError: string;
	dbErrors: Record<string, string>;
	generalError: string;
} {
	const dbErrors = extractDBFieldErrors(error);
	const first = error instanceof ApiError ? error.fields[0] : undefined;
	if (first?.field === 'domain') {
		return { domainError: first.message, emailError: '', dbErrors, generalError: '' };
	}
	if (first?.field === 'lets_encrypt.email') {
		return { domainError: '', emailError: first.message, dbErrors, generalError: '' };
	}
	if (Object.keys(dbErrors).length > 0) {
		return { domainError: '', emailError: '', dbErrors, generalError: '' };
	}
	return {
		domainError: '',
		emailError: '',
		dbErrors: {},
		generalError: error instanceof ApiError ? error.message : 'Could not reach the panel.'
	};
}

export function mapDirectCreateError(
	form: SuperForm,
	error: unknown
): { dbErrors: Record<string, string>; formError: string } {
	const dbErrors = extractDBFieldErrors(error);
	if (Object.keys(dbErrors).length > 0) {
		return { dbErrors, formError: '' };
	}
	return { dbErrors: {}, formError: siteFormError(form, error) };
}

export function createdSitePath(siteId: number, enableHTTPS: boolean, siteSSL: boolean): string {
	return `/sites/${siteId}${enableHTTPS && !siteSSL ? '?tab=network' : ''}`;
}

export type CertLookupDeps = {
	rules: SiteRules;
	fetchCert?: (domain: string) => Promise<Cert | null>;
	debounceMs?: number;
	setTimeout?: typeof globalThis.setTimeout;
	clearTimeout?: typeof globalThis.clearTimeout;
	onChange?: (snapshot: CertLookupSnapshot) => void;
};

async function defaultFetchCert(domain: string): Promise<Cert | null> {
	const query = new URLSearchParams({ 'filter[domain]': domain, per_page: '1' }).toString();
	const res = await listCerts(query);
	return res.data.find((c) => c.domain.toLowerCase() === domain.toLowerCase()) ?? null;
}

/**
 * Pure debounced certificate lookup controller with staleness/generation
 * cancellation for the site creation dialog.
 */
export function createCertLookupController(deps: CertLookupDeps) {
	const checkDomain = domainSchema(deps.rules);
	const fetchCert = deps.fetchCert ?? defaultFetchCert;
	const debounceMs = deps.debounceMs ?? 250;
	const setTimer = deps.setTimeout ?? globalThis.setTimeout;
	const clearTimer = deps.clearTimeout ?? globalThis.clearTimeout;

	let checking = false;
	let lookup: CertLookupResult | null = null;
	let timer: ReturnType<typeof setTimeout> | undefined;
	let generation = 0;

	function notify() {
		deps.onChange?.({ checking, lookup });
	}

	function cancelPending() {
		generation++;
		if (timer !== undefined) {
			clearTimer(timer);
			timer = undefined;
		}
	}

	function update(opts: { open: boolean; domain: string }) {
		if (!opts.open) {
			cancelPending();
			if (checking) {
				checking = false;
				notify();
			}
			return;
		}

		const domain = opts.domain.trim();
		if (!checkDomain.safeParse(domain).success) {
			cancelPending();
			if (checking || lookup !== null) {
				checking = false;
				lookup = null;
				notify();
			}
			return;
		}

		if (lookup?.domain === domain) {
			cancelPending();
			if (checking) {
				checking = false;
				notify();
			}
			return;
		}

		cancelPending();
		const myGen = generation;
		checking = true;
		notify();

		timer = setTimer(() => {
			timer = undefined;
			void fetchCert(domain)
				.then((cert) => {
					if (myGen !== generation) return;
					lookup = { domain, cert };
					checking = false;
					notify();
				})
				.catch(() => {
					if (myGen !== generation) return;
					lookup = { domain, cert: null };
					checking = false;
					notify();
				});
		}, debounceMs);
	}

	function reset() {
		cancelPending();
		checking = false;
		lookup = null;
		notify();
	}

	function cancel() {
		cancelPending();
		if (checking) {
			checking = false;
			notify();
		}
	}

	function certFor(domain: string): Cert | null {
		const trimmed = domain.trim();
		return lookup !== null && lookup.domain === trimmed ? lookup.cert : null;
	}

	function snapshot(): CertLookupSnapshot {
		return { checking, lookup };
	}

	return {
		update,
		reset,
		cancel,
		certFor,
		snapshot
	};
}
