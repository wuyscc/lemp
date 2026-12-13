<script lang="ts">
	import EmptyState from '#lib/components/EmptyState.svelte';
	import SitePicker from '#lib/components/SitePicker.svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { FieldSet, FieldLegend } from '#lib/components/ui/field/index.js';
	import { Switch } from '#lib/components/ui/switch/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { untrack } from 'svelte';
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { invalidate } from '$app/navigation';
	import { Pencil, Play, Plus, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import { formError, requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.js';
	import { CUSTOM, PRESETS, describeSchedule } from '#lib/api/cron.js';
	import { validSchedule } from '#lib/schemas/cron.js';
	import { jobSchema } from '#lib/schemas/backups.js';
	import {
		createBackupJob,
		deleteBackupJob,
		errorText,
		runBackupJob,
		stamp,
		STATUS_LABEL,
		updateBackupJob,
		type BackupJob,
		type BackupTarget
	} from '#lib/api/backups.js';
	import { RUN_STATUS_DOT } from '#lib/status.js';
	import type { SystemRules } from '#lib/api/rules.js';
	import type { SiteSelectionPage } from '#lib/site-selection.svelte.js';

	let {
		jobs,
		sites,
		databases,
		targets,
		rules,
		createOpen = $bindable(false)
	}: {
		jobs: BackupJob[];
		sites: SiteSelectionPage;
		databases: string[];
		targets: BackupTarget[];
		rules: SystemRules;
		createOpen?: boolean;
	} = $props();

	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const td = 'max-md:block max-md:px-0 max-md:py-0.5 max-md:wrap-anywhere';

	const boot = untrack(() => rules);
	const jobSch = jobSchema(boot.backup, boot.cron);

	let jobOpen = $state(false);
	let editing = $state<BackupJob | null>(null);
	let jobError = $state('');
	let preset = $state('@daily');
	const initial = { site_id: 0, schedule: '@daily', keep_last: 7, keep_days: 0, databases: [] as string[], encrypted: false, passphrase: '', target_id: null as number | null, keep_local: true, enabled: true };
	const jf = superForm(defaults(initial, zod4(jobSch)), {
		SPA: true,
		invalidateAll: false,
		dataType: 'json',
		validators: zod4Client(jobSch),
		resetForm: false,
		async onUpdate({ form }) {
			jobError = '';
			if (!form.valid) return;
			const wasEditing = editing !== null;
			try {
				if (editing) await updateBackupJob(editing.id, form.data);
				else await createBackupJob(form.data);
			} catch (e) {
				jobError = formError(form, e);
				return;
			}
			jobOpen = false;
			await invalidate('app:backups');
			toast.success(wasEditing ? 'Backup job updated' : 'Backup job created');
		}
	});
	const { form, errors, enhance, submitting, reset } = jf;

	function openJob(j: BackupJob | null) {
		editing = j;
		jobError = '';
		const v = j
			? { site_id: j.site_id, schedule: j.schedule, keep_last: j.keep_last, keep_days: j.keep_days, databases: [...j.databases], encrypted: j.encrypted, passphrase: '', target_id: j.target_id, keep_local: j.keep_local, enabled: j.enabled }
			: { ...initial, site_id: sites.items[0]?.id ?? 0 };
		reset({ data: v });
		preset = PRESETS.some((p) => p.value === v.schedule) ? v.schedule : CUSTOM;
		jobOpen = true;
	}
	$effect(() => {
		if (createOpen) {
			untrack(() => {
				openJob(null);
				createOpen = false;
			});
		}
	});

	function onPreset(v: string) {
		preset = v;
		if (v !== CUSTOM) $form.schedule = v;
	}
	const preview = $derived(validSchedule($form.schedule, rules.cron) ? describeSchedule($form.schedule) : '');
	// Remote targets need an encrypted archive (the passphrase stays on the server).
	function onTarget() {
		if ($form.target_id !== null) $form.encrypted = true;
		else $form.keep_local = true;
	}
	function toggleDb(name: string, on: boolean) {
		$form.databases = on ? [...$form.databases, name] : $form.databases.filter((d) => d !== name);
	}

	let toggleError = $state('');
	async function toggle(j: BackupJob) {
		toggleError = '';
		try {
			await updateBackupJob(j.id, {
				site_id: j.site_id,
				schedule: j.schedule,
				keep_last: j.keep_last,
				keep_days: j.keep_days,
				databases: j.databases,
				encrypted: j.encrypted,
				passphrase: '',
				target_id: j.target_id,
				keep_local: j.keep_local,
				enabled: !j.enabled
			});
			toast.success(`${j.enabled ? 'Disabled' : 'Enabled'} backup job for ${j.domain}`);
		} catch (e) {
			toggleError = requestError(e);
			toast.error(toggleError);
		}
		await invalidate('app:backups');
	}
	async function runNow(j: BackupJob) {
		toggleError = '';
		try {
			await runBackupJob(j.id);
			toast.success(`Backup started for ${j.domain}`);
		} catch (e) {
			toggleError = requestError(e);
			toast.error(toggleError);
		}
		await invalidate('app:backups');
	}

	let jobToDelete = $state<BackupJob | null>(null);
	let busy = $state(false);
	let actionError = $state('');
	async function deleteJob() {
		if (!jobToDelete) return;
		const domain = jobToDelete.domain;
		busy = true;
		actionError = '';
		try {
			await deleteBackupJob(jobToDelete.id);
		} catch (e) {
			actionError = requestError(e);
			toast.error(actionError);
			return;
		} finally {
			busy = false;
		}
		jobToDelete = null;
		await invalidate('app:backups');
		toast.success(`Deleted backup job for ${domain}`);
	}
</script>

{#if toggleError}<Alert.Root variant="destructive" class="mb-4">{toggleError}</Alert.Root>{/if}

{#if jobs.length === 0}
	{#if sites.items.length === 0}
		<EmptyState title="No sites yet" description="Backup jobs belong to a site, so create a site first.">
			{#snippet actions()}<Button href="/sites">Go to sites</Button>{/snippet}
		</EmptyState>
	{:else}
		<EmptyState title="No backup jobs yet" description="Add a job to back up a site's files and database on a schedule.">
			{#snippet actions()}<Button onclick={() => openJob(null)}><Plus />Add job</Button>{/snippet}
		</EmptyState>
	{/if}
{:else}
	<div class="border bg-card">
		<Table.Root class="max-md:block">
			<Table.Header class="max-md:sr-only">
				<Table.Row>
					<Table.Head>Site</Table.Head>
					<Table.Head>Schedule</Table.Head>
					<Table.Head>Keep</Table.Head>
					<Table.Head>Last run</Table.Head>
					<Table.Head>Enabled</Table.Head>
					<Table.Head><span class="sr-only">Actions</span></Table.Head>
				</Table.Row>
			</Table.Header>
			<Table.Body class="max-md:block">
				{#each jobs as j (j.id)}
					<Table.Row class="max-md:block max-md:p-3">
						<Table.Cell class="{td} font-medium">
							{j.domain}
							{#if j.databases.length > 0}<span class="block text-xs font-normal text-muted-foreground">+ {j.databases.join(', ')}</span>{/if}
							{#if j.encrypted}<Chip>Encrypted</Chip>{/if}
							{#if j.target_name}<Chip>→ {j.target_name}{j.keep_local ? '' : ' only'}</Chip>{/if}
						</Table.Cell>
						<Table.Cell class={td}>
							<code class="text-xs">{j.schedule}</code>
							<span class="block text-xs text-muted-foreground">{describeSchedule(j.schedule)}</span>
							{#if j.next_run}<span class="block text-xs text-muted-foreground">Next {stamp(j.next_run)} UTC</span>{/if}
						</Table.Cell>
						<Table.Cell class="{td} text-xs">
							{j.keep_last ? `${j.keep_last} newest` : ''}{j.keep_last && j.keep_days ? ', ' : ''}{j.keep_days ? `${j.keep_days} days` : ''}
						</Table.Cell>
						<Table.Cell class={td}>
							{#if j.last_run}
								<span class="inline-flex items-center gap-1.5 text-xs">
									<span class="size-1.5 {RUN_STATUS_DOT[j.last_run.status]}" aria-hidden="true"></span>
									{STATUS_LABEL[j.last_run.status]}
								</span>
								<span class="block text-xs text-muted-foreground">
									{stamp(j.last_run.started_at)}{j.last_run.error ? ` · ${errorText(j.last_run.error, rules.backup.error_labels)}` : ''}
								</span>
								{#if j.last_run.remote_status === 'failed'}<span class="block text-xs text-destructive">Upload failed · {errorText(j.last_run.remote_error, rules.backup.error_labels)}</span>{/if}
							{:else}
								<span class="text-xs text-muted-foreground">Never</span>
							{/if}
						</Table.Cell>
						<Table.Cell class={td}>
							<Switch bind:checked={() => j.enabled, () => toggle(j)} aria-label="Backups for {j.domain}" />
						</Table.Cell>
						<Table.Cell class="text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
							<span class="inline-flex gap-1">
								<Button variant="outline" size="icon-sm" aria-label="Run backup of {j.domain} now" disabled={j.last_run?.status === 'running'} onclick={() => runNow(j)}><Play /></Button>
								<Button variant="outline" size="icon-sm" aria-label="Edit backup job for {j.domain}" onclick={() => openJob(j)}><Pencil /></Button>
								<Button variant="outline" size="icon-sm" aria-label="Delete backup job for {j.domain}" onclick={() => { actionError = ''; jobToDelete = j; }}><Trash2 /></Button>
							</span>
						</Table.Cell>
					</Table.Row>
				{/each}
			</Table.Body>
		</Table.Root>
	</div>
{/if}

<Modal bind:open={jobOpen} title={editing ? `Edit backup job · ${editing.domain}` : 'Add backup job'}>
	<form method="POST" use:enhance novalidate class="grid gap-4">
		<Field id="job-site" label="Site" error={$errors.site_id}>
			<SitePicker id="job-site" initial={sites} value={$form.site_id} onpick={(v) => ($form.site_id = Number(v))} disabled={editing !== null} selectedLabel={editing?.domain} invalid={!!$errors.site_id} />
		</Field>
		<Field id="job-preset" label="Schedule" error={$errors.schedule} hint={preview}>
			<NativeSelect id="job-preset" class="w-full" value={preset} onchange={(e) => onPreset(e.currentTarget.value)}>
				{#each PRESETS as p}<option value={p.value}>{p.label}</option>{/each}
				<option value={CUSTOM}>Custom…</option>
			</NativeSelect>
			{#if preset === CUSTOM}
				<Input id="job-schedule" bind:value={$form.schedule} spellcheck="false" autocomplete="off" aria-label="Cron expression" aria-invalid={$errors.schedule ? 'true' : undefined} />
			{/if}
		</Field>
		<div class="grid grid-cols-2 gap-4">
			<Field id="job-last" label="Keep newest" error={$errors.keep_last} hint="0 = no count limit">
				<Input id="job-last" type="number" min="0" max="365" bind:value={$form.keep_last} aria-invalid={$errors.keep_last ? 'true' : undefined} />
			</Field>
			<Field id="job-days" label="Keep days" error={$errors.keep_days} hint="0 = no age limit">
				<Input id="job-days" type="number" min="0" max="3650" bind:value={$form.keep_days} aria-invalid={$errors.keep_days ? 'true' : undefined} />
			</Field>
		</div>
		<FieldSet class="gap-2">
			<FieldLegend variant="label" class="mb-1.5 text-muted-foreground uppercase tracking-[0.14em] data-[variant=label]:text-[10px]">Include databases</FieldLegend>
			{#each databases as name}
				<label class="flex items-center gap-2 text-sm">
					<Checkbox checked={$form.databases.includes(name)} onCheckedChange={(checked) => toggleDb(name, checked)} />
					{name}
				</label>
			{:else}
				<p class="text-xs text-muted-foreground">No databases registered.</p>
			{/each}
		</FieldSet>
		<Field id="job-target" label="Remote target" error={$errors.target_id} hint={targets.length === 0 ? 'Add a target on the Targets tab to copy archives off this server.' : 'Every successful archive is uploaded after it is created. Requires encryption.'}>
			<NativeSelect id="job-target" class="w-full" bind:value={$form.target_id} onchange={onTarget} disabled={targets.length === 0 && $form.target_id === null}>
				<option value={null}>None (local only)</option>
				{#each targets as t}<option value={t.id}>{t.name}</option>{/each}
				{#if editing && editing.target_id !== null && !targets.some((t) => t.id === editing?.target_id)}<option value={editing.target_id}>{editing.target_name}</option>{/if}
			</NativeSelect>
		</Field>
		{#if $form.target_id !== null}
			<label class="flex items-center gap-2 text-sm">
				<Checkbox bind:checked={$form.keep_local} />
				Keep the local copy (otherwise it is deleted after a verified upload)
			</label>
		{/if}
		<label class="flex items-center gap-2 text-sm">
			<Checkbox disabled={$form.target_id !== null} bind:checked={$form.encrypted} />
			Encrypt archives (age passphrase)
		</label>
		{#if $errors.encrypted}<p class="text-xs text-destructive">{$errors.encrypted[0]}</p>{/if}
		{#if $form.encrypted}
			<Field
				id="job-pass"
				label={editing?.encrypted ? 'New passphrase' : 'Passphrase'}
				error={$errors.passphrase}
				hint="{editing?.encrypted ? 'Leave empty to keep the current one. ' : ''}12-128 characters. Stored sealed with a key file on the server; keep your own copy, it is needed to restore elsewhere."
			>
				<Input id="job-pass" type="password" bind:value={$form.passphrase} autocomplete="new-password" aria-invalid={$errors.passphrase ? 'true' : undefined} />
			</Field>
		{/if}
		<label class="flex items-center gap-2 text-sm">
			<Checkbox bind:checked={$form.enabled} />
			Enabled
		</label>
		{#if jobError}<Alert.Root variant="destructive">{jobError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (jobOpen = false)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$submitting} class={btn}>{editing ? 'Save job' : 'Add job'}</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => jobToDelete !== null, (v) => { if (!v) jobToDelete = null; }} title="Delete backup job">
	<div class="grid gap-4">
		<p class="text-sm">Delete the schedule for <strong>{jobToDelete?.domain}</strong>? Existing archives and run history are kept.</p>
		{#if actionError}<Alert.Root variant="destructive">{actionError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (jobToDelete = null)} class={btn}>Cancel</Button>
			<Button disabled={busy} onclick={deleteJob} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><Trash2 />Delete job</Button>
		</div>
	</div>
</Modal>
