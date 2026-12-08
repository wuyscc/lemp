<script lang="ts">
	import { FieldSet, FieldLegend } from '#lib/components/ui/field/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { Table } from '#lib/components/ui/table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { untrack } from 'svelte';
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { invalidateAll } from '$app/navigation';
	import { page } from '$app/state';
	import { RotateCcw, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import type { Meta } from '#lib/api/client.js';
	import { formError, requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.svelte.js';
	import { restoreSchema } from '#lib/schemas/backups.js';
	import {
		deleteBackupRun,
		durationText,
		errorText,
		REMOTE_LABEL,
		restoreBackupRun,
		sizeText,
		stamp,
		STATUS_LABEL,
		type BackupRun
	} from '#lib/api/backups.js';
	import { RUN_STATUS_DOT } from '#lib/status.js';
	import type { BackupRules } from '#lib/api/rules.js';
	import type { Site } from '#lib/api/sites.js';

	let {
		runs,
		sites,
		meta,
		backupRules,
		ongo
	}: {
		runs: BackupRun[];
		sites: Site[];
		meta: Meta;
		backupRules: BackupRules;
		ongo: (changes: Record<string, string | null>) => void;
	} = $props();

	const params = $derived(page.url.searchParams);
	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const th = 'px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase';
	const td = 'px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5';
	const alert = 'border border-destructive px-3 py-2 text-xs text-destructive';

	const boot = untrack(() => backupRules);
	const restoreSch = restoreSchema(boot);

	let runToDelete = $state<BackupRun | null>(null);
	let busy = $state(false);
	let actionError = $state('');
	async function deleteRun() {
		if (!runToDelete) return;
		const domain = runToDelete.domain;
		busy = true;
		actionError = '';
		try {
			await deleteBackupRun(runToDelete.id);
		} catch (e) {
			actionError = requestError(e);
			toast.error(actionError);
			return;
		} finally {
			busy = false;
		}
		runToDelete = null;
		await invalidateAll();
		toast.success(`Deleted backup run for ${domain}`);
	}

	let restoring = $state<BackupRun | null>(null);
	let confirm = $state('');
	let restoreError = $state('');
	const rf = superForm(defaults({ files: true, db: false, passphrase: '' }, zod4(restoreSch)), {
		SPA: true,
		dataType: 'json',
		validators: zod4Client(restoreSch),
		resetForm: false,
		async onUpdate({ form }) {
			restoreError = '';
			if (!form.valid || !restoring || confirm !== restoring.domain) return;
			const domain = restoring.domain;
			try {
				await restoreBackupRun(restoring.id, form.data);
			} catch (e) {
				restoreError = formError(form, e);
				return;
			}
			restoring = null;
			await invalidateAll();
			toast.success(`Restore started for ${domain}`);
		}
	});
	const { form: rForm, errors: rErrors, enhance: rEnhance, submitting: rSubmitting, reset: rReset } = rf;
	function openRestore(r: BackupRun) {
		restoring = r;
		confirm = '';
		restoreError = '';
		rReset({ data: { files: true, db: r.databases.length > 0, passphrase: '' } });
	}
</script>

<div class="flex flex-wrap items-end gap-3 pb-4">
	<div class="grid gap-1.5">
		<label for="f-site" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Site</label>
		<NativeSelect id="f-site" class="w-48" value={params.get('site') ?? ''} onchange={(e) => ongo({ site: e.currentTarget.value || null })}>
			<option value="">All</option>
			{#each sites as s}<option value={String(s.id)}>{s.domain}</option>{/each}
		</NativeSelect>
	</div>
	<div class="grid gap-1.5">
		<label for="f-status" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Status</label>
		<NativeSelect id="f-status" class="w-36" value={params.get('status') ?? ''} onchange={(e) => ongo({ status: e.currentTarget.value || null })}>
			<option value="">All</option>
			<option value="ok">OK</option>
			<option value="failed">Failed</option>
			<option value="running">Running</option>
		</NativeSelect>
	</div>
</div>

{#if runs.length === 0}
	<div class="border bg-card p-8 text-center text-sm">No backup runs{params.get('status') || params.get('site') ? ' match' : ' yet'}.</div>
{:else}
	<div class="border bg-card">
		<Table class="w-full text-sm max-md:block">
			<thead class="border-b max-md:sr-only">
				<tr>
					<th scope="col" class={th}>Site</th>
					<th scope="col" class={th}>Status</th>
					<th scope="col" class={th}>Started</th>
					<th scope="col" class={th}>Size</th>
					<th scope="col" class={th}>Duration</th>
					<th scope="col" class={th}>Remote</th>
					<th scope="col" class={th}>Restore</th>
					<th scope="col" class={th}><span class="sr-only">Actions</span></th>
				</tr>
			</thead>
			<tbody class="max-md:block">
				{#each runs as r (r.id)}
					<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:p-3">
						<td class="{td} font-medium">
							{r.domain}
							<Chip>{r.source === 'schedule' ? 'Scheduled' : 'Manual'}</Chip>
							{#if r.encrypted}<Chip>Encrypted</Chip>{/if}
						</td>
						<td class={td}>
							<span class="inline-flex items-center gap-1.5 text-xs">
								<span class="size-1.5 {RUN_STATUS_DOT[r.status]}" aria-hidden="true"></span>
								{STATUS_LABEL[r.status]}
							</span>
							{#if r.error}<span class="block text-xs text-destructive">{errorText(r.error, backupRules.error_labels)}</span>{/if}
						</td>
						<td class="{td} text-muted-foreground"><time datetime={r.started_at}>{stamp(r.started_at)}</time></td>
						<td class="{td} tabular-nums">{r.status === 'ok' ? sizeText(r.size) : '—'}</td>
						<td class="{td} tabular-nums">{r.finished_at ? durationText(r.duration_ms) : '—'}</td>
						<td class={td}>
							{#if r.remote_status}
								<span class="text-xs {r.remote_status === 'failed' ? 'text-destructive' : ''}">
									{r.remote_status === 'failed' ? `${REMOTE_LABEL.failed} · ${errorText(r.remote_error, backupRules.error_labels)}` : REMOTE_LABEL[r.remote_status]}
								</span>
								<span class="block text-xs text-muted-foreground">{r.target_name}{r.local_present ? '' : ' · remote only'}</span>
							{:else}<span class="text-xs text-muted-foreground">—</span>{/if}
						</td>
						<td class={td}>
							{#if r.restore_status}
								<span class="text-xs {r.restore_status === 'failed' ? 'text-destructive' : ''}">
									{r.restore_status === 'running' ? 'Restoring…' : r.restore_status === 'ok' ? 'Restored' : errorText(r.restore_error, backupRules.error_labels)}
								</span>
							{:else}<span class="text-xs text-muted-foreground">—</span>{/if}
						</td>
						<td class="px-3 py-2 text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
							<span class="inline-flex gap-1">
								{#if r.status === 'ok' && r.archive_id}
									<Button variant="outline" size="icon-sm" aria-label="Restore {r.domain} backup from {stamp(r.started_at)}" disabled={r.restore_status === 'running'} onclick={() => openRestore(r)}><RotateCcw /></Button>
								{/if}
								<Button variant="outline" size="icon-sm" aria-label="Delete backup run of {r.domain} from {stamp(r.started_at)}" disabled={r.status === 'running'} onclick={() => { actionError = ''; runToDelete = r; }}><Trash2 /></Button>
							</span>
						</td>
					</tr>
				{/each}
			</tbody>
		</Table>
	</div>
	<nav aria-label="Pagination" class="flex items-center justify-between gap-3 pt-3 text-xs text-muted-foreground">
		<span>{meta.total} {meta.total === 1 ? 'run' : 'runs'} · page {meta.page} of {Math.max(meta.total_pages, 1)}</span>
		<span class="flex gap-2">
			<Button variant="outline" size="sm" disabled={meta.page <= 1} onclick={() => ongo({ page: String(meta.page - 1) })}>Previous</Button>
			<Button variant="outline" size="sm" disabled={meta.page >= meta.total_pages} onclick={() => ongo({ page: String(meta.page + 1) })}>Next</Button>
		</span>
	</nav>
{/if}

<Modal bind:open={() => runToDelete !== null, (v) => { if (!v) runToDelete = null; }} title="Delete backup">
	<div class="grid gap-4">
		<p class="text-sm">Permanently delete the archive of <strong>{runToDelete?.domain}</strong> from {runToDelete ? stamp(runToDelete.started_at) : ''}{runToDelete?.remote_status === 'ok' ? ` (the local file and the copy on ${runToDelete.target_name})` : ''} and its history entry.</p>
		{#if actionError}<p role="alert" class={alert}>{actionError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (runToDelete = null)} class={btn}>Cancel</Button>
			<Button disabled={busy} onclick={deleteRun} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><Trash2 />Delete backup</Button>
		</div>
	</div>
</Modal>

<Modal bind:open={() => restoring !== null, (v) => { if (!v) restoring = null; }} title="Restore backup">
	<form method="POST" use:rEnhance novalidate class="grid gap-4">
		<p role="alert" class={alert}>
			Restoring overwrites current files of <strong>{restoring?.domain}</strong> with the archived versions (files created since stay) and replaces the contents of the selected databases.
		</p>
		<FieldSet class="gap-2">
			<FieldLegend variant="label" class="mb-1.5 text-muted-foreground uppercase tracking-[0.14em] data-[variant=label]:text-[10px]">Restore</FieldLegend>
			<label class="flex items-center gap-2 text-sm"><Checkbox bind:checked={$rForm.files} />Site files</label>
			<label class="flex items-center gap-2 text-sm {restoring?.databases.length ? '' : 'text-muted-foreground'}">
				<Checkbox disabled={!restoring?.databases.length} bind:checked={$rForm.db} />
				Databases{restoring?.databases.length ? ` (${restoring.databases.join(', ')})` : ' (none in this archive)'}
			</label>
			{#if $rErrors.files}<p class="text-xs text-destructive">{$rErrors.files[0]}</p>{/if}
		</FieldSet>
		{#if restoring?.encrypted}
			<Field id="rs-pass" label="Passphrase" error={$rErrors.passphrase} hint="Leave empty to use the job's stored passphrase.">
				<Input id="rs-pass" type="password" bind:value={$rForm.passphrase} autocomplete="off" />
			</Field>
		{/if}
		<Field id="rs-confirm" label="Type the domain to confirm">
			<Input id="rs-confirm" bind:value={confirm} autocomplete="off" spellcheck="false" placeholder={restoring?.domain} />
		</Field>
		{#if restoreError}<p role="alert" class={alert}>{restoreError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (restoring = null)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$rSubmitting || confirm !== restoring?.domain} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><RotateCcw />Restore</Button>
		</div>
	</form>
</Modal>
