<script lang="ts">
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { invalidateAll } from '$app/navigation';
	import { Plus, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import VersionForm from './VersionForm.svelte';
	import HelperUnavailable from '#lib/components/HelperUnavailable.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import { installPhpVersion, removePhpVersion, setDefaultPhpVersion } from '#lib/api/php.js';
	import { STATE_LABEL } from '#lib/api/tools.js';
	import { requestError } from '#lib/errors.js';
	import { createJobPoller, type JobPollResult } from '#lib/jobs.svelte.js';
	import { toast } from '#lib/toast.svelte.js';

	let { data } = $props();
	let selectedVer = $state('');
	let busy = $state(false);
	let actionError = $state('');
	let jobLabel = $state('');
	let toRemove = $state<string | null>(null);
	let removeError = $state('');
	let forceTarget = $state<string | null>(null);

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

	async function handleInstall() {
		if (!selectedVer || busy) return;
		const ver = selectedVer;
		busy = true;
		actionError = '';
		forceTarget = null;
		try {
			const res = await installPhpVersion(ver);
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

<svelte:head><title>PHP · meow</title></svelte:head>

<PageHeader title="PHP" subtitle="Manage PHP versions, extensions, and global php.ini overrides">
	{#if (data.available_versions?.length ?? 0) > 0}
		<div class="flex items-center gap-2">
			<label for="install-php-ver" class="sr-only">PHP version to install</label>
			<NativeSelect
				id="install-php-ver"
				bind:value={selectedVer}
				disabled={busy}
				class="h-9 border bg-card px-2.5 text-xs focus:outline-none"
			>
				{#each data.available_versions ?? [] as v (v)}
					<option value={v}>PHP {v}</option>
				{/each}
			</NativeSelect>
			<Button type="button" disabled={busy || !selectedVer} onclick={handleInstall} class="h-9 text-[11px] tracking-[0.14em] uppercase">
				<Plus />Install PHP
			</Button>
		</div>
	{/if}
</PageHeader>

{#if actionError}
	<div role="alert" class="mb-4 flex flex-wrap items-center justify-between gap-2 border border-destructive bg-card px-3 py-2 text-xs text-destructive">
		<p>{actionError}</p>
		{#if forceTarget}
			<Button type="button" size="sm" disabled={busy} onclick={() => forceTarget && handleRemove(forceTarget, true)} class="h-7 bg-destructive text-[10px] tracking-[0.12em] text-background uppercase hover:bg-destructive/80">
				<Trash2 class="size-3" />Remove anyway (force)
			</Button>
		{/if}
	</div>
{/if}

{#if jobState !== null}
	<div class="mb-4 border bg-card p-3 text-xs">
		<div class="mb-1.5 flex items-center justify-between text-[10px] tracking-[0.14em] text-muted-foreground uppercase">
			<span>{jobLabel}</span>
			<span class={jobState === 'ok' ? 'text-ok' : jobState === 'failed' || jobState === 'timeout' ? 'text-destructive' : ''}>{STATE_LABEL[jobState]}</span>
		</div>
		{#if poller.output}
			<pre class="max-h-48 overflow-auto whitespace-pre-wrap break-all font-mono text-[11px] text-muted-foreground">{poller.output}</pre>
		{/if}
	</div>
{/if}

{#if data.error}
	<HelperUnavailable />
{:else if data.versions.length === 0}
	<div class="border bg-card p-8 text-center text-sm">No PHP versions are installed.</div>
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
			<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{removeError}</p>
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
