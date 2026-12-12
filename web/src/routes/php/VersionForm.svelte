<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { defaults, setError, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { ChevronRight, Plus, Save, Search, Star, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import IniFields from '#lib/components/IniFields.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import { ApiError } from '#lib/api/client.js';
	import { requestError } from '#lib/errors.js';
	import { createJobPoller } from '#lib/jobs.svelte.js';
	import { toast } from '#lib/toast.js';
	import { countLabel, iniDirty } from '#lib/php-ini.js';
	import { iniFromApi, iniSchema, iniToApi } from '#lib/schemas/php.js';
	import { listPhpExtensions, listPhpPackages, installPhpPackage, removePhpPackage, updatePhpIni, getPhpInfo, type PhpInfo, type PhpPackage, type PhpPackageCatalog } from '#lib/api/php.js';
	import { STATE_LABEL } from '#lib/api/tools.js';

	let {
		version,
		limits,
		canRemove = false,
		busy = false,
		onDefault,
		onRemove
	}: {
		version: PhpInfo['versions'][number];
		limits: PhpInfo['ini_limits'];
		canRemove?: boolean;
		busy?: boolean;
		onDefault?: (ver: string) => void;
		onRemove?: (ver: string) => void;
	} = $props();
	// svelte-ignore state_referenced_locally
	let expanded = $state(version.default);
	let formError = $state('');
	let saved = $state(false);
	let current = $derived(version.current_ini);

	let catalog = $state<PhpPackageCatalog>();
	let extensions = $state<string[]>();
	let inventoryError = $state('');
	let extError = $state('');
	let extFilter = $state('');
	let extView = $state('available');
	let extBusy = $state(false);
	let inventoryLoading = $state(false);
	let requested = false;
	let extToRemove = $state<PhpPackage | null>(null);

	const extPoller = createJobPoller();
	const extJobState = $derived(extPoller.job?.state ?? (extPoller.running ? 'running' : null));
	const query = $derived(extFilter.trim().toLowerCase());
	const installedNames = $derived(new Set(catalog?.installed.map((pkg) => pkg.name)));
	const tabs = $derived([
		{ value: 'available', label: countLabel('Available', catalog ? catalog.available.filter((pkg) => !installedNames.has(pkg.name)).length : undefined) },
		{ value: 'installed', label: countLabel('Installed', catalog?.installed.length) },
		{ value: 'loaded', label: countLabel('Loaded', extensions?.length) }
	]);
	const filteredExtensions = $derived(extensions?.filter((name) => matches(name)));
	const filteredPackages = $derived((extView === 'available'
		? catalog?.available.filter((pkg) => !installedNames.has(pkg.name))
		: catalog?.installed)?.filter((pkg) => matches(pkg.name, pkg.modules)));

	function matches(name: string, modules: string[] = []) {
		let terms = [name, ...modules].join(' ').toLowerCase();
		if (terms.includes('pgsql')) terms += ' postgresql postgres psql';
		if (terms.includes('amqp')) terms += ' rabbitmq';
		return query.split(/\s+/).every((term) => terms.includes(term));
	}

	async function loadExtensions() {
		inventoryLoading = true;
		const [packages, modules] = await Promise.allSettled([
			listPhpPackages(version.version), listPhpExtensions(version.version)
		]);
		if (packages.status === 'fulfilled') catalog = packages.value;
		if (modules.status === 'fulfilled') extensions = modules.value;
		inventoryError = [
			packages.status === 'rejected' ? `Could not load packages. ${requestError(packages.reason)}` : '',
			modules.status === 'rejected' ? `Could not load modules. ${requestError(modules.reason)}` : ''
		].filter(Boolean).join(' ');
		inventoryLoading = false;
	}

	$effect(() => {
		if (expanded && !requested) {
			requested = true;
			void loadExtensions();
		}
	});

	async function pollExtJob(jobId: string) {
		const result = await extPoller.start(jobId, { intervalMs: 800 });
		if (result.kind === 'cancelled') return result.kind;

		await loadExtensions();
		switch (result.kind) {
			case 'failed':
			case 'timeout':
				extError = `Job ${STATE_LABEL[result.kind].toLowerCase()}`;
				break;
			case 'gone':
				extError = 'Job no longer exists';
				break;
			case 'error':
				extError = result.message;
				break;
		}
		return result.kind;
	}

	async function changePackage(pkg: PhpPackage, remove = false) {
		if (extBusy) return;
		extBusy = true;
		extError = '';
		try {
			const run = remove ? removePhpPackage : installPhpPackage;
			const res = await run(version.version, pkg.name);
			extToRemove = null;
			const outcome = await pollExtJob(res.job);
			if (outcome === 'cancelled') return;
			if (outcome === 'ok') toast.success(`${remove ? 'Removed' : 'Installed'} ${pkg.name}`);
			else toast.error(extError || `Could not ${remove ? 'remove' : 'install'} ${pkg.name}`);
		} catch (e) {
			extError = requestError(e);
			toast.error(extError);
		} finally {
			extBusy = false;
		}
	}

	// svelte-ignore state_referenced_locally
	const schema = iniSchema(limits);
	// svelte-ignore state_referenced_locally
	let baseline = $state(iniFromApi(version.ini, Object.keys(limits)));
	// svelte-ignore state_referenced_locally
	const { form, errors, enhance, submitting } = superForm(defaults(iniFromApi(version.ini, Object.keys(limits)), zod4(schema)), {
		id: `php-${version.version}`,
		SPA: true,
		dataType: 'json',
		validators: zod4Client(schema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			saved = false;
			if (!form.valid) return;
			try {
				await updatePhpIni(version.version, { ini: iniToApi(form.data) });
			} catch (e) {
				if (!(e instanceof ApiError)) throw e;
				if (e.fields.length) for (const f of e.fields) setError(form, f.field.replace(/^ini\./, '') as never, f.message);
				else formError = e.message;
				return;
			}
			try {
				current = (await getPhpInfo()).versions.find((v) => v.version === version.version)?.current_ini;
			} catch {
				current = undefined;
			}
			baseline = { ...form.data };
			saved = true;
			toast.success(`Saved PHP ${version.version} settings`);
		}
	});
	const dirty = $derived(iniDirty($form, baseline));
	function discard() {
		$form = { ...baseline };
		formError = '';
	}
</script>

<section class="border bg-card" aria-labelledby="php-{version.version}-title">
	<div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3 py-2 sm:px-4">
		<h2 id="php-{version.version}-title" class="min-w-0 flex-1">
			<button type="button" aria-expanded={expanded} aria-controls="php-{version.version}-settings"
				class="flex w-full flex-wrap items-center gap-x-2.5 gap-y-1 py-1 text-left text-sm font-medium focus-visible:outline-2 focus-visible:outline-ring"
				onclick={() => (expanded = !expanded)}>
				<ChevronRight class="size-4 shrink-0 text-muted-foreground transition-transform {expanded ? 'rotate-90' : ''}" aria-hidden="true" />
				<span>PHP {version.version}</span>
				{#if version.default}
					<span class="border border-primary/40 bg-primary/10 px-1.5 py-0.5 text-xs text-primary">Default</span>
				{/if}
				<span class="font-mono text-xs font-normal text-muted-foreground">{version.fpm_service}</span>
				<span class="inline-flex items-center gap-1.5 text-xs font-normal text-muted-foreground">
					<span class="size-1.5 {version.active === false ? 'bg-muted-foreground/50' : 'bg-ok'}" aria-hidden="true"></span>
					{version.active === false ? 'Inactive' : 'Active'}
				</span>
				{#if extBusy && !expanded}<span class="text-xs font-normal text-muted-foreground">Extension job running…</span>{/if}
			</button>
		</h2>
		<div class="flex items-center gap-2">
			{#if !version.default && onDefault}
				<Button type="button" variant="outline" size="sm" disabled={busy} onclick={() => onDefault?.(version.version)} class="text-xs"><Star class="size-3" />Set default</Button>
			{/if}
			{#if canRemove && onRemove}
				<Button type="button" variant="outline" size="sm" disabled={busy} onclick={() => onRemove?.(version.version)} class="text-xs text-destructive hover:bg-destructive/10"><Trash2 class="size-3" />Remove</Button>
			{/if}
		</div>
	</div>
	<div id="php-{version.version}-settings" hidden={!expanded}>
		<div class="grid border-t xl:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
			<form method="POST" use:enhance novalidate class="grid min-w-0 content-start">
				<div class="grid content-start gap-4 p-4">
					<div>
						<h3 class="text-sm font-semibold">PHP settings</h3>
						<p class="mt-1 text-xs text-muted-foreground">Leave a field blank to use its default. The placeholder shows the value in effect now.</p>
					</div>
					<IniFields {current} bind:ini={$form} errors={$errors as never} {limits} prefix="php{version.version}" />
					{#if formError}<Alert.Root variant="destructive">{formError}</Alert.Root>{/if}
					{#if saved && !dirty}<p role="status" class="text-xs text-ok">Saved</p>{/if}
				</div>
				{#if dirty}
					<div class="sticky bottom-0 flex flex-wrap items-center gap-2 border-t bg-card px-4 py-3">
						<Button type="submit" disabled={$submitting} class="text-xs"><Save />Save settings</Button>
						<Button type="button" variant="outline" disabled={$submitting} onclick={discard} class="text-xs">Discard</Button>
						<span class="text-xs text-muted-foreground">Unsaved changes</span>
					</div>
				{/if}
			</form>

			<div class="grid min-w-0 content-start gap-3 border-t p-4 xl:border-t-0 xl:border-l">
				<h3 class="text-sm font-semibold">Extensions</h3>
				{#if inventoryError}
					<Alert.Root variant="destructive">
						{inventoryError}
						<Button variant="outline" size="sm" disabled={inventoryLoading} onclick={loadExtensions}>Retry</Button>
					</Alert.Root>
				{/if}

				{#if extError}<Alert.Root variant="destructive">{extError}</Alert.Root>{/if}
				{#if extJobState !== null}
					<div class="border bg-background p-2.5 text-xs">
						<div class="mb-1 flex items-center justify-between text-muted-foreground">
							<span>Extension job</span>
							<span class={extJobState === 'ok' ? 'text-ok' : extJobState === 'failed' || extJobState === 'timeout' ? 'text-destructive' : ''}>{STATE_LABEL[extJobState]}</span>
						</div>
						{#if extPoller.output}
							<details open={extJobState !== 'ok'}>
								<summary class="cursor-pointer text-muted-foreground">Job output</summary>
								<pre class="mt-2 max-h-36 overflow-auto whitespace-pre-wrap break-all font-mono text-[11px] text-muted-foreground">{extPoller.output}</pre>
							</details>
						{/if}
					</div>
				{/if}

				<div class="relative">
					<Search class="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" aria-hidden="true" />
					<Input type="search" bind:value={extFilter} aria-label="Search extensions" class="pl-8" placeholder="Search extensions, e.g. PostgreSQL, Kafka…" autocomplete="off" spellcheck="false" />
				</div>

				<SegTabs {tabs} bind:value={extView} label="PHP {version.version} extension inventory">
					{#if extView === 'loaded'}
						{#if filteredExtensions?.length}
							<ul class="grid grid-cols-[repeat(auto-fill,minmax(7rem,1fr))] gap-1.5 text-xs">
								{#each filteredExtensions as mod (mod)}<li class="wrap-anywhere border px-2 py-1 font-mono">{mod}</li>{/each}
							</ul>
						{:else if inventoryLoading}<p class="text-xs text-muted-foreground">Loading modules…</p>
						{:else if extensions}<p class="py-4 text-center text-xs text-muted-foreground">{query ? 'No loaded modules match this search.' : 'No modules are loaded.'}</p>{/if}
					{:else}
						{#if extView === 'available' && catalog?.stale}
							<p class="mb-2 text-xs text-muted-foreground">{catalog.error ?? 'Repository data may be stale.'} Check LEMP package updates on the dashboard to refresh it.</p>
						{/if}
						{#if filteredPackages?.length}
							<!-- svelte-ignore a11y_no_noninteractive_tabindex (Scroll the result list with the keyboard.) -->
							<ul class="max-h-96 divide-y overflow-auto border focus-visible:outline-2 focus-visible:outline-ring" aria-label={extView === 'available' ? 'Available package results' : 'Installed package results'} tabindex="0">
								{#each filteredPackages as pkg (pkg.name)}
									<li class="flex items-center justify-between gap-3 px-3 py-2">
										<div class="min-w-0">
											<span class="wrap-anywhere block font-mono text-xs">{pkg.name}</span>
											{#if pkg.modules?.length}<span class="wrap-anywhere block text-xs text-muted-foreground">Modules {pkg.modules.join(', ')}</span>{/if}
										</div>
										<span class="shrink-0 text-xs text-muted-foreground tabular-nums">{pkg.version}</span>
										<div class="flex w-24 shrink-0 justify-end">
											{#if extView === 'available'}
												<Button variant="outline" size="sm" disabled={extBusy} aria-label="Install {pkg.name}" onclick={() => changePackage(pkg)}><Plus />Install</Button>
											{:else if pkg.removable}
												<Button variant="outline" size="sm" disabled={extBusy} aria-label="Remove {pkg.name}" onclick={() => (extToRemove = pkg)}>Remove</Button>
											{:else}
												<span class="text-xs text-muted-foreground">Protected</span>
											{/if}
										</div>
									</li>
								{/each}
							</ul>
						{:else if inventoryLoading}<p class="text-xs text-muted-foreground">Loading packages…</p>
						{:else if catalog}<p class="py-4 text-center text-xs text-muted-foreground">{query ? 'No packages match this search.' : extView === 'available' ? 'No more packages are available to install.' : 'No packages are installed.'}</p>{/if}
					{/if}
				</SegTabs>
			</div>
		</div>
	</div>
</section>

<Modal bind:open={() => extToRemove !== null, (v) => { if (!v && !extBusy) extToRemove = null; }} title="Remove package">
	<div class="grid gap-4">
		<p class="text-sm">Remove <strong>{extToRemove?.name}</strong> from <strong>PHP {version.version}</strong>?</p>
		{#if extToRemove?.modules?.length}<p class="text-sm text-muted-foreground">This package supplies {extToRemove.modules.join(', ')}.</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" disabled={extBusy} onclick={() => (extToRemove = null)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
			<Button disabled={extBusy} onclick={() => extToRemove && changePackage(extToRemove, true)} class="bg-destructive text-[11px] tracking-[0.14em] text-background uppercase hover:bg-destructive/80">
				<Trash2 />{extBusy ? 'Removing…' : 'Remove package'}
			</Button>
		</div>
	</div>
</Modal>
