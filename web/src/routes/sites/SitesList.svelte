<script lang="ts">
	import { untrack } from 'svelte';
	import Pager from '#lib/components/Pager.svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { defaults, setError, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { goto, invalidateAll } from '$app/navigation';
	import { page } from '$app/state';
	import { LayoutGrid, List, MoreHorizontal, Plus, Power, Search, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as DropdownMenu from '#lib/components/ui/dropdown-menu/index.js';
	import { readPreference, writePreference } from '#lib/preferences.js';
	import * as ToggleGroup from '#lib/components/ui/toggle-group/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import StatusBadge from '#lib/components/StatusBadge.svelte';
	import SortHeader from '#lib/components/SortHeader.svelte';
	import RedirectsEditor from '#lib/components/RedirectsEditor.svelte';
	import AuthFields from '#lib/components/AuthFields.svelte';
	import DeleteSiteDialog from '#lib/components/DeleteSiteDialog.svelte';
	import { ApiError } from '#lib/api/client.js';
	import { acmeEmailSchema, authBody, createSiteSchema, domainSchema, siteBody, siteFormError } from '#lib/schemas/sites.js';
	import { createSite, getSite, updateSite, type ImportableSite, type Site } from '#lib/api/sites.js';
	import { daysText, STATUS_LABEL, type Cert } from '#lib/api/certs.js';
	import { CERT_STATUS_DOT } from '#lib/status.js';
	import type { SiteDatabase } from '#lib/api/sites.js';
	import { runTool } from '#lib/api/tools.js';
	import { requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.js';
	import { enableWWWMessage, WWW_CHOICES, wwwChoiceBody, type WWWChoice } from '#lib/www.js';
	import ImportSites from '#lib/components/ImportSites.svelte';
	import LoadingPlaceholder from '#lib/components/LoadingPlaceholder.svelte';
	import RetryMessage from '#lib/components/RetryMessage.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import { sitesEmpty } from '#lib/sites-empty.js';

	import type { PageData } from './$types';

	let { data }: { data: PageData & NonNullable<Awaited<PageData['request']>['value']> } = $props();
	// svelte-ignore state_referenced_locally
	const siteRules = data.rules!.site;
	const createSchema = createSiteSchema(siteRules);
	const checkDomain = domainSchema(siteRules);
 const checkEmail = acmeEmailSchema(siteRules);
	const params = $derived(page.url.searchParams);
	const sort = $derived(params.get('sort') ?? 'domain');
	let q = $derived(page.url.searchParams.get('q') ?? '');
	let php = $state<string[] | null>(null);
	let databaseAvailable = $state(false);
	$effect(() => {
		let active = true;
		void data.databaseAvailable.then((available) => { if (active) databaseAvailable = available; });
		return () => { active = false; };
	});
	let importable = $state<ImportableSite[] | undefined>();
	let importFailed = $state(false);
	let phpFailed = $state(false);
	let certificateResult = $state<{ key: string; certificates: Map<string, Cert> | null }>();
	const domainKey = $derived(data.sites.map((site) => site.domain).sort().join(','));
	const certificateStatus = $derived(certificateResult?.key === domainKey ? certificateResult.certificates : undefined);

	$effect(() => {
		const pending = data.php;
		let current = true;
		pending.then((value) => {
			if (!current) return;
			phpFailed = value === null;
			if (value !== null) php = value;
		});
		return () => { current = false; };
	});

	$effect(() => {
		const pending = data.importable;
		let current = true;
		pending.then((value) => {
			if (!current) return;
			importFailed = value === null;
			if (value !== null) importable = value;
		});
		return () => { current = false; };
	});

	$effect(() => {
		const pending = data.certificates;
		const key = domainKey;
		let current = true;
		pending.then((certificates) => {
			if (current) certificateResult = { key, certificates };
		});
		return () => { current = false; };
	});

	const viewKey = 'meow-sites-view';
	let view = $state<'cards' | 'table'>(readPreference(viewKey) === 'table' ? 'table' : 'cards');
	function setView(value: string) {
		if (value !== 'cards' && value !== 'table') return;
		view = value;
		writePreference(viewKey, value);
	}
	let createOpen = $state(false);
	let toDelete = $state<Site | null>(null);
	let formError = $state('');
	let createDB = $state(false);
	let dbName = $state('');
	let dbUser = $state('');
	let dbError = $state<Record<string, string>>({});
	let credentials = $state<SiteDatabase | null>(null);
	let credentialsOpen = $derived(credentials !== null);
	let createdSiteHref = $state('');
	const databaseNames = () => ({
		...(dbName.trim() ? { db_name: dbName.trim() } : {}),
		...(dbUser.trim() ? { db_user: dbUser.trim() } : {})
	});

	function handleDBError(error: unknown): boolean {
		if (!(error instanceof ApiError)) return false;
		for (const field of error.fields) {
			if (field.field === 'db_name' || field.field === 'db_user') dbError[field.field] = field.message;
		}
		return Object.keys(dbError).length > 0;
	}
	let toggling = $state<Record<number, boolean>>({});
	let wwwChoice = $state<WWWChoice>('auto');

	async function toggleStatus(s: Site) {
		if (toggling[s.id]) return;
		const next = s.status === 'active' ? 'disabled' : 'active';
		toggling[s.id] = true;
		try {
			const full = await getSite(s.id);
			const saved = await updateSite(s.id, siteBody(full, { status: next }));
			await invalidateAll();
			toast.success(`${s.domain} ${next === 'active' ? 'enabled' : 'disabled'}`);
			const wwwMessage = next === 'active' ? enableWWWMessage(saved) : '';
			if (wwwMessage) toast.info(wwwMessage);
		} catch (e) {
			toast.error(`${s.domain}: ${requestError(e)}`);
		} finally {
			delete toggling[s.id];
		}
	}

	function go(changes: Record<string, string | null>) {
		const u = new URL(page.url.href);
		for (const [k, v] of Object.entries(changes)) {
			if (v) u.searchParams.set(k, v);
			else u.searchParams.delete(k);
		}
		if (!('page' in changes)) u.searchParams.delete('page');
		goto(u);
	}
	const toggleSort = (f: string) => go({ sort: sort === f ? `-${f}` : f === 'domain' && sort === `-${f}` ? null : f });

	const cols = [
		['domain', 'Domain'],
		['php_version', 'PHP'],
		['status', 'Status'],
		['created_at', 'Created']
	] as const;

	const { form, errors, enhance, submitting, reset } = superForm(defaults(zod4(createSchema)), {
		SPA: true,
		invalidateAll: false,
		dataType: 'json',
		validators: zod4Client(createSchema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			dbError = {};
			if (!form.valid) return;
			const d = form.data;
			let site: Awaited<ReturnType<typeof createSite>>;
			try {
				site = await createSite({
					domain: d.domain,
					user: d.user,
					php_version: preset === 'static' ? '' : selectedPHP,
					root: d.root,
					redirects: d.redirects,
					basic_auth: authBody(d),
					www: wwwChoiceBody(wwwChoice),
					...(preset === 'php' && createDB && databaseAvailable ? { db: true, ...databaseNames() } : {}),
					...(d.enable_https ? { lets_encrypt: { email: d.https_email.trim() } } : {})
				});
			} catch (e) {
				if (!handleDBError(e)) formError = siteFormError(form, e);
				return;
			}
			createOpen = false;
			createdSiteHref = `/sites/${site.id}${d.enable_https ? '?tab=network' : ''}`;
			if (site.database) credentials = site.database;
			else await goto(createdSiteHref);
		}
	});
	// Presets. Static and PHP use the panel's own create flow. WordPress and Laravel run the installer
	// (`meow wp install` / `meow laravel new`, see /tools) INSTEAD of creating the site here: those commands
	// are `meow site add` underneath and refuse a domain whose nginx config already exists, so a
	// panel-created vhost would make them fail. The job page imports the finished site into the panel.
	type Preset = 'static' | 'php' | 'wordpress' | 'laravel';
	let preset = $state<Preset>('php');
	let selectedPHP = $state('');

	let pDb = $state(true);
	let pError = $state('');
	let pDomainError = $state('');
 let pEmailError = $state('');
	let pBusy = $state(false);
	const presets = $derived(
		[
			{ value: 'static', label: 'Static' },
			...((php?.length ?? 0) > 0
				? [
						{ value: 'php', label: 'PHP' },
						{ value: 'wordpress', label: 'WordPress' },
						{ value: 'laravel', label: 'Laravel' }
					]
				: [])
		]
	);
	function setPreset(v: string) {
		preset = v as Preset;
		if (preset !== 'static' && !selectedPHP) selectedPHP = php?.[0] ?? '';
		pError = pDomainError = pEmailError = formError = '';
	}
	async function startPreset(e: SubmitEvent) {
		e.preventDefault();
		pError = pDomainError = pEmailError = '';
		dbError = {};
		if (pBusy) return;
		const d = checkDomain.safeParse($form.domain);
		if (!d.success) {
			pDomainError = d.error.issues[0].message;
			return;
		}
		const email = $form.https_email.trim();
		if ($form.enable_https && !checkEmail.safeParse(email).success) {
			pEmailError = 'Enter an email address with a lowercase domain.';
			return;
		}
		pBusy = true;
		try {
			const tool = preset === 'wordpress' ? 'wp_install' : 'laravel_new';
			const r = await runTool(tool, {
				domain: d.data,
				php: selectedPHP || undefined,
				user: $form.user || undefined,
				...((preset === 'wordpress' || pDb && databaseAvailable) ? databaseNames() : {}),
				...($form.enable_https ? { lets_encrypt: { email } } : {}),
				...(preset === 'laravel' && pDb && databaseAvailable ? { db: true } : {})
			});
			createOpen = false;
			await goto(`/tools/jobs/${r.job}`);
		} catch (err) {
			const f = err instanceof ApiError ? err.fields[0] : undefined;
			if (f?.field === 'domain') pDomainError = f.message;
			else if (f?.field === 'lets_encrypt.email') pEmailError = f.message;
			else if (!handleDBError(err)) pError = err instanceof ApiError ? err.message : 'Could not reach the panel.';
		} finally {
			pBusy = false;
		}
	}
	function openCreate() {
		reset();
		formError = '';
		pError = pDomainError = pEmailError = '';
		selectedPHP = php?.[0] ?? '';
		pDb = true;
		createDB = false;
		dbName = dbUser = '';
		dbError = {};
		wwwChoice = 'auto';
		preset = (php?.length ?? 0) > 0 ? 'php' : 'static';
		createOpen = true;
	}
	$effect(() => {
		if (!params.has('add')) return;
		untrack(() => {
			const url = new URL(page.url.href);
			url.searchParams.delete('add');
			void goto(url, { shallow: true, replace: true, state: page.state });
			openCreate();
		});
	});

	const empty = $derived(sitesEmpty(data.sites.length, data.meta.total, params.get('q'), params.get('status')));
	const td = 'max-md:block max-md:px-0 max-md:py-0.5 max-md:wrap-anywhere';
</script>

<svelte:head><title>Sites · meow</title></svelte:head>

<PageHeader title="Sites" subtitle="Manage sites, PHP versions, and certificates.">
	{#if empty.kind !== 'empty'}<Button onclick={openCreate} class="text-xs"><Plus />Add site</Button>{/if}
</PageHeader>

{#if importable}<ImportSites candidates={importable} />{/if}
{#if importFailed}<RetryMessage message="Could not load importable sites." retry={() => invalidateAll()} />{/if}
{#if data.sites.length > 0 && certificateStatus === undefined}
	<LoadingPlaceholder label="Checking certificates" class="sr-only" />
{/if}
{#if data.sites.length > 0 && certificateStatus === null}
	<RetryMessage message="Certificate status unavailable" retry={() => invalidateAll()} />
{/if}

{#snippet certificate(domain: string)}
	{@const cert = certificateStatus?.get(domain.toLowerCase())}
	{#if cert}
		<span class="inline-flex items-center gap-1.5"><span class="size-1.5 {CERT_STATUS_DOT[cert.status]}" aria-hidden="true"></span>{STATUS_LABEL[cert.status]} · {daysText(cert)}</span>
	{:else if certificateStatus === undefined}
		<span class="text-muted-foreground">Checking</span>
	{:else}
		<span class="text-muted-foreground">{certificateStatus === null ? 'Certificate status unavailable' : 'No certificate'}</span>
	{/if}
{/snippet}

{#snippet siteActions(site: Site)}
	<DropdownMenu.Root>
		<DropdownMenu.Trigger aria-label="Actions for {site.domain}"
			class="inline-flex size-8 shrink-0 items-center justify-center border bg-card hover:bg-accent focus-visible:outline-2 focus-visible:outline-ring">
			<MoreHorizontal class="size-4" aria-hidden="true" />
		</DropdownMenu.Trigger>
		<DropdownMenu.Content align="end" class="w-auto min-w-44">
			<DropdownMenu.Item class="whitespace-nowrap" disabled={!!toggling[site.id]} onSelect={() => toggleStatus(site)}>
				<Power class="size-4" />{toggling[site.id] ? 'Saving…' : site.status === 'active' ? 'Disable site' : 'Enable site'}
			</DropdownMenu.Item>
			<DropdownMenu.Separator />
			<DropdownMenu.Item class="whitespace-nowrap" variant="destructive" onSelect={() => (toDelete = site)}>
				<Trash2 class="size-4" />Delete site
			</DropdownMenu.Item>
		</DropdownMenu.Content>
	</DropdownMenu.Root>
{/snippet}

<form
	role="search"
	class="flex flex-wrap items-end gap-3 pb-4"
	onsubmit={(e) => {
		e.preventDefault();
		go({ q: q.trim() || null });
	}}
>
	<div class="grid min-w-0 basis-full gap-1.5 sm:min-w-48 sm:max-w-sm sm:flex-1">
		<label for="q" class="text-xs font-medium text-muted-foreground">Search domains</label>
		<Input id="q" type="search" bind:value={q} placeholder="example.com" autocomplete="off" />
	</div>
	<div class="grid gap-1.5">
		<label for="status" class="text-xs font-medium text-muted-foreground">Status</label>
		<NativeSelect id="status" class="w-28 sm:w-36" value={params.get('status') ?? ''} onchange={(e) => go({ status: e.currentTarget.value || null })}>
			<option value="">All</option>
			<option value="active">Active</option>
			<option value="disabled">Disabled</option>
		</NativeSelect>
	</div>
	<Button type="submit" variant="outline" class="text-xs"><Search />Search</Button>
	<ToggleGroup.Root type="single" aria-label="View mode" bind:value={() => view, setView} class="h-9 rounded-none border border-input">
		<ToggleGroup.Item value="cards" class="h-full gap-1.5 rounded-none px-3 text-xs text-muted-foreground data-[state=on]:bg-foreground data-[state=on]:text-background data-[state=on]:hover:bg-foreground data-[state=on]:hover:text-background"><LayoutGrid class="size-3.5" />Cards</ToggleGroup.Item>
		<ToggleGroup.Item value="table" class="h-full gap-1.5 rounded-none px-3 text-xs text-muted-foreground data-[state=on]:bg-foreground data-[state=on]:text-background data-[state=on]:hover:bg-foreground data-[state=on]:hover:text-background"><List class="size-3.5" />Table</ToggleGroup.Item>
	</ToggleGroup.Root>
</form>

{#snippet tableHead()}
	<Table.Header class="max-md:sr-only">
		<Table.Row>
			{#each cols as [f, label]}
				<SortHeader field={f} {label} {sort} ontoggle={toggleSort} />
			{/each}
			<Table.Head>Certificate</Table.Head>
			<Table.Head><span class="sr-only">Actions</span></Table.Head>
		</Table.Row>
	</Table.Header>
{/snippet}

{#snippet emptyState(bare: boolean)}
	{#if empty.kind === 'page'}
		<EmptyState level={2} {bare} title="No sites on this page" description="This page is past the last site.">
			{#snippet actions()}<Button variant="outline" onclick={() => go({ page: null })}>Back to first page</Button>{/snippet}
		</EmptyState>
	{:else if empty.kind === 'filtered'}
		<EmptyState level={2} {bare} title="No sites match" description={empty.description}>
			{#snippet actions()}<Button variant="outline" onclick={() => { q = ''; go({ q: null, status: null }); }}>Clear filters</Button>{/snippet}
		</EmptyState>
	{:else}
		<EmptyState level={2} {bare} title="No sites yet" description="Add a site to serve it with nginx, PHP and HTTPS." hint="meow site add example.com">
			{#snippet actions()}<Button onclick={openCreate}><Plus />Add site</Button>{/snippet}
		</EmptyState>
	{/if}
{/snippet}

{#if data.sites.length === 0 && view === 'cards'}
	{@render emptyState(false)}
{:else if data.sites.length === 0}
	<div class="border bg-card">
		<Table.Root class="max-md:block">
			{@render tableHead()}
		</Table.Root>
		<div class="border-t">{@render emptyState(true)}</div>
	</div>
{:else}
	{#if view === 'cards'}
		<div class="grid grid-cols-[repeat(auto-fit,minmax(min(100%,17rem),22rem))] gap-3">
			{#each data.sites as s (s.id)}
				<article class="min-w-0 border bg-card">
					<div class="flex items-start justify-between gap-2 border-b px-3.5 py-3">
						<div class="min-w-0">
							<h2 class="text-sm font-semibold">
								<a href="/sites/{s.id}" class="wrap-anywhere text-primary underline-offset-4 hover:underline">{s.domain}</a>
							</h2>
							<div class="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1">
								<StatusBadge status={s.status} />
								{#if s.root && s.root !== '/'}
									<span class="wrap-anywhere text-xs text-muted-foreground" title="Document root">{s.root}</span>
								{/if}
							</div>
						</div>
						{@render siteActions(s)}
					</div>
					<dl class="grid gap-2 px-3.5 py-3 text-xs">
						<div class="flex items-center justify-between gap-2">
							<dt class="text-muted-foreground">PHP</dt>
							<dd>{s.php_version || 'Static'}</dd>
						</div>
						<div class="flex items-center justify-between gap-2">
							<dt class="text-muted-foreground">Certificate</dt>
							<dd class="text-right">{@render certificate(s.domain)}</dd>
						</div>
						<div class="flex items-center justify-between gap-2">
							<dt class="text-muted-foreground">Created</dt>
							<dd><time datetime={s.created_at}>{s.created_at.slice(0, 10)}</time></dd>
						</div>
					</dl>
				</article>
			{/each}
		</div>
	{:else}
		<div class="border bg-card">
			<Table.Root class="max-md:block">
				{@render tableHead()}
				<Table.Body class="max-md:block">
					{#each data.sites as s (s.id)}
						<Table.Row class="max-md:block max-md:p-3">
							<Table.Cell class={td}>
								<a href="/sites/{s.id}" class="wrap-anywhere font-medium text-primary underline-offset-4 hover:underline">{s.domain}</a>
							</Table.Cell>
							<Table.Cell class={td}>
								<span class="text-muted-foreground md:hidden">PHP </span>{s.php_version || 'none'}
							</Table.Cell>
							<Table.Cell class={td}><StatusBadge status={s.status} /></Table.Cell>
							<Table.Cell class="{td} text-muted-foreground">
								<span class="md:hidden">Created </span><time datetime={s.created_at}>{s.created_at.slice(0, 10)}</time>
							</Table.Cell>
							<Table.Cell class={td}>{@render certificate(s.domain)}</Table.Cell>
							<Table.Cell class="text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
								{@render siteActions(s)}
							</Table.Cell>
						</Table.Row>
					{/each}
				</Table.Body>
			</Table.Root>
		</div>
	{/if}
	{#if data.meta.total_pages > 1}
		<Pager meta={data.meta} noun="site" ongo={go} />
	{:else}
		<p class="pt-3 text-xs text-muted-foreground">{data.meta.total} {data.meta.total === 1 ? 'site' : 'sites'}</p>
	{/if}
{/if}

<DeleteSiteDialog bind:site={toDelete} ondone={async () => {
	await invalidateAll();
	const current = Number(page.url.searchParams.get('page')) || 1;
	if (current > data.meta.page) go({ page: data.meta.page === 1 ? null : String(data.meta.page) });
}} />

<Modal bind:open={createOpen} title="Add site" busy={pBusy || $submitting}>
	{#if php === null && !phpFailed}
		<LoadingPlaceholder label="Loading PHP versions" kind="form" class="mb-3" />
	{:else if phpFailed}
		<RetryMessage message="Could not load PHP versions." retry={() => invalidateAll()} />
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
			{@render letsEncryptFields(pEmailError)}
		{#if pError}<Alert.Root variant="destructive">{pError}</Alert.Root>{/if}
			<div class="flex justify-end gap-2">
				<Button type="button" variant="outline" disabled={pBusy || $submitting} onclick={() => (createOpen = false)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
				<Button type="submit" disabled={pBusy} class="text-[11px] tracking-[0.14em] uppercase"><Plus />Install {preset === 'wordpress' ? 'WordPress' : 'Laravel'}</Button>
			</div>
		</form>
	{:else}
	<form method="POST" use:enhance novalidate class="grid gap-4">
		<Field id="domain" label="Domain" error={$errors.domain} hint="Lowercase, up to {siteRules.max_domain_len} characters. It cannot be changed later.">
			<Input id="domain" bind:value={$form.domain} placeholder="example.com" autocomplete="off" spellcheck="false" aria-invalid={$errors.domain ? 'true' : undefined} aria-describedby="domain-hint{$errors.domain ? ' domain-err' : ''}" />
		</Field>
		<Field id="new-www" label="Include www.{$form.domain.trim() || '<domain>'}" hint={wwwChoice === 'auto' ? 'Served only when the www name resolves in DNS when the site is created.' : wwwChoice === 'include' ? 'Served even without a DNS record. A certificate request leaves it out until the record exists.' : 'Only the domain itself is served. You can turn www on later in the site’s network settings.'}>
			<NativeSelect id="new-www" class="w-full" bind:value={wwwChoice} aria-describedby="new-www-hint">
				{#each WWW_CHOICES as c}<option value={c.value}>{c.label}</option>{/each}
			</NativeSelect>
		</Field>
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
		{@render letsEncryptFields($errors.https_email)}
		{#if formError}<Alert.Root variant="destructive">{formError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button type="button" variant="outline" disabled={pBusy || $submitting} onclick={() => (createOpen = false)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
			<Button type="submit" disabled={$submitting} class="text-[11px] tracking-[0.14em] uppercase"><Plus />{$submitting ? 'Creating site…' : 'Add site'}</Button>
		</div>
	</form>
	{/if}
	</SegTabs>
</Modal>

<Modal bind:open={() => credentialsOpen, (open) => {
	if (!open && credentials) {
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

{#snippet letsEncryptFields(error?: string | string[])}
	<div class="grid gap-3 border bg-background p-3">
		<div class="flex items-center gap-2">
			<Checkbox id="new-https" bind:checked={$form.enable_https} />
			<label for="new-https" class="text-sm font-medium">Enable Let’s Encrypt</label>
		</div>
		{#if $form.enable_https}
			<Field id="new-https-email" label="Contact email" {error}>
				<Input id="new-https-email" type="email" autocomplete="email" bind:value={$form.https_email} aria-invalid={!!error} aria-describedby={error ? 'new-https-email-err' : undefined} />
			</Field>
			<p class="text-xs leading-relaxed text-muted-foreground">Point DNS to this server and allow public TCP port 80.
				{#if preset === 'wordpress' || preset === 'laravel'}Include the installer’s www alias in DNS.{/if}
				If validation fails, you can retry from the site page.</p>
		{/if}
	</div>
{/snippet}
