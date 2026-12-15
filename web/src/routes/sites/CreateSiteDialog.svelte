<script lang="ts">
	import { onDestroy, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { Plus } from '@lucide/svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import AuthFields from '#lib/components/AuthFields.svelte';
	import Field from '#lib/components/Field.svelte';
	import LoadingPlaceholder from '#lib/components/LoadingPlaceholder.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import RedirectsEditor from '#lib/components/RedirectsEditor.svelte';
	import RetryMessage from '#lib/components/RetryMessage.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import { SOURCE_LABEL } from '#lib/api/certs.js';
	import type { SiteRules } from '#lib/api/rules.js';
	import { createSite, type SiteDatabase } from '#lib/api/sites.js';
	import { runTool } from '#lib/api/tools.js';
	import { panelForm } from '#lib/panel-form.svelte.js';
	import { createSiteSchema } from '#lib/schemas/sites.js';
	import {
		availablePresets,
		backfillACMEEmail,
		buildDirectSitePayload,
		buildInstallerToolPayload,
		createCertLookupController,
		createdSitePath,
		defaultPreset,
		evaluateExistingCert,
		mapDirectCreateError,
		mapInstallerError,
		resolveSelectedPHP,
		validateInstallerInputs,
		type CertLookupSnapshot,
		type ExistingCertState,
		type SitePreset
	} from '#lib/site-create.js';

	let {
		open = $bindable(false),
		siteRules,
		php,
		phpFailed,
		databaseAvailable,
		defaultACMEEmail,
		onRetryPHP
	}: {
		open: boolean;
		siteRules: SiteRules;
		php: string[] | null;
		phpFailed: boolean;
		databaseAvailable: boolean;
		defaultACMEEmail: string;
		onRetryPHP: () => void;
	} = $props();

	let preset = $state<SitePreset>('php');
	let selectedPHP = $state('');
	let serveWWW = $state(false);
	let createDB = $state(false);
	let pDb = $state(true);
	let dbName = $state('');
	let dbUser = $state('');
	let dbError = $state<Record<string, string>>({});
	let pError = $state('');
	let pDomainError = $state('');
	let pEmailError = $state('');
	let pBusy = $state(false);
	let credentials = $state<SiteDatabase | null>(null);
	let credentialsOpen = $derived(credentials !== null);
	let createdSiteHref = $state('');

	let certSnapshot = $state<CertLookupSnapshot>({ checking: false, lookup: null });
	// svelte-ignore state_referenced_locally
	const certLookupCtrl = createCertLookupController({
		rules: siteRules,
		onChange: (next) => {
			certSnapshot = next;
		}
	});
	onDestroy(() => certLookupCtrl.cancel());

	// svelte-ignore state_referenced_locally
	const sf = panelForm(createSiteSchema(siteRules), {
		invalidate: 'never',
		beforeSubmit() {
			dbError = {};
		},
		submit: (d) =>
			createSite(
				buildDirectSitePayload({
					domain: d.domain,
					user: d.user,
					preset: preset === 'static' ? 'static' : 'php',
					selectedPHP,
					root: d.root,
					redirects: d.redirects,
					auth_enabled: d.auth_enabled,
					auth_user: d.auth_user,
					auth_password: d.auth_password,
					serveWWW,
					createDB,
					databaseAvailable,
					dbName,
					dbUser,
					enableHTTPS: d.enable_https,
					email: d.https_email,
					certState
				})
			),
		mapError: (form, e) => {
			const mapped = mapDirectCreateError(form, e);
			dbError = mapped.dbErrors;
			return mapped.formError;
		},
		async onSuccess(site, f) {
			open = false;
			createdSiteHref = createdSitePath(site.id, f.data.enable_https, site.ssl);
			if (site.database) credentials = site.database;
			else await goto(createdSiteHref);
		}
	});
	const { form, errors, enhance, submitting, reset } = sf;

	const presets = $derived(availablePresets(php));
	const trimmedDomain: string = $derived($form.domain.trim());
	const lookedUpCert = $derived(
		certSnapshot.lookup !== null && certSnapshot.lookup.domain === trimmedDomain ? certSnapshot.lookup.cert : null
	);
	const certState: ExistingCertState = $derived(evaluateExistingCert(lookedUpCert, trimmedDomain, { serveWWW, preset }));
	const canUseExistingCert = $derived(certState.kind === 'usable');

	let wasOpen = false;
	$effect(() => {
		const isOpen = open;
		if (isOpen && !wasOpen) {
			untrack(() => {
				reset();
				$form.https_email = defaultACMEEmail;
				pError = pDomainError = pEmailError = '';
				certLookupCtrl.reset();
				selectedPHP = php?.[0] ?? '';
				pDb = true;
				createDB = false;
				dbName = dbUser = '';
				dbError = {};
				serveWWW = false;
				preset = defaultPreset(php);
			});
		}
		wasOpen = isOpen;
	});

	$effect(() => {
		const email = backfillACMEEmail(defaultACMEEmail, $form.https_email, open);
		if (email !== null) $form.https_email = email;
	});

	$effect(() => {
		certLookupCtrl.update({ open, domain: trimmedDomain });
	});

	$effect(() => {
		$form.use_existing_cert = canUseExistingCert;
		if (certState.kind === 'custom_unusable') {
			$form.enable_https = false;
		}
	});

	function setPreset(v: string) {
		preset = v as SitePreset;
		selectedPHP = resolveSelectedPHP(preset, selectedPHP, php);
		pError = pDomainError = pEmailError = '';
		sf.clearError();
	}

	async function startPreset(e: SubmitEvent) {
		e.preventDefault();
		pError = pDomainError = pEmailError = '';
		dbError = {};
		if (pBusy) return;

		const checked = validateInstallerInputs({
			domain: $form.domain,
			enableHTTPS: $form.enable_https,
			canUseExistingCert,
			email: $form.https_email,
			rules: siteRules
		});
		if (!checked.ok) {
			pDomainError = checked.domainError;
			pEmailError = checked.emailError;
			return;
		}

		pBusy = true;
		try {
			const { tool, body } = buildInstallerToolPayload({
				preset: preset === 'wordpress' ? 'wordpress' : 'laravel',
				domain: checked.domain,
				selectedPHP,
				user: $form.user,
				createDB: pDb,
				databaseAvailable,
				dbName,
				dbUser,
				enableHTTPS: $form.enable_https,
				email: checked.email,
				certState
			});
			const r = await runTool(tool, body);
			open = false;
			await goto(`/tools/jobs/${r.job}?source=sites`);
		} catch (err) {
			const mapped = mapInstallerError(err);
			pDomainError = mapped.domainError;
			pEmailError = mapped.emailError;
			dbError = mapped.dbErrors;
			pError = mapped.generalError;
		} finally {
			pBusy = false;
		}
	}
</script>

<Modal bind:open title="Add site" busy={pBusy || $submitting}>
	{#if php === null && !phpFailed}
		<LoadingPlaceholder label="Loading PHP versions" kind="form" class="mb-3" />
	{:else if phpFailed}
		<RetryMessage message="Could not load PHP versions." retry={onRetryPHP} />
	{/if}
	<SegTabs disabled={pBusy || $submitting} tabs={presets} label="Site preset" bind:value={() => preset, setPreset}>
		{#if preset === 'wordpress' || preset === 'laravel'}
			<form onsubmit={startPreset} novalidate class="grid gap-4">
				<p class="text-xs text-muted-foreground">
					{#if preset === 'wordpress'}
						The installer downloads WordPress (checksum verified), creates the site and a database, and installs wp-cli.
					{:else}
						The installer creates the site and a Laravel project with Composer. This takes a minute or two.
					{/if}
					Follow the install and HTTPS setup on the job page.
				</p>
				<Field id="p-domain" label="Domain" error={pDomainError} hint="A new domain: the installer creates its nginx site. It cannot be changed later.">
					<Input id="p-domain" bind:value={$form.domain} placeholder="example.com" autocomplete="off" spellcheck="false" aria-invalid={pDomainError ? 'true' : undefined} aria-describedby="p-domain-hint{pDomainError ? ' p-domain-err' : ''}" />
				</Field>
				<Field id="p-php" label="PHP version">
					<NativeSelect id="p-php" class="w-full" bind:value={selectedPHP}>
						{#each php ?? [] as v}<option value={v}>{v}</option>{/each}
					</NativeSelect>
				</Field>
				<Field id="p-user" label="System user" hint="Leave blank to generate a name.">
					<Input id="p-user" bind:value={$form.user} autocomplete="off" spellcheck="false" />
				</Field>
				{#if preset === 'laravel' && databaseAvailable}
					<label class="flex items-center gap-2 text-sm">
						<Checkbox bind:checked={pDb} />Create a database and user
					</label>
				{/if}
				{#if databaseAvailable && (preset === 'wordpress' || pDb)}
					{@render dbFields()}
				{/if}
				{@render httpsFields(pEmailError)}
				{#if pError}<Alert.Root variant="destructive">{pError}</Alert.Root>{/if}
				<div class="flex justify-end gap-2">
					<Button type="button" variant="outline" disabled={pBusy || $submitting} onclick={() => (open = false)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
					<Button type="submit" disabled={pBusy} class="text-[11px] tracking-[0.14em] uppercase"><Plus />Install {preset === 'wordpress' ? 'WordPress' : 'Laravel'}</Button>
				</div>
			</form>
		{:else}
			<form method="POST" use:enhance novalidate class="grid gap-4">
				<Field id="domain" label="Domain" error={$errors.domain} hint="Lowercase, up to {siteRules.max_domain_len} characters. It cannot be changed later.">
					<Input id="domain" bind:value={$form.domain} placeholder="example.com" autocomplete="off" spellcheck="false" aria-invalid={$errors.domain ? 'true' : undefined} aria-describedby="domain-hint{$errors.domain ? ' domain-err' : ''}" />
				</Field>
				<label class="flex items-start gap-2 text-sm">
					<Checkbox bind:checked={serveWWW} class="mt-0.5" />
					<span class="grid gap-0.5">
						<span>Also serve www.{$form.domain.trim() || '<domain>'}</span>
						<span class="text-xs text-muted-foreground">Off by default. Turn it on only if the www name has a DNS record; you can change it later in the site’s network settings.</span>
					</span>
				</label>
				<Field id="user" label="System user" error={$errors.user} hint="Optional. Leave blank to auto-generate one. Cannot be changed later.">
					<Input id="user" bind:value={$form.user} placeholder="Generate automatically" autocomplete="off" spellcheck="false" aria-invalid={$errors.user ? 'true' : undefined} aria-describedby="user-hint{$errors.user ? ' user-err' : ''}" />
				</Field>
				{#if preset === 'php'}
					<Field id="php_version" label="PHP version" error={$errors.php_version}>
						<NativeSelect id="php_version" class="w-full" bind:value={selectedPHP}>
							{#each php ?? [] as v}<option value={v}>{v}</option>{/each}
						</NativeSelect>
					</Field>
				{/if}
				{#if preset === 'php' && databaseAvailable}
					<label class="flex items-center gap-2 text-sm">
						<Checkbox bind:checked={createDB} />Create a database and user
					</label>
					{#if createDB}{@render dbFields()}{/if}
				{/if}
				<Field id="root" label="Document root folder" error={$errors.root} hint="Relative to the site folder. Leave blank to serve the site folder itself.">
					<Input id="root" bind:value={$form.root} placeholder="public" autocomplete="off" spellcheck="false" aria-invalid={$errors.root ? 'true' : undefined} aria-describedby="root-hint{$errors.root ? ' root-err' : ''}" />
				</Field>
				<RedirectsEditor bind:redirects={$form.redirects} maxRedirects={siteRules.max_redirects} errors={$errors.redirects as never} prefix="new-redirect" />
				<AuthFields bind:enabled={$form.auth_enabled} bind:user={$form.auth_user} bind:password={$form.auth_password} errors={$errors} prefix="new-auth" />
				{@render httpsFields($errors.https_email)}
				{#if sf.error}<Alert.Root variant="destructive">{sf.error}</Alert.Root>{/if}
				<div class="flex justify-end gap-2">
					<Button type="button" variant="outline" disabled={pBusy || $submitting} onclick={() => (open = false)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
					<Button type="submit" disabled={$submitting} class="text-[11px] tracking-[0.14em] uppercase"><Plus />{$submitting ? 'Creating site…' : 'Add site'}</Button>
				</div>
			</form>
		{/if}
	</SegTabs>
</Modal>

<Modal bind:open={() => credentialsOpen, (isOpen) => {
	if (!isOpen && credentials) {
		credentials = null;
		void goto(createdSiteHref);
	}
}} title="Database credentials">
	{#if credentials}
		<div class="grid gap-3">
			<p class="text-sm">Copy these credentials for your application. The panel shows this password once.</p>
			<dl class="grid gap-2 text-sm">
				<div><dt>Database name</dt><dd class="break-all font-mono">{credentials.name}</dd></div>
				<div><dt>Database user</dt><dd class="break-all font-mono">{credentials.user}</dd></div>
				<div><dt>Password</dt><dd class="break-all font-mono">{credentials.password}</dd></div>
			</dl>
			<Button onclick={() => { credentials = null; void goto(createdSiteHref); }}>Open site</Button>
		</div>
	{/if}
</Modal>

{#snippet dbFields()}
	<Field id="new-db-name" label="Database name" error={dbError.db_name} hint="Leave blank to generate a name.">
		<Input id="new-db-name" bind:value={dbName} maxlength={32} autocomplete="off" spellcheck="false" />
	</Field>
	<Field id="new-db-user" label="Database user" error={dbError.db_user} hint="Leave blank to generate a name.">
		<Input id="new-db-user" bind:value={dbUser} maxlength={32} autocomplete="off" spellcheck="false" />
	</Field>
{/snippet}

{#snippet httpsFields(error?: string | string[])}
	<div class="grid gap-3 border bg-background p-3">
		{#if certSnapshot.checking}
			<p class="text-xs text-muted-foreground">Checking existing certificate…</p>
		{/if}
		{#if certState.kind === 'usable'}
			<div class="flex items-center gap-2">
				<Checkbox id="new-https" bind:checked={$form.enable_https} />
				<label for="new-https" class="text-sm font-medium">Enable HTTPS using existing certificate</label>
			</div>
			<p class="text-xs leading-relaxed text-muted-foreground">
				Valid {SOURCE_LABEL[certState.cert.source]} certificate found (expires {certState.cert.not_after.slice(0, 10)}).
				{#if (preset === 'wordpress' || preset === 'laravel') && !certState.coversWWW}
					Covers {trimmedDomain} only (not www.{trimmedDomain}).
				{/if}
			</p>
		{:else if certState.kind === 'custom_unusable'}
			<div class="flex items-center gap-2">
				<Checkbox id="new-https" bind:checked={$form.enable_https} disabled />
				<label for="new-https" class="text-sm font-medium text-muted-foreground">Enable HTTPS</label>
			</div>
			<p class="text-xs leading-relaxed text-muted-foreground">
				{#if certState.reason === 'www'}
					The uploaded certificate does not cover www.{trimmedDomain}. Uncheck www above or replace it on the Certificates page.
				{:else}
					The uploaded certificate is outside its validity period. Replace it on the Certificates page to enable HTTPS.
				{/if}
			</p>
		{:else}
			<div class="flex items-center gap-2">
				<Checkbox id="new-https" bind:checked={$form.enable_https} />
				<label for="new-https" class="text-sm font-medium">Enable Let’s Encrypt</label>
			</div>
			{#if certState.kind === 'acme_unusable'}
				<p class="text-xs leading-relaxed text-muted-foreground">
					{#if certState.reason === 'www'}
						The existing certificate does not cover www.{trimmedDomain}, so Let’s Encrypt will issue a new one.
					{:else}
						The existing certificate is outside its validity period, so Let’s Encrypt will issue a new one.
					{/if}
				</p>
			{/if}
			{#if $form.enable_https}
				<Field id="new-https-email" label="Contact email" {error}>
					<Input id="new-https-email" type="email" autocomplete="email" bind:value={$form.https_email} aria-invalid={!!error} aria-describedby={error ? 'new-https-email-err' : undefined} />
				</Field>
				<p class="text-xs leading-relaxed text-muted-foreground">Point DNS to this server and allow public TCP port 80.
					{#if preset === 'wordpress' || preset === 'laravel'}Include the installer’s www alias in DNS.{/if}
					If validation fails, you can retry from the site page.</p>
			{/if}
		{/if}
	</div>
{/snippet}
