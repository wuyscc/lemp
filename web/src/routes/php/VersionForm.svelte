<script lang="ts">
	import { goto } from '$app/navigation';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { panelForm } from '#lib/panel-form.svelte.js';
	import { ChevronRight, Plus, Save, Search, Star, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import IniFields from '#lib/components/IniFields.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import { requestError } from '#lib/errors.js';
	import { createJobAction } from '#lib/jobs.svelte.js';
	import { toast } from '#lib/toast.js';
	import { countLabel, iniDirty } from '#lib/php-ini.js';
	import { iniFromApi, iniSchema, iniToApi } from '#lib/schemas/php.js';
	import { listPhpExtensions, listPhpPackages, installPhpPackage, removePhpPackage, updatePhpIni, type PhpInfo, type PhpPackage, type PhpPackageCatalog } from '#lib/api/php.js';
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
	let saved = $state(false);
	let current = $derived(version.current_ini);

	let catalog = $state<PhpPackageCatalog>();
	let extensions = $state<string[]>();
	let inventoryError = $state('');
	let extFilter = $state('');
	let extView = $state('available');
	let inventoryLoading = $state(false);
	let requested = false;
	let extToRemove = $state<PhpPackage | null>(null);
	let installing = $state(false);

	const extJob = createJobAction();
	const extBusy = $derived(extJob.busy || installing);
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

	async function changePackage(pkg: PhpPackage, remove = false) {
		if (extBusy) return;
		if (!remove) {
			installing = true;
			extJob.clearError();
			try {
				const { job } = await installPhpPackage(version.version, pkg.name);
				await goto(`/tools/jobs/${job}?source=php`);
			} catch (err) {
				toast.error(requestError(err));
			} finally {
				installing = false;
			}
			return;
		}
		await extJob.run({
			pollOptions: { intervalMs: 800 },
			start: () => removePhpPackage(version.version, pkg.name),
			onStarted: () => {
				extToRemove = null;
			},
			refresh: loadExtensions,
			invalidate: 'always',
			onSuccess: () => toast.success(`Removed ${pkg.name}`),
			onError: (msg) => toast.error(msg || `Could not remove ${pkg.name}`)
		});
	}

	// svelte-ignore state_referenced_locally
	const schema = iniSchema(limits);
	// svelte-ignore state_referenced_locally
	let baseline = $state(iniFromApi(version.ini, Object.keys(limits)));
	// svelte-ignore state_referenced_locally
	const pf = panelForm(schema, {
		id: `php-${version.version}`,
		initial: iniFromApi(version.ini, Object.keys(limits)),
		rename: (f) => f.replace(/^ini\./, ''),
		invalidate: 'never',
		beforeSubmit() {
			saved = false;
		},
		submit: (d) => updatePhpIni(version.version, { ini: iniToApi(d) }),
		onSuccess(result, f) {
			current = result.current_ini;
			baseline = { ...f.data };
			saved = true;
		},
		toast: `Saved PHP ${version.version} settings`
	});
	const { form, errors, enhance, submitting } = pf;
	const dirty = $derived(iniDirty($form, baseline));
	function discard() {
		$form = { ...baseline };
		pf.clearError();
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
				{#if extJob.busy && !expanded}<span class="text-xs font-normal text-muted-foreground">Extension job running…</span>{/if}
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
						<p class="mt-1 text-xs text-muted-foreground">Leave a field blank to use the default. Each card shows the live PHP value in effect now.</p>
					</div>
					<IniFields {current} bind:ini={$form} errors={$errors as never} {limits} prefix="php{version.version}" />
					{#if pf.error}<Alert.Root variant="destructive">{pf.error}</Alert.Root>{/if}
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

				{#if extJob.error}<Alert.Root variant="destructive">{extJob.error}</Alert.Root>{/if}
				{#if extJob.state !== null}
					<div class="border bg-background p-2.5 text-xs">
						<div class="mb-1 flex items-center justify-between text-muted-foreground">
							<span>Extension job</span>
							<span class={extJob.state === 'ok' ? 'text-ok' : extJob.state === 'failed' || extJob.state === 'timeout' ? 'text-destructive' : ''}>{STATE_LABEL[extJob.state]}</span>
						</div>
						{#if extJob.output}
							<details open={extJob.state !== 'ok'}>
								<summary class="cursor-pointer text-muted-foreground">Job output</summary>
								<pre class="mt-2 max-h-36 overflow-auto whitespace-pre-wrap break-all font-mono text-[11px] text-muted-foreground">{extJob.output}</pre>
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
							<ul class="@container max-h-96 divide-y overflow-auto border focus-visible:outline-2 focus-visible:outline-ring" aria-label={extView === 'available' ? 'Available package results' : 'Installed package results'} tabindex="0">
								{#each filteredPackages as pkg (pkg.name)}
									<li class="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 px-3 py-2 @min-[27rem]:grid-cols-[minmax(0,1fr)_minmax(0,0.8fr)_6rem]">
										<div class="min-w-0">
											<span class="wrap-anywhere block font-mono text-xs">{pkg.name}</span>
											{#if pkg.modules?.length}<span class="wrap-anywhere block text-xs text-muted-foreground">Modules {pkg.modules.join(', ')}</span>{/if}
										</div>
										<span class="wrap-anywhere col-start-1 row-start-2 min-w-0 text-left text-xs text-muted-foreground tabular-nums @min-[27rem]:col-start-2 @min-[27rem]:row-start-1">{pkg.version}</span>
										<div class="col-start-2 row-span-2 row-start-1 flex justify-end @min-[27rem]:col-start-3 @min-[27rem]:row-span-1">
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

<Modal bind:open={() => extToRemove !== null, (v) => { if (!v && !extJob.busy) extToRemove = null; }} title="Remove package">
	<div class="grid gap-4">
		<p class="text-sm">Remove <strong>{extToRemove?.name}</strong> from <strong>PHP {version.version}</strong>?</p>
		{#if extToRemove?.modules?.length}<p class="text-sm text-muted-foreground">This package supplies {extToRemove.modules.join(', ')}.</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" disabled={extJob.busy} onclick={() => (extToRemove = null)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
			<Button disabled={extJob.busy} onclick={() => extToRemove && changePackage(extToRemove, true)} class="bg-destructive text-[11px] tracking-[0.14em] text-background uppercase hover:bg-destructive/80">
				<Trash2 />{extJob.busy ? 'Removing…' : 'Remove package'}
			</Button>
		</div>
	</div>
</Modal>
