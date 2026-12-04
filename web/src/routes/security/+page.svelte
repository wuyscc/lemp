<script lang="ts">
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { goto, invalidateAll } from '$app/navigation';
	import { page } from '$app/state';
	import { Check, Copy, Plus, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import TwoFactorCard from '#lib/components/TwoFactorCard.svelte';
	import { api } from '#lib/api.js';
	import { dbFormError, requestError } from '#lib/databases.js';
	import { stamp } from '#lib/backups.js';
	import { tokenSchema } from '#lib/schemas/security.js';
	import { copyText, EXPIRY_CHOICES, SCOPE_LABEL, statusDot, tokenState, type ApiToken, type CreatedToken, type SessionInfo } from '#lib/security.js';

	let { data } = $props();
	const params = $derived(page.url.searchParams);

	function go(changes: Record<string, string | null>) {
		const u = new URL(page.url.href);
		for (const [k, v] of Object.entries(changes)) {
			if (v) u.searchParams.set(k, v);
			else u.searchParams.delete(k);
		}
		if (!('page' in changes)) u.searchParams.delete('page');
		goto(u);
	}
	const setTab = (v: string) => go({ tab: v === 'audit' || v === 'tokens' ? v : null, q: null, user: null, method: null, status: null, from: null, to: null });

	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';
	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const th = 'px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase';
	const td = 'px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5';
	const alert = 'border border-destructive px-3 py-2 text-xs text-destructive';

	let actionError = $state('');
	const filtered = $derived([...params.keys()].some((k) => k !== 'tab' && k !== 'page'));

	// ---- sessions ----
	async function revokeSession(s: SessionInfo) {
		actionError = '';
		try {
			await api('DELETE', `security/sessions/${s.id}`);
		} catch (e) {
			actionError = requestError(e);
		}
		await invalidateAll();
	}

	// ---- audit filters ----
	let filtersKey = $derived(page.url.search);
	let q = $state('');
	let user = $state('');
	$effect(() => {
		filtersKey;
		q = params.get('q') ?? '';
		user = params.get('user') ?? '';
	});
	const applyText = (e: SubmitEvent) => {
		e.preventDefault();
		go({ q: q.trim() || null, user: user.trim() || null });
	};

	// ---- tokens ----
	let createOpen = $state(false);
	let createError = $state('');
	let created = $state<CreatedToken | null>(null);
	let copied = $state(false);
	let copyFailed = $state(false);
	const initial = { name: '', scope: 'read' as 'read' | 'write', expires_in_days: 90 };
	const tf = superForm(defaults(initial, zod4(tokenSchema)), {
		SPA: true,
		dataType: 'json',
		validators: zod4Client(tokenSchema),
		resetForm: false,
		async onUpdate({ form }) {
			createError = '';
			if (!form.valid) return;
			try {
				created = await api<CreatedToken>('POST', 'security/tokens', form.data);
			} catch (e) {
				createError = dbFormError(form, e);
				return;
			}
			copied = copyFailed = false;
			createOpen = false;
			await invalidateAll();
		}
	});
	const { form, errors, enhance, submitting, reset } = tf;
	function openCreate() {
		createError = '';
		reset({ data: initial });
		createOpen = true;
	}
	async function copyToken() {
		copied = await copyText(created!.token);
		copyFailed = !copied;
	}

	let toRevoke = $state<ApiToken | null>(null);
	let busy = $state(false);
	async function revoke() {
		busy = true;
		actionError = '';
		try {
			await api('DELETE', `security/tokens/${toRevoke!.id}`);
		} catch (e) {
			actionError = requestError(e);
			return;
		} finally {
			busy = false;
		}
		toRevoke = null;
		await invalidateAll();
	}
</script>

<svelte:head><title>Security · meow-lemp</title></svelte:head>

<PageHeader title="Security" subtitle="Two-factor sign-in, sessions, API tokens and an audit trail of every change">
	{#if data.tab === 'tokens'}<Button onclick={openCreate} class="h-9 {btn}"><Plus />Create token</Button>{/if}
</PageHeader>

<div class="pb-4">
	<SegTabs tabs={[{ value: 'overview', label: 'Overview' }, { value: 'audit', label: 'Audit log' }, { value: 'tokens', label: 'API tokens' }]} bind:value={() => data.tab, setTab} />
</div>

{#if data.tab === 'overview'}
	<div class="grid gap-6 md:grid-cols-2">
		<TwoFactorCard status={data.totp} />

		<Panel title="Active sessions" count={data.sessions.length}>
			{#if actionError}<p role="alert" class="{alert} mb-3">{actionError}</p>{/if}
			<ul class="grid gap-2 text-sm">
				{#each data.sessions as s (s.id)}
					<li class="flex items-center justify-between gap-3">
						<span class="min-w-0">
							<span class="block truncate">{s.ip || 'unknown IP'} {#if s.current}<Chip>This session</Chip>{/if}</span>
							<span class="block text-xs text-muted-foreground">Signed in {stamp(s.created_at)} UTC · expires {stamp(s.expires_at)}</span>
						</span>
						{#if !s.current}
							<Button variant="outline" size="icon-sm" aria-label="Revoke session from {s.ip || 'unknown IP'} signed in {stamp(s.created_at)}" onclick={() => revokeSession(s)}><Trash2 /></Button>
						{/if}
					</li>
				{/each}
			</ul>
		</Panel>

		<Panel title="fail2ban">
			{#if data.fail2ban === null}
				<p role="alert" class="text-xs text-destructive">Could not read fail2ban status.</p>
			{:else if !data.fail2ban.installed}
				<p class="text-xs text-muted-foreground">fail2ban is not installed.</p>
			{:else if !data.fail2ban.running}
				<p class="text-xs text-muted-foreground">fail2ban is installed but not running.</p>
			{:else if data.fail2ban.jails.length === 0}
				<p class="text-xs text-muted-foreground">No jails configured.</p>
			{:else}
				<ul class="grid gap-3 text-sm">
					{#each data.fail2ban.jails as j (j.name)}
						<li>
							<div class="flex items-center justify-between gap-3">
								<span class="font-medium">{j.name}</span>
								<span class="text-xs text-muted-foreground tabular-nums">{j.currently_banned} banned · {j.total_banned} total · {j.currently_failed} failing</span>
							</div>
							{#if j.banned_ips.length > 0}
								<p class="mt-1 flex flex-wrap gap-1">
									{#each j.banned_ips as ip}<Chip>{ip}</Chip>{/each}
									{#if j.ips_truncated}<span class="text-xs text-muted-foreground">and more</span>{/if}
								</p>
							{/if}
						</li>
					{/each}
				</ul>
				{#if data.fail2ban.truncated}<p class="mt-2 text-xs text-muted-foreground">Only the first jails are shown.</p>{/if}
			{/if}
		</Panel>

		<Panel title="Firewall">
			{#if data.firewall === null}
				<p role="alert" class="text-xs text-destructive">Could not read firewall status.</p>
			{:else}
				<ul class="grid gap-3 text-sm">
					{#each data.firewall.backends as b (b.name)}
						<li>
							<div class="flex items-center justify-between gap-3">
								<span class="flex items-center gap-2">
									<span class="size-1.5 {b.active ? 'bg-ok' : 'bg-muted-foreground'}" aria-hidden="true"></span>
									{b.name}
								</span>
								<span class="text-xs text-muted-foreground">{!b.installed ? 'Not installed' : b.active ? 'Active' : 'Inactive'}{b.name === 'nftables' && b.active ? ` · ${b.rules} rules` : ''}</span>
							</div>
							{#if b.ports.length > 0 || b.services.length > 0}
								<p class="mt-1 flex flex-wrap gap-1">
									{#each b.services as s}<Chip>{s}</Chip>{/each}
									{#each b.ports as pt}<Chip>{pt}</Chip>{/each}
									{#if b.truncated}<span class="text-xs text-muted-foreground">and more</span>{/if}
								</p>
							{/if}
						</li>
					{/each}
				</ul>
				{#if data.firewall.backends.every((b) => !b.active)}<p class="mt-3 text-xs text-muted-foreground">No active firewall was detected.</p>{/if}
			{/if}
		</Panel>
	</div>
{:else if data.tab === 'audit'}
	<form onsubmit={applyText} class="flex flex-wrap items-end gap-3 pb-4">
		<div class="grid gap-1.5">
			<label for="f-q" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Path contains</label>
			<Input id="f-q" bind:value={q} class="w-44" placeholder="/sites" />
		</div>
		<div class="grid gap-1.5">
			<label for="f-user" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">User</label>
			<Input id="f-user" bind:value={user} class="w-32" />
		</div>
		<div class="grid gap-1.5">
			<label for="f-method" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Method</label>
			<select id="f-method" class="{sel} w-28" value={params.get('method') ?? ''} onchange={(e) => go({ method: e.currentTarget.value || null })}>
				<option value="">All</option>
				{#each ['POST', 'PUT', 'PATCH', 'DELETE'] as m}<option value={m}>{m}</option>{/each}
			</select>
		</div>
		<div class="grid gap-1.5">
			<label for="f-status" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Status</label>
			<select id="f-status" class="{sel} w-28" value={params.get('status') ?? ''} onchange={(e) => go({ status: e.currentTarget.value || null })}>
				<option value="">All</option>
				{#each ['2xx', '3xx', '4xx', '5xx'] as s}<option value={s}>{s}</option>{/each}
			</select>
		</div>
		<div class="grid gap-1.5">
			<label for="f-from" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">From</label>
			<input id="f-from" type="date" class="{sel} w-40" value={params.get('from') ?? ''} onchange={(e) => go({ from: e.currentTarget.value || null })} />
		</div>
		<div class="grid gap-1.5">
			<label for="f-to" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">To</label>
			<input id="f-to" type="date" class="{sel} w-40" value={params.get('to') ?? ''} onchange={(e) => go({ to: e.currentTarget.value || null })} />
		</div>
		<Button type="submit" variant="outline" class="h-9 {btn}">Apply</Button>
	</form>
	{#if data.audit.length === 0}
		<div class="border bg-card p-8 text-center text-sm">No audit entries{filtered ? ' match' : ' yet'}.</div>
	{:else}
		<div class="border bg-card">
			<table class="w-full text-sm max-md:block">
				<thead class="border-b max-md:sr-only">
					<tr>
						<th scope="col" class={th}>Time (UTC)</th>
						<th scope="col" class={th}>Actor</th>
						<th scope="col" class={th}>Action</th>
						<th scope="col" class={th}>Request</th>
						<th scope="col" class={th}>Status</th>
						<th scope="col" class={th}>IP</th>
					</tr>
				</thead>
				<tbody class="max-md:block">
					{#each data.audit as a (a.id)}
						<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:p-3">
							<td class="{td} text-muted-foreground"><time datetime={a.ts}>{stamp(a.ts)}</time></td>
							<td class={td}>
								{a.username || '—'}
								{#if a.token_id !== null}<Chip>token {a.token_id}</Chip>{/if}
							</td>
							<td class={td}>
								{a.action || '—'}
								{#if a.detail}<span class="block text-xs text-muted-foreground">{a.detail}</span>{/if}
							</td>
							<td class="{td} text-xs"><span class="font-medium">{a.method}</span> <code class="break-all">{a.path}</code></td>
							<td class={td}>
								<span class="inline-flex items-center gap-1.5 text-xs tabular-nums"><span class="size-1.5 {statusDot(a.status)}" aria-hidden="true"></span>{a.status}</span>
							</td>
							<td class="{td} text-xs text-muted-foreground">{a.ip || '—'}</td>
						</tr>
					{/each}
				</tbody>
			</table>
		</div>
		<nav aria-label="Pagination" class="flex items-center justify-between gap-3 pt-3 text-xs text-muted-foreground">
			<span>{data.meta.total} {data.meta.total === 1 ? 'entry' : 'entries'} · page {data.meta.page} of {Math.max(data.meta.total_pages, 1)}</span>
			<span class="flex gap-2">
				<Button variant="outline" size="sm" disabled={data.meta.page <= 1} onclick={() => go({ page: String(data.meta.page - 1) })}>Previous</Button>
				<Button variant="outline" size="sm" disabled={data.meta.page >= data.meta.total_pages} onclick={() => go({ page: String(data.meta.page + 1) })}>Next</Button>
			</span>
		</nav>
	{/if}
{:else}
	{#if actionError}<p role="alert" class="{alert} mb-4">{actionError}</p>{/if}
	{#if data.tokens.length === 0}
		<div class="border bg-card p-8 text-center">
			<p class="text-sm">No API tokens yet.</p>
			<Button onclick={openCreate} class="mt-4 h-9 {btn}"><Plus />Create token</Button>
		</div>
	{:else}
		<div class="border bg-card">
			<table class="w-full text-sm max-md:block">
				<thead class="border-b max-md:sr-only">
					<tr>
						<th scope="col" class={th}>Name</th>
						<th scope="col" class={th}>Token</th>
						<th scope="col" class={th}>Scope</th>
						<th scope="col" class={th}>Created</th>
						<th scope="col" class={th}>Last used</th>
						<th scope="col" class={th}>Expires</th>
						<th scope="col" class={th}><span class="sr-only">Actions</span></th>
					</tr>
				</thead>
				<tbody class="max-md:block">
					{#each data.tokens as t (t.id)}
						{@const state = tokenState(t)}
						<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:p-3">
							<td class="{td} font-medium">
								{t.name}
								{#if state !== 'active'}<Chip>{state}</Chip>{/if}
							</td>
							<td class="{td} text-xs"><code>{t.prefix}…</code></td>
							<td class="{td} text-xs">{SCOPE_LABEL[t.scope]}</td>
							<td class="{td} text-xs text-muted-foreground">{stamp(t.created_at)}</td>
							<td class="{td} text-xs text-muted-foreground">{t.last_used_at ? stamp(t.last_used_at) : 'Never'}</td>
							<td class="{td} text-xs text-muted-foreground">{t.expires_at ? stamp(t.expires_at) : 'Never'}</td>
							<td class="px-3 py-2 text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
								{#if state === 'active'}
									<Button variant="outline" size="icon-sm" aria-label="Revoke token {t.name}" onclick={() => { actionError = ''; toRevoke = t; }}><Trash2 /></Button>
								{/if}
							</td>
						</tr>
					{/each}
				</tbody>
			</table>
		</div>
	{/if}
	<p class="pt-3 text-xs text-muted-foreground">
		Send a token as <code>Authorization: Bearer lemp_…</code>. Read tokens can only use GET. Tokens cannot manage passwords, 2FA, sessions or other tokens.
	</p>
{/if}

<Modal bind:open={createOpen} title="Create API token">
	<form method="POST" use:enhance novalidate class="grid gap-4">
		<Field id="tk-name" label="Name" error={$errors.name}>
			<Input id="tk-name" name="name" bind:value={$form.name} maxlength={64} aria-invalid={$errors.name ? 'true' : undefined} />
		</Field>
		<Field id="tk-scope" label="Access" error={$errors.scope}>
			<select id="tk-scope" class={sel} bind:value={$form.scope}>
				<option value="read">Read only (GET)</option>
				<option value="write">Read and write</option>
			</select>
		</Field>
		<Field id="tk-exp" label="Expires" error={$errors.expires_in_days}>
			<select id="tk-exp" class={sel} bind:value={$form.expires_in_days}>
				{#each EXPIRY_CHOICES as [v, l]}<option value={v}>{l}</option>{/each}
			</select>
		</Field>
		{#if createError}<p role="alert" class={alert}>{createError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button type="button" variant="outline" class={btn} onclick={() => (createOpen = false)}>Cancel</Button>
			<Button type="submit" class={btn} disabled={$submitting}>Create</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => created !== null, (v) => { if (!v) created = null; }} title="API token created">
	<div class="grid gap-4">
		<p role="alert" class={alert}>This token is shown only once. It is stored hashed and cannot be shown again. Copy it now.</p>
		<p class="text-sm">Token <strong>{created?.name}</strong> ({created ? SCOPE_LABEL[created.scope] : ''})</p>
		<code class="block border bg-background px-3 py-2 text-sm break-all select-all">{created?.token}</code>
		{#if copyFailed}<p role="alert" class="text-xs text-destructive">Could not copy. Select the token and copy it manually.</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={copyToken} class={btn}>
				{#if copied}<Check />Copied{:else}<Copy />Copy{/if}
			</Button>
			<Button onclick={() => (created = null)} class={btn}>Done</Button>
		</div>
	</div>
</Modal>

<Modal bind:open={() => toRevoke !== null, (v) => { if (!v) toRevoke = null; }} title="Revoke token">
	<div class="grid gap-4">
		<p class="text-sm">Revoke <strong>{toRevoke?.name}</strong>? Anything using it stops working immediately. This cannot be undone.</p>
		{#if actionError}<p role="alert" class={alert}>{actionError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" class={btn} onclick={() => (toRevoke = null)}>Cancel</Button>
			<Button variant="destructive" class={btn} disabled={busy} onclick={revoke}>Revoke</Button>
		</div>
	</div>
</Modal>
