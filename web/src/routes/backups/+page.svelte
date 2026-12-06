<script lang="ts">
	import { onMount } from 'svelte';
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { goto, invalidateAll } from '$app/navigation';
	import { page } from '$app/state';
	import { Pencil, Play, Plus, RotateCcw, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import BackupTargets from '#lib/components/BackupTargets.svelte';
	import { api } from '#lib/api.js';
	import { formError, requestError } from '#lib/errors.js';
	import { CUSTOM, PRESETS, describeSchedule } from '#lib/cron.js';
	import { validSchedule } from '#lib/schemas/cron.js';
	import { jobSchema, restoreSchema } from '#lib/schemas/backups.js';
	import { REMOTE_LABEL, STATUS_DOT, STATUS_LABEL, durationText, errorText, sizeText, stamp, type BackupJob, type BackupRun } from '#lib/backups.js';

	let { data } = $props();
	// svelte-ignore state_referenced_locally
	const rules = data.rules!;
	const jobSch = jobSchema(rules.backup, rules.cron);
	const restoreSch = restoreSchema(rules.backup);
	const params = $derived(page.url.searchParams);
	const tab = $derived(params.get('tab') === 'runs' ? 'runs' : params.get('tab') === 'targets' ? 'targets' : 'jobs');

	function go(changes: Record<string, string | null>) {
		const u = new URL(page.url.href);
		for (const [k, v] of Object.entries(changes)) {
			if (v) u.searchParams.set(k, v);
			else u.searchParams.delete(k);
		}
		if (!('page' in changes)) u.searchParams.delete('page');
		goto(u);
	}
	const setTab = (v: string) => go({ tab: v === 'runs' || v === 'targets' ? v : null, status: null, site: null });

	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';
	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const th = 'px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase';
	const td = 'px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5';
	const alert = 'border border-destructive px-3 py-2 text-xs text-destructive';

	// Poll while anything is running so the history shows the outcome.
	const active = $derived(
		data.runs.some((r: BackupRun) => r.status === 'running' || r.restore_status === 'running' || r.remote_status === 'running') ||
			data.jobs.some((j: BackupJob) => j.last_run?.status === 'running' || j.last_run?.remote_status === 'running')
	);
	onMount(() => {
		const t = setInterval(() => {
			if (active) invalidateAll();
		}, 3000);
		return () => clearInterval(t);
	});

	// ---- job dialog ----
	let jobOpen = $state(false);
	let editing = $state<BackupJob | null>(null);
	let jobError = $state('');
	let preset = $state('@daily');
	const initial = { site_id: 0, schedule: '@daily', keep_last: 7, keep_days: 0, databases: [] as string[], encrypted: false, passphrase: '', target_id: null as number | null, keep_local: true, enabled: true };
	const jf = superForm(defaults(initial, zod4(jobSch)), {
		SPA: true,
		dataType: 'json',
		validators: zod4Client(jobSch),
		resetForm: false,
		async onUpdate({ form }) {
			jobError = '';
			if (!form.valid) return;
			try {
				if (editing) await api('PUT', `backups/jobs/${editing.id}`, form.data);
				else await api('POST', 'backups/jobs', form.data);
			} catch (e) {
				jobError = formError(form, e);
				return;
			}
			jobOpen = false;
			await invalidateAll();
		}
	});
	const { form, errors, enhance, submitting, reset } = jf;
	function openJob(j: BackupJob | null) {
		editing = j;
		jobError = '';
		const v = j
			? { site_id: j.site_id, schedule: j.schedule, keep_last: j.keep_last, keep_days: j.keep_days, databases: [...j.databases], encrypted: j.encrypted, passphrase: '', target_id: j.target_id, keep_local: j.keep_local, enabled: j.enabled }
			: { ...initial, site_id: data.sites[0]?.id ?? 0 };
		reset({ data: v });
		preset = PRESETS.some((p) => p.value === v.schedule) ? v.schedule : CUSTOM;
		jobOpen = true;
	}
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
			await api('PUT', `backups/jobs/${j.id}`, {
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
		} catch (e) {
			toggleError = requestError(e);
		}
		await invalidateAll();
	}
	async function runNow(j: BackupJob) {
		toggleError = '';
		try {
			await api('POST', `backups/jobs/${j.id}/run`);
		} catch (e) {
			toggleError = requestError(e);
		}
		await invalidateAll();
	}

	// ---- delete job / run ----
	let jobToDelete = $state<BackupJob | null>(null);
	let runToDelete = $state<BackupRun | null>(null);
	let busy = $state(false);
	let actionError = $state('');
	async function del(path: string, done: () => void) {
		busy = true;
		actionError = '';
		try {
			await api('DELETE', path);
		} catch (e) {
			actionError = requestError(e);
			return;
		} finally {
			busy = false;
		}
		done();
		await invalidateAll();
	}

	// ---- restore ----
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
			try {
				await api('POST', `backups/runs/${restoring.id}/restore`, form.data);
			} catch (e) {
				restoreError = formError(form, e);
				return;
			}
			restoring = null;
			await invalidateAll();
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

<svelte:head><title>Backups · meow</title></svelte:head>

<PageHeader title="Backups" subtitle="Scheduled site and database archives, kept in the helper's root-only directory and optionally copied to S3 or SFTP">
	{#if tab === 'jobs'}<Button onclick={() => openJob(null)} disabled={data.sites.length === 0} class="h-9 {btn}"><Plus />Add job</Button>{/if}
</PageHeader>

<div class="pb-4">
	<SegTabs tabs={[{ value: 'jobs', label: `Jobs (${data.jobs.length})` }, { value: 'runs', label: `Runs (${data.meta.total})` }, { value: 'targets', label: `Targets (${data.targets.length})` }]} bind:value={() => tab, setTab} />
</div>

{#if toggleError}<p role="alert" class="{alert} mb-4">{toggleError}</p>{/if}

{#if tab === 'jobs'}
	{#if data.jobs.length === 0}
		<div class="border bg-card p-8 text-center">
			<p class="text-sm">{data.sites.length === 0 ? 'Create a site first.' : 'No backup jobs yet.'}</p>
			{#if data.sites.length > 0}<Button onclick={() => openJob(null)} class="mt-4 h-9 {btn}"><Plus />Add job</Button>{/if}
		</div>
	{:else}
		<div class="border bg-card">
			<table class="w-full text-sm max-md:block">
				<thead class="border-b max-md:sr-only">
					<tr>
						<th scope="col" class={th}>Site</th>
						<th scope="col" class={th}>Schedule</th>
						<th scope="col" class={th}>Keep</th>
						<th scope="col" class={th}>Last run</th>
						<th scope="col" class={th}>Enabled</th>
						<th scope="col" class={th}><span class="sr-only">Actions</span></th>
					</tr>
				</thead>
				<tbody class="max-md:block">
					{#each data.jobs as j (j.id)}
						<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:p-3">
							<td class="{td} font-medium">
								{j.domain}
								{#if j.databases.length > 0}<span class="block text-xs font-normal text-muted-foreground">+ {j.databases.join(', ')}</span>{/if}
								{#if j.encrypted}<Chip>Encrypted</Chip>{/if}
								{#if j.target_name}<Chip>→ {j.target_name}{j.keep_local ? '' : ' only'}</Chip>{/if}
							</td>
							<td class={td}>
								<code class="text-xs">{j.schedule}</code>
								<span class="block text-xs text-muted-foreground">{describeSchedule(j.schedule)}</span>
								{#if j.next_run}<span class="block text-xs text-muted-foreground">Next {stamp(j.next_run)} UTC</span>{/if}
							</td>
							<td class="{td} text-xs">
								{j.keep_last ? `${j.keep_last} newest` : ''}{j.keep_last && j.keep_days ? ', ' : ''}{j.keep_days ? `${j.keep_days} days` : ''}
							</td>
							<td class={td}>
								{#if j.last_run}
									<span class="inline-flex items-center gap-1.5 text-xs">
										<span class="size-1.5 {STATUS_DOT[j.last_run.status]}" aria-hidden="true"></span>
										{STATUS_LABEL[j.last_run.status]}
									</span>
									<span class="block text-xs text-muted-foreground">
										{stamp(j.last_run.started_at)}{j.last_run.error ? ` · ${errorText(j.last_run.error, rules.backup.error_labels)}` : ''}
									</span>
									{#if j.last_run.remote_status === 'failed'}<span class="block text-xs text-destructive">Upload failed · {errorText(j.last_run.remote_error, rules.backup.error_labels)}</span>{/if}
								{:else}
									<span class="text-xs text-muted-foreground">Never</span>
								{/if}
							</td>
							<td class={td}>
								<button type="button" role="switch" aria-checked={j.enabled} aria-label="{j.enabled ? 'Disable' : 'Enable'} backups for {j.domain}" onclick={() => toggle(j)} class="inline-flex items-center gap-1.5 text-xs">
									<span class="size-1.5 {j.enabled ? 'bg-ok' : 'bg-muted-foreground'}" aria-hidden="true"></span>
									{j.enabled ? 'On' : 'Off'}
								</button>
							</td>
							<td class="px-3 py-2 text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
								<span class="inline-flex gap-1">
									<Button variant="outline" size="icon-sm" aria-label="Run backup of {j.domain} now" disabled={j.last_run?.status === 'running'} onclick={() => runNow(j)}><Play /></Button>
									<Button variant="outline" size="icon-sm" aria-label="Edit backup job for {j.domain}" onclick={() => openJob(j)}><Pencil /></Button>
									<Button variant="outline" size="icon-sm" aria-label="Delete backup job for {j.domain}" onclick={() => { actionError = ''; jobToDelete = j; }}><Trash2 /></Button>
								</span>
							</td>
						</tr>
					{/each}
				</tbody>
			</table>
		</div>
	{/if}
{:else if tab === 'runs'}
	<div class="flex flex-wrap items-end gap-3 pb-4">
		<div class="grid gap-1.5">
			<label for="f-site" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Site</label>
			<select id="f-site" class="{sel} w-48" value={params.get('site') ?? ''} onchange={(e) => go({ site: e.currentTarget.value || null })}>
				<option value="">All</option>
				{#each data.sites as s}<option value={String(s.id)}>{s.domain}</option>{/each}
			</select>
		</div>
		<div class="grid gap-1.5">
			<label for="f-status" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Status</label>
			<select id="f-status" class="{sel} w-36" value={params.get('status') ?? ''} onchange={(e) => go({ status: e.currentTarget.value || null })}>
				<option value="">All</option>
				<option value="ok">OK</option>
				<option value="failed">Failed</option>
				<option value="running">Running</option>
			</select>
		</div>
	</div>
	{#if data.runs.length === 0}
		<div class="border bg-card p-8 text-center text-sm">No backup runs{params.get('status') || params.get('site') ? ' match' : ' yet'}.</div>
	{:else}
		<div class="border bg-card">
			<table class="w-full text-sm max-md:block">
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
					{#each data.runs as r (r.id)}
						<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:p-3">
							<td class="{td} font-medium">
								{r.domain}
								<Chip>{r.source === 'schedule' ? 'Scheduled' : 'Manual'}</Chip>
								{#if r.encrypted}<Chip>Encrypted</Chip>{/if}
							</td>
							<td class={td}>
								<span class="inline-flex items-center gap-1.5 text-xs">
									<span class="size-1.5 {STATUS_DOT[r.status]}" aria-hidden="true"></span>
									{STATUS_LABEL[r.status]}
								</span>
								{#if r.error}<span class="block text-xs text-destructive">{errorText(r.error, rules.backup.error_labels)}</span>{/if}
							</td>
							<td class="{td} text-muted-foreground"><time datetime={r.started_at}>{stamp(r.started_at)}</time></td>
							<td class="{td} tabular-nums">{r.status === 'ok' ? sizeText(r.size) : '—'}</td>
							<td class="{td} tabular-nums">{r.finished_at ? durationText(r.duration_ms) : '—'}</td>
							<td class={td}>
								{#if r.remote_status}
									<span class="text-xs {r.remote_status === 'failed' ? 'text-destructive' : ''}">
										{r.remote_status === 'failed' ? `${REMOTE_LABEL.failed} · ${errorText(r.remote_error, rules.backup.error_labels)}` : REMOTE_LABEL[r.remote_status]}
									</span>
									<span class="block text-xs text-muted-foreground">{r.target_name}{r.local_present ? '' : ' · remote only'}</span>
								{:else}<span class="text-xs text-muted-foreground">—</span>{/if}
							</td>
							<td class={td}>
								{#if r.restore_status}
									<span class="text-xs {r.restore_status === 'failed' ? 'text-destructive' : ''}">
										{r.restore_status === 'running' ? 'Restoring…' : r.restore_status === 'ok' ? 'Restored' : errorText(r.restore_error, rules.backup.error_labels)}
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
			</table>
		</div>
		<nav aria-label="Pagination" class="flex items-center justify-between gap-3 pt-3 text-xs text-muted-foreground">
			<span>{data.meta.total} {data.meta.total === 1 ? 'run' : 'runs'} · page {data.meta.page} of {Math.max(data.meta.total_pages, 1)}</span>
			<span class="flex gap-2">
				<Button variant="outline" size="sm" disabled={data.meta.page <= 1} onclick={() => go({ page: String(data.meta.page - 1) })}>Previous</Button>
				<Button variant="outline" size="sm" disabled={data.meta.page >= data.meta.total_pages} onclick={() => go({ page: String(data.meta.page + 1) })}>Next</Button>
			</span>
		</nav>
	{/if}
{:else}
	<BackupTargets targets={data.targets} rules={rules.backup} />
{/if}

<Modal bind:open={jobOpen} title={editing ? `Edit backup job · ${editing.domain}` : 'Add backup job'}>
	<form method="POST" use:enhance novalidate class="grid gap-4">
		<Field id="job-site" label="Site" error={$errors.site_id}>
			<select id="job-site" class={sel} disabled={editing !== null} bind:value={$form.site_id} aria-invalid={$errors.site_id ? 'true' : undefined}>
				{#each data.sites as s}<option value={s.id}>{s.domain}</option>{/each}
			</select>
		</Field>
		<Field id="job-preset" label="Schedule" error={$errors.schedule} hint={preview}>
			<select id="job-preset" class={sel} value={preset} onchange={(e) => onPreset(e.currentTarget.value)}>
				{#each PRESETS as p}<option value={p.value}>{p.label}</option>{/each}
				<option value={CUSTOM}>Custom…</option>
			</select>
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
		<fieldset class="grid gap-2">
			<legend class="pb-1 text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Include databases</legend>
			{#each data.databases as name}
				<label class="flex items-center gap-2 text-sm">
					<input type="checkbox" class="size-4 accent-primary" checked={$form.databases.includes(name)} onchange={(e) => toggleDb(name, e.currentTarget.checked)} />
					{name}
				</label>
			{:else}
				<p class="text-xs text-muted-foreground">No databases registered.</p>
			{/each}
		</fieldset>
		<Field id="job-target" label="Remote target" error={$errors.target_id} hint={data.targets.length === 0 ? 'Add a target on the Targets tab to copy archives off this server.' : 'Every successful archive is uploaded after it is created. Requires encryption.'}>
			<select id="job-target" class={sel} bind:value={$form.target_id} onchange={onTarget} disabled={data.targets.length === 0 && $form.target_id === null}>
				<option value={null}>None (local only)</option>
				{#each data.targets as t}<option value={t.id}>{t.name}</option>{/each}
			</select>
		</Field>
		{#if $form.target_id !== null}
			<label class="flex items-center gap-2 text-sm">
				<input type="checkbox" class="size-4 accent-primary" bind:checked={$form.keep_local} />
				Keep the local copy (otherwise it is deleted after a verified upload)
			</label>
		{/if}
		<label class="flex items-center gap-2 text-sm">
			<input type="checkbox" class="size-4 accent-primary" disabled={$form.target_id !== null} bind:checked={$form.encrypted} />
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
			<input type="checkbox" class="size-4 accent-primary" bind:checked={$form.enabled} />
			Enabled
		</label>
		{#if jobError}<p role="alert" class={alert}>{jobError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (jobOpen = false)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$submitting} class={btn}>{editing ? 'Save job' : 'Add job'}</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => jobToDelete !== null, (v) => { if (!v) jobToDelete = null; }} title="Delete backup job">
	<div class="grid gap-4">
		<p class="text-sm">Delete the schedule for <strong>{jobToDelete?.domain}</strong>? Existing archives and run history are kept.</p>
		{#if actionError}<p role="alert" class={alert}>{actionError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (jobToDelete = null)} class={btn}>Cancel</Button>
			<Button disabled={busy} onclick={() => jobToDelete && del(`backups/jobs/${jobToDelete.id}`, () => (jobToDelete = null))} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><Trash2 />Delete job</Button>
		</div>
	</div>
</Modal>

<Modal bind:open={() => runToDelete !== null, (v) => { if (!v) runToDelete = null; }} title="Delete backup">
	<div class="grid gap-4">
		<p class="text-sm">Permanently delete the archive of <strong>{runToDelete?.domain}</strong> from {runToDelete ? stamp(runToDelete.started_at) : ''}{runToDelete?.remote_status === 'ok' ? ` (the local file and the copy on ${runToDelete.target_name})` : ''} and its history entry.</p>
		{#if actionError}<p role="alert" class={alert}>{actionError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (runToDelete = null)} class={btn}>Cancel</Button>
			<Button disabled={busy} onclick={() => runToDelete && del(`backups/runs/${runToDelete.id}`, () => (runToDelete = null))} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><Trash2 />Delete backup</Button>
		</div>
	</div>
</Modal>

<Modal bind:open={() => restoring !== null, (v) => { if (!v) restoring = null; }} title="Restore backup">
	<form method="POST" use:rEnhance novalidate class="grid gap-4">
		<p role="alert" class={alert}>
			Restoring overwrites current files of <strong>{restoring?.domain}</strong> with the archived versions (files created since stay) and replaces the contents of the selected databases.
		</p>
		<fieldset class="grid gap-2">
			<legend class="pb-1 text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Restore</legend>
			<label class="flex items-center gap-2 text-sm"><input type="checkbox" class="size-4 accent-primary" bind:checked={$rForm.files} />Site files</label>
			<label class="flex items-center gap-2 text-sm {restoring?.databases.length ? '' : 'text-muted-foreground'}">
				<input type="checkbox" class="size-4 accent-primary" disabled={!restoring?.databases.length} bind:checked={$rForm.db} />
				Databases{restoring?.databases.length ? ` (${restoring.databases.join(', ')})` : ' (none in this archive)'}
			</label>
			{#if $rErrors.files}<p class="text-xs text-destructive">{$rErrors.files[0]}</p>{/if}
		</fieldset>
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
