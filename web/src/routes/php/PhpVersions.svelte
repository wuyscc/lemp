<script lang="ts">
	import EmptyState from '#lib/components/EmptyState.svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { invalidateAll } from '$app/navigation';
	import { Plus, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import VersionForm from './VersionForm.svelte';
	import HelperUnavailable from '#lib/components/HelperUnavailable.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import LoadingPlaceholder from '#lib/components/LoadingPlaceholder.svelte';
	import { installPhpVersion, listLegacyPhpVersions, removePhpVersion, setDefaultPhpVersion, type LegacyPhpVersion } from '#lib/api/php.js';
	import { STATE_LABEL } from '#lib/api/tools.js';
	import { requestError } from '#lib/errors.js';
	import { createJobPoller, type JobPollResult } from '#lib/jobs.svelte.js';
	import { toast } from '#lib/toast.js';

	import type { PageData } from './$types';

	let { data }: { data: PageData & NonNullable<Awaited<PageData['request']>['value']> } = $props();
	let selectedVer = $state('');
	let busy = $state(false);
	let actionError = $state('');
	let jobLabel = $state('');
	let toRemove = $state<string | null>(null);
	let removeError = $state('');
	let forceTarget = $state<string | null>(null);
	let legacyOpen = $state(false);
	let legacyVersions = $state<LegacyPhpVersion[]>([]);
	let legacyVersion = $state('');
	const legacyEol = $derived(legacyVersions.find((version) => version.version === legacyVersion)?.eol);
	let legacyAcknowledged = $state(false);
	let legacyBusy = $state(false);
	let legacyError = $state('');
	let legacyLoad = 0;

	const poller = createJobPoller();
	const jobState = $derived(poller.job?.state ?? (poller.running ? 'running' : null));

	$effect(() => {
		const avail = data.available_versions ?? [];
		if (avail.length > 0 && !avail.includes(selectedVer)) selectedVer = avail[0];
		else if (avail.length === 0) selectedVer = '';
	});

	async function pollJob(jobId: string, label: string): Promise<JobPollResult> {
		jobLabel = label;
		const result = await poller.start(jobId);
		switch (result.kind) {
			case 'ok':
				try {
					await invalidateAll();
				} catch (e) {
					actionError = `Could not refresh PHP versions. ${requestError(e)}`;
				}
				break;
			case 'failed':
			case 'timeout':
				actionError = `${label} ${STATE_LABEL[result.kind].toLowerCase()}`;
				break;
			case 'gone':
				actionError = 'Job no longer exists';
				break;
			case 'error':
				actionError = result.message;
				break;
		}
		return result;
	}

	async function loadLegacyVersions() {
		const request = ++legacyLoad;
		legacyOpen = true;
		legacyBusy = true;
		legacyError = '';
		legacyVersions = [];
		legacyVersion = '';
		legacyAcknowledged = false;
		try {
			const versions = await listLegacyPhpVersions();
			if (request !== legacyLoad) return;
			legacyVersions = versions;
		} catch (e) {
			if (request !== legacyLoad) return;
			legacyError = requestError(e);
		} finally {
			if (request === legacyLoad) legacyBusy = false;
		}
	}

	function closeLegacyPicker() {
		legacyOpen = false;
		legacyLoad++;
	}

	async function handleInstall(ver: string, allowEol = false) {
		if (!ver || busy) return;
		if (allowEol) {
			if (!legacyAcknowledged || !legacyVersions.some((v) => v.version === ver)) return;
			closeLegacyPicker();
		}
		busy = true;
		actionError = '';
		forceTarget = null;
		try {
			const res = await installPhpVersion(ver, allowEol);
			const result = await pollJob(res.job, `Install PHP ${ver}`);
			if (result.kind === 'cancelled') return;
			if (result.kind === 'ok') toast.success(`PHP ${ver} installed`);
			else toast.error(actionError || `Failed to install PHP ${ver}`);
		} catch (e) {
			actionError = requestError(e);
			toast.error(actionError);
		} finally {
			busy = false;
		}
	}

	function promptRemove(ver: string) {
		removeError = '';
		forceTarget = null;
		toRemove = ver;
	}

	async function handleRemove(ver: string, force = false) {
		if (busy) return;
		busy = true;
		actionError = '';
		removeError = '';
		if (force) forceTarget = null;
		try {
			const res = await removePhpVersion(ver, force);
			toRemove = null;
			const result = await pollJob(res.job, `Remove PHP ${ver}`);
			if (result.kind === 'cancelled') return;
			if (result.kind === 'ok') {
				toast.success(`PHP ${ver} removed`);
			} else {
				if (!force && result.kind === 'failed' && result.status.error_code === 'php_in_use') forceTarget = ver;
				toast.error(actionError || `Failed to remove PHP ${ver}`);
			}
		} catch (e) {
			const msg = requestError(e);
			if (toRemove !== null) removeError = msg;
			else actionError = msg;
			toast.error(msg);
		} finally {
			busy = false;
		}
	}

	async function handleDefault(ver: string) {
		if (busy) return;
		busy = true;
		actionError = '';
		forceTarget = null;
		try {
			await setDefaultPhpVersion(ver);
			await invalidateAll();
			toast.success(`PHP ${ver} set as default`);
		} catch (e) {
			actionError = requestError(e);
			toast.error(actionError);
		} finally {
			busy = false;
		}
	}
</script>

<PageHeader title="PHP" subtitle="Manage PHP versions, extensions, and global php.ini overrides">
	{#if (data.available_versions?.length ?? 0) > 0}
		<div class="flex flex-wrap items-center gap-2">
			<label for="install-php-ver" class="sr-only">PHP version to install</label>
			<NativeSelect
				id="install-php-ver"
				bind:value={selectedVer}
				disabled={busy}
				class="min-w-28"
			>
				{#each data.available_versions ?? [] as v (v)}
					<option value={v}>PHP {v}</option>
				{/each}
			</NativeSelect>
			<Button type="button" disabled={busy || !selectedVer} onclick={() => handleInstall(selectedVer)} class="text-xs">
				<Plus />Install PHP
			</Button>
		</div>
	{/if}
	{#if !data.error}
		<Button type="button" variant="outline" disabled={busy} onclick={loadLegacyVersions} class="text-xs">
			Install legacy PHP
		</Button>
	{/if}
</PageHeader>

{#if actionError}
	<Alert.Root variant="destructive" layout="bar" class="mb-4 gap-2 bg-card">
		<p>{actionError}</p>
		{#if forceTarget}
			<Button type="button" size="sm" disabled={busy} onclick={() => forceTarget && handleRemove(forceTarget, true)} class="h-7 bg-destructive text-[10px] tracking-[0.12em] text-background uppercase hover:bg-destructive/80">
				<Trash2 class="size-3" />Remove anyway (force)
			</Button>
		{/if}
	</Alert.Root>
{/if}

{#if jobState !== null}
	<div class="mb-4 border bg-card p-3 text-xs">
		<div class="mb-1.5 flex items-center justify-between text-[10px] tracking-[0.14em] text-muted-foreground uppercase">
			<span>{jobLabel}</span>
			<span class={jobState === 'ok' ? 'text-ok' : jobState === 'failed' || jobState === 'timeout' ? 'text-destructive' : ''}>{STATE_LABEL[jobState]}</span>
		</div>
		{#if poller.output}
			<details open={jobState !== 'ok'}>
				<summary class="cursor-pointer text-muted-foreground">Job output</summary>
				<pre class="mt-2 max-h-48 overflow-auto whitespace-pre-wrap break-all font-mono text-[11px] text-muted-foreground">{poller.output}</pre>
			</details>
		{/if}
	</div>
{/if}

{#if data.error}
	<HelperUnavailable />
{:else if data.versions.length === 0}
	<EmptyState title="No PHP versions installed" description="Install a PHP version on this host to run PHP sites." />
{:else}
	<div class="grid gap-4">
		{#each data.versions as v (v.version)}
			<VersionForm
				version={v}
				limits={data.ini_limits}
				canRemove={data.versions.length > 1}
				{busy}
				onDefault={handleDefault}
				onRemove={promptRemove}
			/>
		{/each}
	</div>
{/if}

<Modal bind:open={() => toRemove !== null, (v) => { if (!v && !busy) { toRemove = null; removeError = ''; forceTarget = null; } }} title="Remove PHP {toRemove ?? ''}">
	<div class="grid gap-4">
		<p class="text-sm">
			Remove <strong>PHP {toRemove}</strong> and its FPM service? Sites still using it will fail unless reassigned.
		</p>
		{#if removeError}
			<Alert.Root variant="destructive">{removeError}</Alert.Root>
		{/if}
		<div class="flex flex-wrap justify-end gap-2">
			<Button variant="outline" disabled={busy} onclick={() => { toRemove = null; removeError = ''; forceTarget = null; }} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
			{#if forceTarget && forceTarget === toRemove}
				<Button disabled={busy} onclick={() => toRemove && handleRemove(toRemove, true)} class="bg-destructive text-[11px] tracking-[0.14em] text-background uppercase hover:bg-destructive/80">
					<Trash2 />{busy ? 'Removing…' : 'Remove anyway (force)'}
				</Button>
			{:else}
				<Button disabled={busy} onclick={() => toRemove && handleRemove(toRemove, false)} class="bg-destructive text-[11px] tracking-[0.14em] text-background uppercase hover:bg-destructive/80">
					<Trash2 />{busy ? 'Removing…' : 'Remove PHP'}
				</Button>
			{/if}
		</div>
	</div>
</Modal>

<Modal bind:open={() => legacyOpen, (open) => { if (!open) closeLegacyPicker(); }}
	title="Install legacy PHP" description="Legacy PHP versions have reached the end of upstream support. Your current default PHP version stays selected.">
	<div class="grid min-h-36 content-start gap-4">
		{#if legacyBusy}
			<LoadingPlaceholder label="Checking PHP repositories" kind="select" />
		{:else if legacyError}
			<Alert.Root variant="destructive">Could not check legacy PHP versions. {legacyError}</Alert.Root>
		{:else if legacyVersions.length === 0}
			<p role="status" class="text-sm text-muted-foreground">No uninstalled legacy PHP versions are available from the configured repositories.</p>
		{:else}
			<div class="grid gap-2">
				<label for="legacy-php-ver" class="text-sm font-medium">Legacy PHP version</label>
				<NativeSelect
					id="legacy-php-ver"
					class="w-full"
					aria-describedby={legacyEol ? 'legacy-php-eol' : undefined}
					value={legacyVersion}
					onchange={(event) => { legacyVersion = event.currentTarget.value; legacyAcknowledged = false; }}
				>
					<option value="" disabled>Select a version</option>
					{#each legacyVersions as v (v.version)}
						<option value={v.version}>PHP {v.version}</option>
					{/each}
				</NativeSelect>
				{#if legacyEol}<p id="legacy-php-eol" class="text-xs text-muted-foreground">Upstream support ended {legacyEol}.</p>{/if}
			</div>
			<label class="flex items-start gap-2 border border-primary/30 bg-primary/5 p-3 text-sm">
				<Checkbox class="mt-0.5 shrink-0" bind:checked={legacyAcknowledged} disabled={!legacyVersion} />
				<span>I understand this version no longer receives upstream security fixes.</span>
			</label>
		{/if}
	</div>
	{#snippet footer()}
		<Button type="button" variant="outline" onclick={closeLegacyPicker}>Cancel</Button>
		{#if legacyError}
			<Button type="button" onclick={loadLegacyVersions}>Retry</Button>
		{:else}
			<Button type="button" disabled={legacyBusy || busy || !legacyVersion || !legacyAcknowledged} onclick={() => handleInstall(legacyVersion, true)}>
				<Plus />Install legacy PHP
			</Button>
		{/if}
	{/snippet}
</Modal>
