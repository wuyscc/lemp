<script lang="ts">
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { Table } from '#lib/components/ui/table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { defaults, setError, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { goto, invalidateAll } from '$app/navigation';
	import { page } from '$app/state';
	import { ArrowDown, ArrowUp, LayoutGrid, List, Plus, Power, Search, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as ToggleGroup from '#lib/components/ui/toggle-group/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import StatusBadge from '#lib/components/StatusBadge.svelte';
	import RedirectsEditor from '#lib/components/RedirectsEditor.svelte';
	import AuthFields from '#lib/components/AuthFields.svelte';
	import DeleteSiteDialog from '#lib/components/DeleteSiteDialog.svelte';
	import { ApiError } from '#lib/api/client.js';
	import { authBody, createSiteSchema, domainSchema, siteBody, siteFormError } from '#lib/schemas/sites.js';
	import { createSite, getSite, updateSite, type Site } from '#lib/api/sites.js';
	import { daysText, STATUS_LABEL } from '#lib/api/certs.js';
	import { CERT_STATUS_DOT } from '#lib/status.js';
	import { runTool } from '#lib/api/tools.js';
	import { requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.svelte.js';
	import ImportSites from '#lib/components/ImportSites.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';

	let { data } = $props();
	// svelte-ignore state_referenced_locally
	const siteRules = data.rules!.site;
	const createSchema = createSiteSchema(siteRules);
	const checkDomain = domainSchema(siteRules);
	const params = $derived(page.url.searchParams);
	const sort = $derived(params.get('sort') ?? 'domain');
	let q = $state(page.url.searchParams.get('q') ?? '');
	let view = $state<'cards' | 'table'>('cards');
	let createOpen = $state(false);
	let toDelete = $state<Site | null>(null);
	let formError = $state('');
	let toggling = $state<Record<number, boolean>>({});

	async function toggleStatus(s: Site) {
		if (toggling[s.id]) return;
		const next = s.status === 'active' ? 'disabled' : 'active';
		toggling[s.id] = true;
		try {
			const full = await getSite(s.id);
			await updateSite(s.id, siteBody(full, { status: next }));
			await invalidateAll();
			toast.success(`${s.domain} ${next === 'active' ? 'enabled' : 'disabled'}`);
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
	const ariaSort = (f: string) => (sort === f ? 'ascending' : sort === `-${f}` ? 'descending' : 'none');

	const cols = [
		['domain', 'Domain'],
		['php_version', 'PHP'],
		['status', 'Status'],
		['created_at', 'Created']
	] as const;

	const { form, errors, enhance, submitting, reset } = superForm(defaults(zod4(createSchema)), {
		SPA: true,
		dataType: 'json',
		validators: zod4Client(createSchema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			if (!form.valid) return;
			const d = form.data;
			let site: Site;
			try {
				site = await createSite({
					domain: d.domain,
					php_version: preset === 'static' ? '' : selectedPHP,
					root: d.root,
					redirects: d.redirects,
					basic_auth: authBody(d)
				});
			} catch (e) {
				formError = siteFormError(form, e);
				return;
			}
			createOpen = false;
			await goto(`/sites/${site.id}`);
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
	let pBusy = $state(false);
	const presets = $derived(
		[
			{ value: 'static', label: 'Static' },
			...(data.php.length > 0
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
		pError = pDomainError = formError = '';
	}
	async function startPreset(e: SubmitEvent) {
		e.preventDefault();
		pError = pDomainError = '';
		if (pBusy) return;
		const d = checkDomain.safeParse($form.domain);
		if (!d.success) {
			pDomainError = d.error.issues[0].message;
			return;
		}
		pBusy = true;
		try {
			const tool = preset === 'wordpress' ? 'wp_install' : 'laravel_new';
			const r = await runTool(tool, {
				domain: d.data,
				php: selectedPHP || undefined,
				...(preset === 'laravel' && pDb ? { db: true } : {})
			});
			createOpen = false;
			await goto(`/tools/jobs/${r.job}`);
		} catch (err) {
			const f = err instanceof ApiError ? err.fields.find((x) => x.field === 'domain') : undefined;
			if (f) pDomainError = f.message;
			else pError = err instanceof ApiError ? err.message : 'Could not reach the panel.';
		} finally {
			pBusy = false;
		}
	}
	function openCreate() {
		reset();
		formError = '';
		pError = pDomainError = '';
		selectedPHP = data.php[0] ?? '';
		pDb = true;
		preset = data.php.length > 0 ? 'php' : 'static';
		createOpen = true;
	}
	const th = 'px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase';
</script>

<svelte:head><title>Sites · meow</title></svelte:head>

<PageHeader title="Sites" subtitle="Nginx virtual hosts with their PHP version and TLS">
	<Button onclick={openCreate} class="h-9 text-[11px] tracking-[0.14em] uppercase"><Plus />Add site</Button>
</PageHeader>

<ImportSites candidates={data.importable} />

<form
	role="search"
	class="flex flex-wrap items-end gap-3 pb-4"
	onsubmit={(e) => {
		e.preventDefault();
		go({ q: q.trim() || null });
	}}
>
	<div class="grid min-w-48 flex-1 gap-1.5 sm:max-w-sm">
		<label for="q" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Search domains</label>
		<Input id="q" type="search" bind:value={q} placeholder="example.com" autocomplete="off" />
	</div>
	<div class="grid gap-1.5">
		<label for="status" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Status</label>
		<NativeSelect id="status" class="w-36" value={params.get('status') ?? ''} onchange={(e) => go({ status: e.currentTarget.value || null })}>
			<option value="">All</option>
			<option value="active">Active</option>
			<option value="disabled">Disabled</option>
		</NativeSelect>
	</div>
	<Button type="submit" variant="outline" class="h-9 text-[11px] tracking-[0.14em] uppercase"><Search />Search</Button>
	<ToggleGroup.Root type="single" aria-label="View mode" bind:value={() => view, (v) => { if (v) view = v as typeof view; }} class="ml-auto h-9 rounded-none border border-input">
		<ToggleGroup.Item value="cards" class="h-full gap-1.5 rounded-none px-3 text-[11px] tracking-[0.14em] text-muted-foreground uppercase data-[state=on]:bg-foreground data-[state=on]:text-background data-[state=on]:hover:bg-foreground data-[state=on]:hover:text-background"><LayoutGrid class="size-3.5" />Cards</ToggleGroup.Item>
		<ToggleGroup.Item value="table" class="h-full gap-1.5 rounded-none px-3 text-[11px] tracking-[0.14em] text-muted-foreground uppercase data-[state=on]:bg-foreground data-[state=on]:text-background data-[state=on]:hover:bg-foreground data-[state=on]:hover:text-background"><List class="size-3.5" />Table</ToggleGroup.Item>
	</ToggleGroup.Root>
</form>

{#if data.sites.length === 0}
	<div class="border bg-card p-8 text-center">
		{#if data.meta.total > 0 || params.get('q') || params.get('status')}
			<p class="text-sm">{data.meta.total > 0 ? 'No sites on this page.' : 'No sites match.'}</p>
			{#if data.meta.total > 0}<Button variant="outline" class="mt-4" onclick={() => go({ page: null })}>First page</Button>{/if}
		{:else}
			<p class="text-sm">No sites yet.</p>
			<Button onclick={openCreate} class="mt-4 h-9 text-[11px] tracking-[0.14em] uppercase"><Plus />Add site</Button>
		{/if}
	</div>
{:else}
	{#if view === 'cards'}
		<div class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3 2xl:grid-cols-4">
			{#each data.sites as s (s.id)}
				{@const cert = data.certsByDomain[s.domain]}
				<div class="flex flex-col border bg-card">
					<div class="flex items-start justify-between gap-2 border-b p-4">
						<div class="min-w-0">
							<a href="/sites/{s.id}" class="block truncate font-medium text-primary underline-offset-4 hover:underline">{s.domain}</a>
							<p class="truncate text-xs text-muted-foreground">{s.root || '/'}</p>
						</div>
						<StatusBadge status={s.status} />
					</div>
					<dl class="grid flex-1 gap-2 p-4 text-xs">
						<div class="flex items-center justify-between gap-2">
							<dt class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">PHP</dt>
							<dd>{s.php_version ? `PHP ${s.php_version}` : 'Static'}</dd>
						</div>
						<div class="flex items-center justify-between gap-2">
							<dt class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">SSL</dt>
							<dd class="flex items-center gap-1.5">
								{#if cert}
									<span class="size-1.5 {CERT_STATUS_DOT[cert.status]}"></span>
									<span>{STATUS_LABEL[cert.status]} · {daysText(cert)}</span>
								{:else}
									<span class="text-muted-foreground">{s.ssl ? 'HTTPS (no cert)' : 'HTTP only'}</span>
								{/if}
							</dd>
						</div>
						<div class="flex items-center justify-between gap-2">
							<dt class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Created</dt>
							<dd class="text-muted-foreground"><time datetime={s.created_at}>{s.created_at.slice(0, 10)}</time></dd>
						</div>
					</dl>
					<div class="flex items-center justify-between gap-2 border-t px-4 py-2.5">
						<Button
							variant="outline"
							size="sm"
							disabled={!!toggling[s.id]}
							onclick={() => toggleStatus(s)}
							class="h-8 text-[10px] tracking-[0.12em] uppercase"
						>
							<Power class="size-3" />{toggling[s.id] ? 'Saving…' : s.status === 'active' ? 'Disable' : 'Enable'}
						</Button>
						<Button variant="outline" size="icon-sm" aria-label="Delete {s.domain}" onclick={() => (toDelete = s)}>
							<Trash2 />
						</Button>
					</div>
				</div>
			{/each}
		</div>
	{:else}
		<div class="border bg-card">
			<Table class="w-full text-sm max-md:block">
				<thead class="border-b max-md:sr-only">
					<tr>
						{#each cols as [f, label]}
							<th scope="col" aria-sort={ariaSort(f)} class="p-0">
								<button type="button" onclick={() => toggleSort(f)} class="{th} flex w-full items-center gap-1 hover:text-foreground">
									{label}
									{#if sort === f}<ArrowUp class="size-3" />{:else if sort === `-${f}`}<ArrowDown class="size-3" />{/if}
								</button>
							</th>
						{/each}
						<th scope="col" class={th}><span class="sr-only">Actions</span></th>
					</tr>
				</thead>
				<tbody class="max-md:block">
					{#each data.sites as s (s.id)}
						<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:p-3">
							<td class="px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5">
								<a href="/sites/{s.id}" class="font-medium text-primary underline-offset-4 hover:underline">{s.domain}</a>
							</td>
							<td class="px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5">
								<span class="text-muted-foreground md:hidden">PHP </span>{s.php_version || 'none'}
							</td>
							<td class="px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5"><StatusBadge status={s.status} /></td>
							<td class="px-3 py-2 text-muted-foreground max-md:block max-md:px-0 max-md:py-0.5">
								<span class="md:hidden">Created </span><time datetime={s.created_at}>{s.created_at.slice(0, 10)}</time>
							</td>
							<td class="px-3 py-2 text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
								<span class="inline-flex items-center gap-1">
									<Button
										variant="outline"
										size="sm"
										disabled={!!toggling[s.id]}
										onclick={() => toggleStatus(s)}
										class="h-8 text-[10px] tracking-[0.12em] uppercase"
									>
										<Power class="size-3" />{toggling[s.id] ? 'Saving…' : s.status === 'active' ? 'Disable' : 'Enable'}
									</Button>
									<Button variant="outline" size="icon-sm" aria-label="Delete {s.domain}" onclick={() => (toDelete = s)}>
										<Trash2 />
									</Button>
								</span>
							</td>
						</tr>
					{/each}
				</tbody>
			</Table>
		</div>
	{/if}
	<nav aria-label="Pagination" class="flex items-center justify-between gap-3 pt-3 text-xs text-muted-foreground">
		<span>{data.meta.total} {data.meta.total === 1 ? 'site' : 'sites'} · page {data.meta.page} of {Math.max(data.meta.total_pages, 1)}</span>
		<span class="flex gap-2">
			<Button variant="outline" size="sm" disabled={data.meta.page <= 1} onclick={() => go({ page: String(data.meta.page - 1) })}>Previous</Button>
			<Button variant="outline" size="sm" disabled={data.meta.page >= data.meta.total_pages} onclick={() => go({ page: String(data.meta.page + 1) })}>Next</Button>
		</span>
	</nav>
{/if}

<DeleteSiteDialog bind:site={toDelete} ondone={() => invalidateAll()} />

<Modal bind:open={createOpen} title="Add site" busy={pBusy || $submitting}>
	<SegTabs disabled={pBusy || $submitting} tabs={presets} label="Site preset" bind:value={() => preset, setPreset}>
	{#if preset === 'wordpress' || preset === 'laravel'}
		<form onsubmit={startPreset} novalidate class="grid gap-4">
			<p class="text-xs text-muted-foreground">
				{#if preset === 'wordpress'}
					The installer downloads WordPress (checksum verified), creates the site and a database, and installs wp-cli.
				{:else}
					The installer creates the site and a Laravel project with Composer. This takes a minute or two.
				{/if}
				It runs as a background job; you can follow it live. Redirects, basic auth and HTTPS are set on the site page afterwards.
			</p>
			<Field id="p-domain" label="Domain" error={pDomainError} hint="A new domain: the installer creates its nginx site. It cannot be changed later.">
				<Input id="p-domain" bind:value={$form.domain} placeholder="example.com" autocomplete="off" spellcheck="false" aria-invalid={pDomainError ? 'true' : undefined} aria-describedby="p-domain-hint{pDomainError ? ' p-domain-err' : ''}" />
			</Field>
			<Field id="p-php" label="PHP version">
				<NativeSelect id="p-php" class="w-full" bind:value={selectedPHP}>
					{#each data.php as v}<option value={v}>{v}</option>{/each}
				</NativeSelect>
			</Field>
			{#if preset === 'laravel'}
				<label class="flex items-center gap-2 text-sm">
					<Checkbox bind:checked={pDb} />Create a database and user
				</label>
			{/if}
			{#if pError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{pError}</p>{/if}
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
		{#if preset === 'php'}
		<Field id="php_version" label="PHP version" error={$errors.php_version}>
			<NativeSelect id="php_version" class="w-full" bind:value={selectedPHP}>
				{#each data.php as v}<option value={v}>{v}</option>{/each}
			</NativeSelect>
		</Field>
		{/if}
		<Field id="root" label="Document root folder" error={$errors.root} hint="Relative to the site folder. Leave blank to serve the site folder itself.">
			<Input id="root" bind:value={$form.root} placeholder="public" autocomplete="off" spellcheck="false" aria-invalid={$errors.root ? 'true' : undefined} aria-describedby="root-hint{$errors.root ? ' root-err' : ''}" />
		</Field>
		<RedirectsEditor bind:redirects={$form.redirects} maxRedirects={siteRules.max_redirects} errors={$errors.redirects as never} prefix="new-redirect" />
		<AuthFields bind:enabled={$form.auth_enabled} bind:user={$form.auth_user} bind:password={$form.auth_password} errors={$errors} prefix="new-auth" />
		{#if formError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{formError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button type="button" variant="outline" disabled={pBusy || $submitting} onclick={() => (createOpen = false)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
			<Button type="submit" disabled={$submitting} class="text-[11px] tracking-[0.14em] uppercase"><Plus />Add site</Button>
		</div>
	</form>
	{/if}
	</SegTabs>
</Modal>
