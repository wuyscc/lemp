<script lang="ts">
	import EmptyState from '#lib/components/EmptyState.svelte';
	import SitePicker from '#lib/components/SitePicker.svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Switch } from '#lib/components/ui/switch/index.js';
	import type { ColumnDef } from '@tanstack/table-core';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { panelForm } from '#lib/panel-form.svelte.js';
	import { goto, invalidateAll } from '$app/navigation';
	import { page } from '$app/state';
	import { Globe, Pencil, Plus, Save, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import {
		createCronEntry,
		CUSTOM,
		deleteCronEntry,
		describeSchedule,
		KIND_LABEL,
		PRESETS,
		updateCronEntry,
		type CronEntry
	} from '#lib/api/cron.js';
	import { cronSchema, validSchedule } from '#lib/schemas/cron.js';
	import { requestError } from '#lib/errors.js';
	import { runAction } from '#lib/run-action.js';
	import { btn, td } from '#lib/table-classes.js';

	import type { PageData } from './$types';

	let { data }: { data: PageData & NonNullable<Awaited<PageData['request']>['value']> } = $props();
	// svelte-ignore state_referenced_locally
	const cronRules = data.rules!.cron;
	const schema = cronSchema(cronRules);

	function pick(v: string) {
		const u = new URL(page.url.href);
		u.searchParams.set('site', v);
		goto(u);
	}

	let editOpen = $state(false);
	let editing = $state<CronEntry | null>(null);
	let preset = $state(PRESETS[0].value);

	const initial = { schedule: PRESETS[0].value, kind: 'php' as 'php' | 'artisan', script: '', enabled: true };
	const cron = panelForm(schema, {
		initial,
		beforeSubmit: () => Boolean(data.site),
		submit(d) {
			const body = { ...d, script: d.kind === 'artisan' ? '' : d.script };
			return editing ? updateCronEntry(data.site!.id, editing.id, body) : createCronEntry(data.site!.id, body);
		},
		onSuccess() {
			editOpen = false;
		}
	});
	const { form, errors, enhance, submitting, reset } = cron;

	function openEdit(e: CronEntry | null) {
		editing = e;
		const v = e ? { schedule: e.schedule, kind: e.kind, script: e.script, enabled: e.enabled } : initial;
		reset({ data: v });
		preset = PRESETS.some((p) => p.value === v.schedule) ? v.schedule : CUSTOM;
		editOpen = true;
	}
	function onPreset(v: string) {
		preset = v;
		if (v !== CUSTOM) $form.schedule = v;
	}
	const preview = $derived(validSchedule($form.schedule, cronRules) ? describeSchedule($form.schedule) : '');

	let toDelete = $state<CronEntry | null>(null);
	let busy = $state(false);
	let actionError = $state('');
	let toggleError = $state('');

	async function remove() {
		if (!toDelete || !data.site) return;
		const { id: siteId } = data.site;
		const id = toDelete.id;
		actionError = '';
		await runAction(() => deleteCronEntry(siteId, id), {
			busy: (b) => (busy = b),
			onError: (m) => (actionError = m),
			onSuccess: () => (toDelete = null)
		});
	}
	async function toggle(e: CronEntry) {
		if (!data.site) return;
		toggleError = '';
		try {
			await updateCronEntry(data.site.id, e.id, { schedule: e.schedule, kind: e.kind, script: e.script, enabled: !e.enabled });
		} catch (err) {
			toggleError = requestError(err);
		}
		await invalidateAll();
	}
</script>

<PageHeader title="Cron" subtitle="Scheduled PHP scripts per site, run as the web user">
	{#if data.site}<Button onclick={() => openEdit(null)} disabled={data.entries.length >= cronRules.max_entries} class="h-9 {btn}"><Plus />Add job</Button>{/if}
</PageHeader>

{#if data.sites.items.length === 0}
	<EmptyState title="No sites yet" description="Cron jobs belong to a site, so create a site first.">
		{#snippet actions()}<Button href="/sites"><Globe />Go to sites</Button>{/snippet}
	</EmptyState>
{:else}
	<div class="mb-4 flex flex-wrap items-end gap-3 border bg-card p-3">
		<div class="grid min-w-0 flex-1 basis-56 gap-1.5 sm:max-w-sm">
			<label for="cron-site" class="text-xs font-medium text-muted-foreground">Site</label>
			<SitePicker id="cron-site" initial={data.sites} value={data.site?.id ?? ''} selectedLabel={data.site?.domain} onpick={pick} />
		</div>
	</div>

	{#if toggleError}<Alert.Root variant="destructive" class="mb-3">{toggleError}</Alert.Root>{/if}

	{#if data.entries.length === 0}
		<EmptyState title="No cron jobs yet" description={`Add a job to run a command on a schedule for ${data.site?.domain}.`}>
			{#snippet actions()}<Button onclick={() => openEdit(null)}><Plus />Add job</Button>{/snippet}
		</EmptyState>
	{:else}
		{#snippet cronScheduleCell(e: CronEntry)}
			<code class="text-xs">{e.schedule}</code>
			<span class="block text-xs text-muted-foreground">{describeSchedule(e.schedule)}</span>
		{/snippet}
		{#snippet cronCommandCell(e: CronEntry)}
			<code class="text-xs break-all">{e.command}</code> <Chip>{KIND_LABEL[e.kind]}</Chip>
		{/snippet}
		{#snippet cronEnabledCell(e: CronEntry)}
			<Switch bind:checked={() => e.enabled, () => toggle(e)} aria-label="Run {e.command}" />
		{/snippet}
		{#snippet cronActionsCell(e: CronEntry)}
			<span class="inline-flex gap-1">
				<Button variant="outline" size="icon-sm" aria-label="Edit job {e.command}" onclick={() => openEdit(e)}><Pencil /></Button>
				<Button variant="outline" size="icon-sm" aria-label="Delete job {e.command}" onclick={() => { actionError = ''; toDelete = e; }}><Trash2 /></Button>
			</span>
		{/snippet}
		{@const columns: ColumnDef<CronEntry, unknown>[] = [
			{ id: 'schedule', header: 'Schedule', cell: ({ row }) => renderSnippet(cronScheduleCell, row.original) },
			{ id: 'command', header: 'Command', cell: ({ row }) => renderSnippet(cronCommandCell, row.original) },
			{ id: 'enabled', header: 'Enabled', cell: ({ row }) => renderSnippet(cronEnabledCell, row.original) },
			{ id: 'actions', header: 'Actions', meta: { srOnlyHeader: true, cellClass: 'text-right max-md:px-0 max-md:py-1 max-md:text-left' }, cell: ({ row }) => renderSnippet(cronActionsCell, row.original) }
		]}
		<DataTable data={data.entries} {columns} getRowId={(e) => String(e.id)} />
		<p class="pt-3 text-xs text-muted-foreground">{data.entries.length} of {cronRules.max_entries} jobs. Output is discarded; jobs run with the server time zone.</p>
	{/if}
{/if}

<Modal bind:open={editOpen} title={editing ? 'Edit cron job' : 'Add cron job'}>
	<form method="POST" use:enhance novalidate class="grid gap-4">
		<Field id="cj-preset" label="Schedule">
			<NativeSelect id="cj-preset" class="w-full" value={preset} onchange={(e) => onPreset(e.currentTarget.value)}>
				{#each PRESETS as p}<option value={p.value}>{p.label}</option>{/each}
				<option value={CUSTOM}>Custom…</option>
			</NativeSelect>
		</Field>
		{#if preset === CUSTOM}
			<Field id="cj-schedule" label="Cron expression" error={$errors.schedule} hint="Five numeric fields: minute hour day-of-month month day-of-week, e.g. 30 2 * * 1-5. Also @hourly, @daily, @weekly, @monthly, @yearly.">
				<Input id="cj-schedule" bind:value={$form.schedule} autocomplete="off" spellcheck="false" class="font-mono" aria-invalid={$errors.schedule ? 'true' : undefined} aria-describedby="cj-schedule-hint{$errors.schedule ? ' cj-schedule-err' : ''}" />
			</Field>
		{/if}
		<p class="text-xs text-muted-foreground" aria-live="polite">{preview ? `Runs: ${preview}` : ''}</p>
		<Field id="cj-kind" label="Job type">
			<NativeSelect id="cj-kind" class="w-full" bind:value={$form.kind}>
				<option value="php">{KIND_LABEL.php}</option>
				<option value="artisan">{KIND_LABEL.artisan}</option>
			</NativeSelect>
		</Field>
		{#if $form.kind === 'php'}
			<Field id="cj-script" label="Script path" error={$errors.script} hint="Relative to the site folder, e.g. scripts/job.php. Runs as: php <site folder>/<script>.">
				<Input id="cj-script" bind:value={$form.script} autocomplete="off" spellcheck="false" class="font-mono" aria-invalid={$errors.script ? 'true' : undefined} aria-describedby="cj-script-hint{$errors.script ? ' cj-script-err' : ''}" />
			</Field>
		{:else}
			<p class="text-xs text-muted-foreground">Runs <code>php artisan schedule:run</code> in the site folder; schedule it every minute.</p>
		{/if}
		<label class="flex items-center gap-2 text-sm">
			<Checkbox bind:checked={$form.enabled} />
			Enabled
		</label>
		{#if cron.error}<Alert.Root variant="destructive">{cron.error}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (editOpen = false)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$submitting} class={btn}><Save />Save</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => toDelete !== null, (v) => { if (!v) toDelete = null; }} title="Delete cron job">
	<div class="grid gap-4">
		<p class="text-sm">Delete the job <code class="text-xs">{toDelete?.command}</code> ({toDelete?.schedule})?</p>
		{#if actionError}<Alert.Root variant="destructive">{actionError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (toDelete = null)} class={btn}>Cancel</Button>
			<Button disabled={busy} onclick={remove} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><Trash2 />Delete job</Button>
		</div>
	</div>
</Modal>
