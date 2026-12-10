<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { onMount } from 'svelte';
	import { defaults, setError, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { ChevronDown, Plus, Save, Star, Trash2, X } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Skeleton } from '#lib/components/ui/skeleton/index.js';
	import IniFields from '#lib/components/IniFields.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import { ApiError } from '#lib/api/client.js';
	import { requestError } from '#lib/errors.js';
	import { createJobPoller } from '#lib/jobs.svelte.js';
	import { toast } from '#lib/toast.js';
	import { iniFromApi, iniSchema, iniToApi } from '#lib/schemas/php.js';
	import { addPhpExtensions, listPhpExtensions, removePhpExtension, updatePhpIni, getPhpInfo, type PhpInfo } from '#lib/api/php.js';
	import { STATE_LABEL } from '#lib/api/tools.js';

	const QUICK_EXTENSIONS = ['redis', 'imagick', 'intl', 'gd', 'mbstring', 'curl', 'xml', 'zip', 'bcmath', 'soap', 'sqlite3', 'opcache'] as const;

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

	let extensions = $state<string[] | null>(null);
	let extError = $state('');
	let extInput = $state('');
	let extFilter = $state('');
	let extBusy = $state(false);
	let extToRemove = $state<string | null>(null);

	const extPoller = createJobPoller();
	const extJobState = $derived(extPoller.job?.state ?? (extPoller.running ? 'running' : null));

	const filteredExtensions = $derived.by(() => {
		if (extensions === null) return null;
		const q = extFilter.trim().toLowerCase();
		return q ? extensions.filter((e) => e.toLowerCase().includes(q)) : extensions;
	});

	async function loadExtensions() {
		try {
			extensions = await listPhpExtensions(version.version);
			extError = '';
		} catch (e) {
			extError = requestError(e);
			if (extensions === null) extensions = [];
		}
	}

	onMount(loadExtensions);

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

	async function installExtensions(list: string[]) {
		const cleaned = [...new Set(list.map((s) => s.trim().toLowerCase()).filter(Boolean))];
		if (cleaned.length === 0 || extBusy) return;
		extBusy = true;
		extError = '';
		try {
			const res = await addPhpExtensions(version.version, cleaned);
			extInput = '';
			const outcome = await pollExtJob(res.job);
			if (outcome === 'cancelled') return;
			if (outcome === 'ok') toast.success(`Installed ${cleaned.join(', ')} for PHP ${version.version}`);
			else toast.error(extError || `Failed to install ${cleaned.join(', ')}`);
		} catch (e) {
			extError = requestError(e);
			toast.error(extError);
		} finally {
			extBusy = false;
		}
	}

	async function removeExt(ext: string) {
		if (extBusy) return;
		extBusy = true;
		extError = '';
		try {
			const res = await removePhpExtension(version.version, ext);
			extToRemove = null;
			const outcome = await pollExtJob(res.job);
			if (outcome === 'cancelled') return;
			if (outcome === 'ok') toast.success(`Removed ${ext} from PHP ${version.version}`);
			else toast.error(extError || `Failed to remove ${ext}`);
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
			saved = true;
			toast.success(`Saved PHP ${version.version} settings`);
		}
	});
</script>

<section class="border bg-card" aria-labelledby="php-{version.version}-title">
	<div class="flex flex-wrap items-center justify-between gap-2 px-4 py-2.5">
		<h2 id="php-{version.version}-title" class="min-w-0">
			<button type="button" aria-expanded={expanded} aria-controls="php-{version.version}-settings"
				class="flex flex-wrap items-center gap-2 py-1 text-left text-sm font-medium focus-visible:outline-2 focus-visible:outline-ring"
				onclick={() => (expanded = !expanded)}>
				<ChevronDown class="size-4 shrink-0 text-muted-foreground {expanded ? 'rotate-180' : ''}" aria-hidden="true" />
				<span>PHP {version.version}</span>
				{#if version.default}
					<span class="border border-primary/40 bg-primary/10 px-1.5 py-0.5 text-xs text-primary">Default</span>
				{/if}
				<span class="text-xs font-normal text-muted-foreground">{version.fpm_service}</span>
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
		<div class="grid border-t xl:grid-cols-[minmax(24rem,2fr)_minmax(0,3fr)]">
			<form method="POST" use:enhance novalidate class="grid content-start gap-4 p-4">
				<h3 class="text-sm font-semibold">PHP settings</h3>
				<p class="text-xs text-muted-foreground">Leave a field blank to use its default.</p>
				<IniFields {current} bind:ini={$form} errors={$errors as never} {limits} prefix="php{version.version}" />
				{#if formError}<Alert.Root variant="destructive">{formError}</Alert.Root>{/if}
				<div class="flex items-center gap-3">
					<Button type="submit" disabled={$submitting} class="text-xs"><Save />Save settings</Button>
					{#if saved}<span role="status" class="text-xs text-ok">Saved</span>{/if}
				</div>
			</form>

			<div class="grid min-w-0 content-start gap-3 border-t p-4 xl:border-t-0 xl:border-l">
				<div class="flex items-center justify-between gap-2">
					<h3 class="text-sm font-semibold">Extensions</h3>
					{#if extensions !== null}
						<span class="text-xs text-muted-foreground tabular-nums">
							{extFilter.trim() ? `${filteredExtensions?.length ?? 0} of ${extensions.length}` : extensions.length} loaded
						</span>
					{/if}
				</div>

				{#if extError}<Alert.Root variant="destructive">{extError}</Alert.Root>{/if}
				{#if extJobState !== null}
					<div class="border bg-background p-2.5 text-xs">
						<div class="mb-1 flex items-center justify-between text-[10px] tracking-[0.12em] text-muted-foreground uppercase">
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

				{#if extensions === null}
					<div class="flex flex-wrap gap-1.5" aria-busy="true" aria-label="Loading PHP {version.version} extensions">
						{#each [0, 1, 2, 3, 4, 5, 6, 7] as i (i)}
							<Skeleton class="h-6 w-16" />
						{/each}
					</div>
				{:else if extensions.length === 0}
					<p class="text-xs text-muted-foreground">No extensions reported.</p>
				{:else}
					<div>
						<label for="php-{version.version}-ext-filter" class="sr-only">Filter PHP {version.version} extensions</label>
						<Input
							id="php-{version.version}-ext-filter"
							type="search"
							bind:value={extFilter}
							placeholder="Filter loaded extensions…"
							autocomplete="off"
							spellcheck="false"
							class="h-8 max-w-xs text-xs"
						/>
					</div>
					{#if (filteredExtensions?.length ?? 0) === 0}
						<p class="text-xs text-muted-foreground">No extensions match "{extFilter.trim()}".</p>
					{:else}
						<div class="flex flex-wrap gap-1.5">
							{#each filteredExtensions ?? [] as ext (ext)}
								<span class="inline-flex items-center gap-1 border bg-background px-2 py-0.5 text-xs">
									<span>{ext}</span>
									<button
										type="button"
										disabled={extBusy}
										onclick={() => (extToRemove = ext)}
										aria-label="Remove {ext}"
										class="text-muted-foreground transition-colors hover:text-destructive disabled:opacity-50"
									>
										<X class="size-3" />
									</button>
								</span>
							{/each}
						</div>
					{/if}
				{/if}

				<form
					class="flex flex-wrap items-center gap-2 pt-1"
					onsubmit={(e) => {
						e.preventDefault();
						installExtensions(extInput.split(/[\s,]+/));
					}}
				>
					<label for="php-{version.version}-ext" class="sr-only">Install extensions for PHP {version.version}</label>
					<Input
						id="php-{version.version}-ext"
						bind:value={extInput}
						placeholder="redis, imagick, intl…"
						autocomplete="off"
						spellcheck="false"
						disabled={extBusy}
						class="h-9 max-w-xs flex-1"
					/>
					<Button type="submit" variant="outline" disabled={extBusy || !extInput.trim()} class="text-xs">
						<Plus />{extBusy ? 'Working…' : 'Install'}
					</Button>
				</form>

				<div class="flex flex-wrap items-center gap-1.5">
					<span class="mr-1 text-xs text-muted-foreground">Quick pick</span>
					{#each QUICK_EXTENSIONS as q (q)}
						{@const installed = extensions?.some((e) => e.toLowerCase() === q) ?? false}
						<button
							type="button"
							disabled={extBusy || installed}
							onclick={() => installExtensions([q])}
							class="border px-2 py-0.5 text-[11px] transition-colors {installed
								? 'border-border bg-muted/50 text-muted-foreground opacity-60'
								: 'border-border bg-background hover:border-foreground/40 hover:bg-accent'}"
						>
							{q}
						</button>
					{/each}
				</div>
			</div>
		</div>
	</div>
</section>

<Modal bind:open={() => extToRemove !== null, (v) => { if (!v && !extBusy) extToRemove = null; }} title="Remove extension">
	<div class="grid gap-4">
		<p class="text-sm">Remove extension <strong>{extToRemove}</strong> from <strong>PHP {version.version}</strong>?</p>
		<div class="flex justify-end gap-2">
			<Button variant="outline" disabled={extBusy} onclick={() => (extToRemove = null)} class="text-[11px] tracking-[0.14em] uppercase">Cancel</Button>
			<Button disabled={extBusy} onclick={() => extToRemove && removeExt(extToRemove)} class="bg-destructive text-[11px] tracking-[0.14em] text-background uppercase hover:bg-destructive/80">
				<Trash2 />{extBusy ? 'Removing…' : 'Remove extension'}
			</Button>
		</div>
	</div>
</Modal>
