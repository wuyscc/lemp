<script lang="ts">
	import { defaults, setError, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { invalidateAll } from '$app/navigation';
	import { ListChecks, Pencil, Plus, ShieldCheck, Trash2, X } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Textarea } from '#lib/components/ui/textarea/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import { ApiError, api } from '#lib/api.js';
	import { dbFormError, requestError } from '#lib/databases.js';
	import { targetBody, targetSchema, type TargetForm } from '#lib/schemas/backups.js';
	import { TARGET_LABEL, errorText, type BackupTarget, type TargetTest, type TargetType } from '#lib/backups.js';

	let { targets }: { targets: BackupTarget[] } = $props();

	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';
	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const th = 'px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase';
	const td = 'px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5';
	const alert = 'border border-destructive px-3 py-2 text-xs text-destructive';
	const notice = 'border px-3 py-2 text-xs';

	let open = $state(false);
	let editing = $state<BackupTarget | null>(null);
	let formError = $state('');
	let testing = $state(false);
	let result = $state<{ ok: boolean; text: string } | null>(null);
	let fingerprint = $state(''); // an unpinned sftp host key awaiting the admin's decision

	const initial: TargetForm = {
		name: '', type: 's3', endpoint: '', region: '', bucket: '', prefix: '', access_key: '', secret_key: '', path_style: false, insecure: false,
		host: '', port: 22, user: '', auth: 'password', password: '', private_key: '', dir: '', host_key: ''
	};

	/** The API reports config.<field> / secrets.<field>; the form is flat. */
	function formError_(form: Parameters<typeof dbFormError>[0], e: unknown): string {
		if (e instanceof ApiError) {
			e = new ApiError(e.status, e.code, e.message, e.fields.map((f) => ({ ...f, field: f.field.replace(/^(config|secrets)\./, '') })));
		}
		return dbFormError(form, e);
	}

	const tf = superForm(defaults(initial, zod4(targetSchema)), {
		SPA: true,
		dataType: 'json',
		validators: zod4Client(targetSchema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			if (!form.valid) return;
			const d = form.data;
			// Credentials are write-only: required for a new target, optional (keep) when editing the same type.
			const secret = d.type === 's3' ? 'secret_key' : d.auth === 'password' ? 'password' : 'private_key';
			if ((!editing || editing.type !== d.type) && !d[secret]) {
				setError(form, secret, 'is required');
				return;
			}
			try {
				if (editing) await api('PUT', `backup-targets/${editing.id}`, targetBody(d));
				else await api('POST', 'backup-targets', targetBody(d));
			} catch (e) {
				formError = formError_(form, e);
				return;
			}
			open = false;
			await invalidateAll();
		}
	});
	const { form, errors, enhance, submitting, reset } = tf;

	function openTarget(t: BackupTarget | null) {
		editing = t;
		formError = '';
		result = null;
		const c = t?.config;
		reset({
			data: t
				? {
						...initial, name: t.name, type: t.type, endpoint: c?.endpoint ?? '', region: c?.region ?? '', bucket: c?.bucket ?? '', prefix: c?.prefix ?? '',
						access_key: c?.access_key ?? '', path_style: c?.path_style ?? false, insecure: c?.insecure ?? false, host: c?.host ?? '', port: c?.port || 22,
						user: c?.user ?? '', dir: c?.dir ?? '', host_key: c?.host_key ?? ''
					}
				: { ...initial }
		});
		open = true;
	}

	function fail(token: string) {
		result = { ok: false, text: errorText(token) };
	}

	/**
	 * Tests the form's settings (saved credentials are used where the secret fields are empty).
	 * An sftp target without a pinned key is only probed: the server's fingerprint comes back for the admin to confirm.
	 */
	async function test() {
		result = null;
		formError = '';
		const probeOnly = $form.type === 'sftp' && !$form.host_key;
		if (!targetSchema.safeParse(probeOnly ? { ...$form, host_key: 'SHA256:' + 'A'.repeat(43) } : $form).success) {
			result = { ok: false, text: 'Fix the highlighted fields first.' };
			await tf.validateForm({ update: true });
			return;
		}
		await send(targetBody($form), editing?.id);
	}

	async function send(body: Record<string, unknown>, id?: number) {
		testing = true;
		try {
			const r = await api<TargetTest>('POST', 'backup-targets/test', id ? { ...body, id } : body);
			if (r.error) fail(r.error);
			else if (r.fingerprint && !r.pinned && $form.type === 'sftp') fingerprint = r.fingerprint;
			else result = { ok: r.ok, text: 'Connection works: a test file was written and removed.' };
		} catch (e) {
			formError = e instanceof ApiError ? `${e.message}${e.fields.length ? ': ' : ''}${e.fields.map((f) => `${f.field} ${f.message}`).join('; ')}` : requestError(e);
		} finally {
			testing = false;
		}
	}

	async function trust() {
		$form.host_key = fingerprint;
		fingerprint = '';
		await test();
	}

	// ---- list actions ----
	let rowResult = $state<{ id: number; ok: boolean; text: string } | null>(null);
	async function testSaved(t: BackupTarget) {
		rowResult = null;
		try {
			const r = await api<TargetTest>('POST', 'backup-targets/test', { id: t.id, type: t.type, config: t.config });
			rowResult = r.error ? { id: t.id, ok: false, text: errorText(r.error) } : { id: t.id, ok: r.ok, text: 'Connection works' };
		} catch (e) {
			rowResult = { id: t.id, ok: false, text: requestError(e) };
		}
	}

	let toDelete = $state<BackupTarget | null>(null);
	let busy = $state(false);
	let delError = $state('');
	async function del() {
		if (!toDelete) return;
		busy = true;
		delError = '';
		try {
			await api('DELETE', `backup-targets/${toDelete.id}`);
		} catch (e) {
			delError = requestError(e);
			return;
		} finally {
			busy = false;
		}
		toDelete = null;
		await invalidateAll();
	}

	const where = (t: BackupTarget) =>
		t.type === 's3' ? `${t.config.endpoint}/${t.config.bucket}${t.config.prefix ? '/' + t.config.prefix : ''}` : `${t.config.user}@${t.config.host}:${t.config.dir}`;
	const secretLabel = $derived(editing && editing.type === $form.type ? 'Leave empty to keep the stored credential.' : 'Stored sealed on the server and never shown again.');
</script>

{#if targets.length === 0}
	<div class="border bg-card p-8 text-center">
		<p class="text-sm">No remote targets yet. Archives stay in the local backup directory until you add one.</p>
		<Button onclick={() => openTarget(null)} class="mt-4 h-9 {btn}"><Plus />Add target</Button>
	</div>
{:else}
	<div class="flex justify-end pb-3"><Button onclick={() => openTarget(null)} class="h-9 {btn}"><Plus />Add target</Button></div>
	<div class="border bg-card">
		<table class="w-full text-sm max-md:block">
			<thead class="border-b max-md:sr-only">
				<tr>
					<th scope="col" class={th}>Name</th>
					<th scope="col" class={th}>Type</th>
					<th scope="col" class={th}>Location</th>
					<th scope="col" class={th}>Used by</th>
					<th scope="col" class={th}><span class="sr-only">Actions</span></th>
				</tr>
			</thead>
			<tbody class="max-md:block">
				{#each targets as t (t.id)}
					<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:p-3">
						<td class="{td} font-medium">
							{t.name}
							{#if rowResult?.id === t.id}<span class="block text-xs font-normal {rowResult.ok ? 'text-ok' : 'text-destructive'}" role="status">{rowResult.text}</span>{/if}
						</td>
						<td class={td}><Chip>{TARGET_LABEL[t.type]}</Chip></td>
						<td class="{td} text-xs break-all"><code>{where(t)}</code></td>
						<td class="{td} text-xs">{t.jobs} {t.jobs === 1 ? 'job' : 'jobs'} · {t.remote_copies} {t.remote_copies === 1 ? 'copy' : 'copies'}</td>
						<td class="px-3 py-2 text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
							<span class="inline-flex gap-1">
								<Button variant="outline" size="icon-sm" aria-label="Test connection to {t.name}" onclick={() => testSaved(t)}><ListChecks /></Button>
								<Button variant="outline" size="icon-sm" aria-label="Edit target {t.name}" onclick={() => openTarget(t)}><Pencil /></Button>
								<Button variant="outline" size="icon-sm" aria-label="Delete target {t.name}" onclick={() => { delError = ''; toDelete = t; }}><Trash2 /></Button>
							</span>
						</td>
					</tr>
				{/each}
			</tbody>
		</table>
	</div>
{/if}

<Modal bind:open title={editing ? `Edit target · ${editing.name}` : 'Add target'}>
	<form method="POST" use:enhance novalidate class="grid gap-4">
		<Field id="tg-name" label="Name" error={$errors.name}>
			<Input id="tg-name" bind:value={$form.name} autocomplete="off" aria-invalid={$errors.name ? 'true' : undefined} />
		</Field>
		<Field id="tg-type" label="Type" error={$errors.type}>
			<select id="tg-type" class={sel} disabled={editing !== null && (editing.jobs > 0 || editing.remote_copies > 0)} bind:value={$form.type} onchange={() => { result = null; }}>
				{#each Object.entries(TARGET_LABEL) as [v, l]}<option value={v as TargetType}>{l}</option>{/each}
			</select>
		</Field>

		{#if $form.type === 's3'}
			<Field id="tg-endpoint" label="Endpoint" error={$errors.endpoint} hint="Host or host:port, e.g. s3.eu-central-1.amazonaws.com or minio.lan:9000. No https://.">
				<Input id="tg-endpoint" bind:value={$form.endpoint} spellcheck="false" autocomplete="off" aria-invalid={$errors.endpoint ? 'true' : undefined} />
			</Field>
			<div class="grid grid-cols-2 gap-4">
				<Field id="tg-bucket" label="Bucket" error={$errors.bucket}>
					<Input id="tg-bucket" bind:value={$form.bucket} spellcheck="false" autocomplete="off" aria-invalid={$errors.bucket ? 'true' : undefined} />
				</Field>
				<Field id="tg-region" label="Region" error={$errors.region} hint="Optional.">
					<Input id="tg-region" bind:value={$form.region} spellcheck="false" autocomplete="off" aria-invalid={$errors.region ? 'true' : undefined} />
				</Field>
			</div>
			<Field id="tg-prefix" label="Prefix" error={$errors.prefix} hint="Optional folder inside the bucket, e.g. lemp/server1.">
				<Input id="tg-prefix" bind:value={$form.prefix} spellcheck="false" autocomplete="off" aria-invalid={$errors.prefix ? 'true' : undefined} />
			</Field>
			<div class="grid grid-cols-2 gap-4">
				<Field id="tg-ak" label="Access key" error={$errors.access_key}>
					<Input id="tg-ak" bind:value={$form.access_key} spellcheck="false" autocomplete="off" aria-invalid={$errors.access_key ? 'true' : undefined} />
				</Field>
				<Field id="tg-sk" label="Secret key" error={$errors.secret_key} hint={secretLabel}>
					<Input id="tg-sk" type="password" bind:value={$form.secret_key} autocomplete="new-password" aria-invalid={$errors.secret_key ? 'true' : undefined} />
				</Field>
			</div>
			<label class="flex items-center gap-2 text-sm"><input type="checkbox" class="size-4 accent-primary" bind:checked={$form.path_style} />Path-style addressing (MinIO and most self-hosted S3)</label>
			<label class="flex items-center gap-2 text-sm"><input type="checkbox" class="size-4 accent-primary" bind:checked={$form.insecure} />Allow plain HTTP (development only; credentials travel unencrypted)</label>
			{#if $form.insecure}<p role="alert" class={alert}>TLS is turned off for this target. Use this only for a local MinIO test server.</p>{/if}
		{:else}
			<div class="grid grid-cols-[1fr_6rem] gap-4">
				<Field id="tg-host" label="Host" error={$errors.host}>
					<Input id="tg-host" bind:value={$form.host} spellcheck="false" autocomplete="off" aria-invalid={$errors.host ? 'true' : undefined} />
				</Field>
				<Field id="tg-port" label="Port" error={$errors.port}>
					<Input id="tg-port" type="number" min="1" max="65535" bind:value={$form.port} aria-invalid={$errors.port ? 'true' : undefined} />
				</Field>
			</div>
			<div class="grid grid-cols-2 gap-4">
				<Field id="tg-user" label="User" error={$errors.user}>
					<Input id="tg-user" bind:value={$form.user} spellcheck="false" autocomplete="off" aria-invalid={$errors.user ? 'true' : undefined} />
				</Field>
				<Field id="tg-dir" label="Remote directory" error={$errors.dir} hint="Created if missing.">
					<Input id="tg-dir" bind:value={$form.dir} spellcheck="false" autocomplete="off" placeholder="/srv/backups/lemp" aria-invalid={$errors.dir ? 'true' : undefined} />
				</Field>
			</div>
			<Field id="tg-auth" label="Authentication">
				<select id="tg-auth" class={sel} bind:value={$form.auth}>
					<option value="password">Password</option>
					<option value="key">Private key</option>
				</select>
			</Field>
			{#if $form.auth === 'password'}
				<Field id="tg-pw" label="Password" error={$errors.password} hint={secretLabel}>
					<Input id="tg-pw" type="password" bind:value={$form.password} autocomplete="new-password" aria-invalid={$errors.password ? 'true' : undefined} />
				</Field>
			{:else}
				<Field id="tg-key" label="Private key (PEM)" error={$errors.private_key} hint={secretLabel}>
					<Textarea id="tg-key" bind:value={$form.private_key} spellcheck="false" autocomplete="off" rows={5} class="font-mono text-xs" aria-invalid={$errors.private_key ? 'true' : undefined} />
				</Field>
			{/if}
			<Field id="tg-hk" label="Pinned host key" error={$errors.host_key} hint="SSH connections are only made to a server presenting exactly this key. Test the connection to see and trust it.">
				<div class="flex gap-2">
					<Input id="tg-hk" readonly value={$form.host_key} placeholder="Not pinned yet" class="font-mono text-xs" aria-invalid={$errors.host_key ? 'true' : undefined} />
					{#if $form.host_key}
						<Button variant="outline" size="icon" aria-label="Clear pinned host key" onclick={() => { $form.host_key = ''; result = null; }}><X /></Button>
					{/if}
				</div>
			</Field>
		{/if}

		{#if result}<p role="status" class="{notice} {result.ok ? 'border-ok text-ok' : 'border-destructive text-destructive'}">{result.text}</p>{/if}
		{#if formError}<p role="alert" class={alert}>{formError}</p>{/if}
		<div class="flex flex-wrap justify-end gap-2">
			<Button variant="outline" onclick={() => (open = false)} class={btn}>Cancel</Button>
			<Button variant="outline" disabled={testing} onclick={test} class={btn}><ListChecks />{testing ? 'Testing…' : 'Test connection'}</Button>
			<Button type="submit" disabled={$submitting} class={btn}>{editing ? 'Save target' : 'Add target'}</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => fingerprint !== '', (v) => { if (!v) fingerprint = ''; }} title="Trust this host key?">
	<div class="grid gap-4">
		<p class="text-sm">
			<strong>{$form.host}</strong> presented this SSH host key. Compare it with the fingerprint your server reports (for example
			<code class="text-xs">ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub</code>) before trusting it. No credentials were sent.
		</p>
		<code class="block border bg-background p-3 text-xs break-all" data-testid="fingerprint">{fingerprint}</code>
		<p class="text-xs text-muted-foreground">Backups will only ever connect to a server with exactly this key. A different key is refused until you pin a new one.</p>
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (fingerprint = '')} class={btn}>Do not trust</Button>
			<Button onclick={trust} class={btn}><ShieldCheck />Trust and pin</Button>
		</div>
	</div>
</Modal>

<Modal bind:open={() => toDelete !== null, (v) => { if (!v) toDelete = null; }} title="Delete target">
	<div class="grid gap-4">
		<p class="text-sm">Delete the target <strong>{toDelete?.name}</strong>? Its stored credentials are removed. Nothing on the remote is touched.</p>
		{#if toDelete && (toDelete.jobs > 0 || toDelete.remote_copies > 0)}
			<p role="alert" class={alert}>It is still used by {toDelete.jobs} job(s) and holds {toDelete.remote_copies} remote copy(ies). Remove those first.</p>
		{/if}
		{#if delError}<p role="alert" class={alert}>{delError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (toDelete = null)} class={btn}>Cancel</Button>
			<Button disabled={busy} onclick={del} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><Trash2 />Delete target</Button>
		</div>
	</div>
</Modal>
