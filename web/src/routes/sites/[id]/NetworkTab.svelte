<script lang="ts">
	import { onMount } from 'svelte';
	import { ArrowUpRight, Copy, LockKeyhole, Save } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import LoadingPlaceholder from '#lib/components/LoadingPlaceholder.svelte';
	import RetryMessage from '#lib/components/RetryMessage.svelte';
	import Field from '#lib/components/Field.svelte';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Switch } from '#lib/components/ui/switch/index.js';
	import { wwwCertificateNote, wwwDNSHint, wwwSkippedMessage } from '#lib/www.js';
	import { SOURCE_LABEL, STATUS_LABEL } from '#lib/api/certs.js';
	import { getACMEEmail } from '#lib/api/system.js';
	import { requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.js';
	import { ApiError } from '#lib/api/client.js';
	import { siteBody } from '#lib/schemas/sites.js';
	import {
		disableSiteHTTPS, getSiteHTTPS, HTTPS_STEP, pendingHTTPS, queueSiteHTTPS, setSiteWww, siteURL, updateSite,
		type Site, type SiteHTTPS
	} from '#lib/api/sites.js';
	import { createSiteHTTPSWatcher } from '#lib/site-https-watcher.js';

	let { site, saved }: { site: Site; saved: () => Promise<void> } = $props();
	// svelte-ignore state_referenced_locally
	let http = $state<number | undefined>(site.http_port);
	// svelte-ignore state_referenced_locally
	let https = $state<number | undefined>(site.https_port);
	let email = $state('');
	$effect(() => {
		let active = true;
		void getACMEEmail().then((res) => {
			if (active && email === '' && res.email) email = res.email;
		}).catch(() => {});
		return () => { active = false; };
	});
	let tls = $state<SiteHTTPS>();
	let loadError = $state('');
	let actionError = $state('');
	let portError = $state('');
	let fieldErrors = $state<Record<string, string>>({});
	let savingPorts = $state(false);
	let changingHTTPS = $state(false);
	let pending = $derived(pendingHTTPS(tls?.state));
	let canUseCertificate = $derived(tls?.can_activate ?? false);
	let certificate = $derived(tls?.certificate);
	let url = $derived(siteURL(site));
	let savingWWW = $state(false);
	let wwwError = $state('');
	let wwwNotice = $state('');
	// The PUT /sites/:id/www reply carries www and www_dns, so a toggle applies
	// them here instead of reloading the site (and its DNS lookup) again.
	let wwwLocal = $state<Pick<Site, 'www' | 'www_dns'> | null>(null);
	$effect.pre(() => {
		void site;
		wwwLocal = null;
	});
	let www = $derived(wwwLocal ? wwwLocal.www : site.www);
	let dnsHint = $derived(wwwDNSHint(site.domain, wwwLocal ? wwwLocal.www_dns : site.www_dns));
	let certNote = $derived(wwwCertificateNote(site.domain, www ?? false, site.ssl, certificate?.names));
	let skipped = $derived(wwwSkippedMessage(site.domain, tls?.www_skipped));
	const DOT = { ok: 'bg-ok', warn: 'bg-primary', muted: 'bg-muted-foreground' } as const;

	const httpsWatcher = createSiteHTTPSWatcher({
		fetchHTTPS: () => getSiteHTTPS(site.id),
		onUpdate: (next) => {
			tls = next;
		},
		onReady: async () => {
			if (!site.ssl) await saved();
		},
		onStateChange: (status) => {
			loadError = status.error;
		}
	});

	function refresh() {
		httpsWatcher.start();
	}

	onMount(() => {
		refresh();
		return () => httpsWatcher.cancel();
	});

	async function savePorts(e: SubmitEvent) {
		e.preventDefault();
		portError = '';
		fieldErrors = {};
		if (http === undefined || https === undefined) return;
		savingPorts = true;
		try {
			await updateSite(site.id, siteBody(site, { http_port: http, https_port: https }));
			await saved();
		} catch (error) {
			if (error instanceof ApiError && error.fields.length) {
				fieldErrors = Object.fromEntries(error.fields.map(({ field, message }) => [field, message]));
			} else {
				portError = requestError(error);
			}
		} finally {
			savingPorts = false;
		}
	}

	async function changeHTTPS(e: SubmitEvent, enable: boolean) {
		e.preventDefault();
		actionError = '';
		changingHTTPS = true;
		try {
			tls = enable ? await queueSiteHTTPS(site.id, canUseCertificate ? '' : email.trim()) : await disableSiteHTTPS(site.id);
			if (!enable) await saved();
			refresh();
		} catch (error) {
			actionError = requestError(error, true);
		} finally {
			changingHTTPS = false;
		}
	}

	async function setWWW(enabled: boolean) {
		wwwError = '';
		wwwNotice = '';
		savingWWW = true;
		try {
			const next = await setSiteWww(site.id, enabled);
			wwwNotice = next.www_notice ?? '';
			if (next.imported !== site.imported) await saved();
			wwwLocal = { www: next.www, www_dns: next.www_dns };
			toast.success(`www.${site.domain} ${enabled ? 'included' : 'left out'}`);
		} catch (error) {
			wwwError = requestError(error, true);
		} finally {
			savingWWW = false;
		}
	}

	async function copyURL() {
		try {
			await navigator.clipboard.writeText(url);
			toast.success('Site URL copied');
		} catch {
			toast.error('Could not copy. Select the URL and copy it manually.');
		}
	}
</script>

<div class="grid gap-5">
	<section aria-label="Site address" class="flex flex-wrap items-center justify-between gap-3 border bg-background px-4 py-3">
		<div class="min-w-0">
			<p class="text-xs text-muted-foreground">{site.status === 'disabled' ? 'Site disabled' : site.ssl ? 'HTTPS · HTTP/2' : 'HTTP'}</p>
			<p class="break-all text-sm font-medium">{url}</p>
		</div>
		<div class="flex shrink-0 gap-2">
			<Button variant="outline" size="sm" onclick={copyURL}><Copy />Copy URL</Button>
			{#if site.status === 'active'}
				<Button variant="outline" size="sm" href={url} target="_blank" rel="noopener noreferrer"><ArrowUpRight />Open site</Button>
			{/if}
		</div>
	</section>

	<section aria-labelledby="www-heading" class="grid gap-3 border p-4">
		<div class="flex items-start justify-between gap-4">
			<div class="grid min-w-0 gap-1">
				<h2 id="www-heading" class="text-sm font-semibold break-all"><label for="network-www">Include www.{site.domain}</label></h2>
				<p id="network-www-desc" class="text-xs leading-relaxed text-muted-foreground">
					{#if site.status === 'disabled'}
						Enable this site in General to change www.
					{:else if www === undefined}
						Could not read the site’s vhost. Reload to try again.
					{:else}
						Serve the site at www.{site.domain} as well as {site.domain}.
					{/if}
				</p>
			</div>
			<Switch
				id="network-www"
				bind:checked={() => www ?? false, (v) => void setWWW(v)}
				disabled={savingWWW || site.status !== 'active' || www === undefined}
				aria-describedby={site.status === 'active' && www !== undefined ? 'network-www-desc network-www-dns' : 'network-www-desc'}
				class="mt-0.5"
			/>
		</div>
		{#if site.status === 'active' && www !== undefined}
			<p id="network-www-dns" class="flex items-center gap-2 text-xs">
				<span class="size-1.5 shrink-0 {DOT[dnsHint.tone]}" aria-hidden="true"></span>
				<span class={dnsHint.tone === 'muted' ? 'text-muted-foreground' : ''}>{dnsHint.text}</span>
				{#if savingWWW}<span role="status" class="text-muted-foreground">Saving…</span>{/if}
			</p>
			{#if certNote}<p class="text-xs leading-relaxed text-muted-foreground">{certNote}</p>{/if}
		{/if}
		{#if wwwNotice}<Alert.Root variant="notice" role="status" class="text-sm">{wwwNotice}</Alert.Root>{/if}
		{#if wwwError}<Alert.Root variant="destructive">{wwwError}</Alert.Root>{/if}
	</section>

	<div class="grid items-start gap-5 xl:grid-cols-2">
		<form onsubmit={savePorts} class="grid gap-4 border p-4">
			<h2 class="text-sm font-semibold">Listening ports</h2>
			<div class="grid gap-3 sm:grid-cols-2">
				<Field id="network-http" label="HTTP port" error={fieldErrors.http_port}>
					<Input id="network-http" type="number" min="1" max="65535" step="1" required bind:value={http} aria-invalid={!!fieldErrors.http_port} aria-describedby={fieldErrors.http_port ? 'network-http-err' : undefined} />
				</Field>
				<Field id="network-https" label="HTTPS port" error={fieldErrors.https_port}>
					<Input id="network-https" type="number" min="1" max="65535" step="1" required bind:value={https} aria-invalid={!!fieldErrors.https_port} aria-describedby={fieldErrors.https_port ? 'network-https-err' : undefined} />
				</Field>
			</div>
			<p class="text-xs leading-relaxed text-muted-foreground">Allow the chosen TCP ports through your firewall. On SELinux hosts, Nginx needs the ports labeled <code>http_port_t</code>.</p>
			{#if portError}<Alert.Root variant="destructive">{portError}</Alert.Root>{/if}
			<div><Button type="submit" size="sm" disabled={savingPorts || changingHTTPS || pending || (http === site.http_port && https === site.https_port)}><Save />{savingPorts ? 'Saving…' : 'Save ports'}</Button></div>
		</form>

		<section aria-labelledby="https-heading" class="grid gap-4 border p-4">
			<h2 id="https-heading" class="flex items-center gap-2 text-sm font-semibold"><LockKeyhole class="size-4" />HTTPS certificate</h2>
			{#if loadError}
				<RetryMessage message={loadError} retry={refresh} />
			{/if}
			{#if !tls}
				{#if !loadError}<LoadingPlaceholder label="Loading certificate status" kind="form" />{/if}
			{:else if pending}
				<p role="status" class="text-sm">{HTTPS_STEP[tls.state]}</p>
			{:else}
				{#if certificate}
					<dl class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-xs">
						<dt class="text-muted-foreground">Source</dt><dd>{SOURCE_LABEL[certificate.source]}</dd>
						<dt class="text-muted-foreground">Status</dt><dd>{STATUS_LABEL[certificate.status]}</dd>
						<dt class="text-muted-foreground">Expires</dt><dd><time datetime={certificate.not_after}>{certificate.not_after.slice(0, 10)}</time></dd>
					</dl>
					<a href="/certificates" class="text-xs text-primary underline underline-offset-4">Manage certificates</a>
				{:else}
					<p class="text-sm text-muted-foreground">No certificate installed.</p>
				{/if}

				{#if skipped}<Alert.Root variant="notice" role="status" class="text-sm">{skipped}</Alert.Root>{/if}
				{#if tls.error || actionError}<Alert.Root variant="destructive">{actionError || tls.error}</Alert.Root>{/if}
				{#if site.status === 'disabled'}
					<p class="text-xs text-muted-foreground">Enable this site in General to set up HTTPS.</p>
				{:else if site.ssl}
					<form onsubmit={(e) => changeHTTPS(e, false)}>
						<Button type="submit" variant="outline" size="sm" disabled={changingHTTPS || savingPorts}>{changingHTTPS ? 'Turning off HTTPS…' : 'Turn off HTTPS'}</Button>
					</form>
				{:else if certificate?.source === 'custom' && !canUseCertificate}
					<p class="text-xs text-muted-foreground">Replace this certificate from the Certificates page. It must be valid and cover the site’s hostnames.</p>
				{:else}
					<form onsubmit={(e) => changeHTTPS(e, true)} class="grid gap-3">
						{#if !canUseCertificate}
							<p class="text-xs leading-relaxed text-muted-foreground">Point the domain’s DNS to this server and allow public TCP port 80 for Let’s Encrypt validation and renewal.</p>
							<Field id="network-email" label="Let’s Encrypt contact email">
								<Input id="network-email" type="email" required autocomplete="email" bind:value={email} />
							</Field>
						{/if}
						<div><Button type="submit" size="sm" disabled={changingHTTPS || savingPorts}>{tls.error ? 'Retry HTTPS setup' : canUseCertificate ? 'Enable HTTPS' : 'Enable Let’s Encrypt'}</Button></div>
					</form>
				{/if}
			{/if}
		</section>
	</div>
</div>
