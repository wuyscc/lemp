<script lang="ts">
	import { Globe, RefreshCw, ShieldCheck, TriangleAlert } from '@lucide/svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Switch } from '#lib/components/ui/switch/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import type { User } from '#lib/api/auth.js';
	import { getDbServer, setRemoteAccess, type RemoteAccess } from '#lib/api/databases.js';
	import { can } from '#lib/access.js';
	import { remoteAccessIntro, remoteAccessView, restrictWarning } from '#lib/db-remote.js';
	import { requestError } from '#lib/errors.js';
	import { runAction } from '#lib/run-action.js';
	import { toast } from '#lib/toast.js';

	let {
		access: initial,
		accounts,
		user
	}: {
		/** null: the page could not read the setting. */
		access: RemoteAccess | null;
		/** Accounts that log in from another host (user@host); null when the live list is unavailable. */
		accounts: string[] | null;
		user?: User | null;
	} = $props();
	const canEdit = $derived(can(user, 'admin'));

	// The reply of a change (or a retried read) replaces the page's read until the page reads again.
	let ra = $derived(initial);
	const port = $derived(ra?.port || 3306);
	let busy = $state(false);
	let reading = $state(false);
	let error = $state('');
	let confirmOn = $state(false);
	let confirmOff = $state(false);

	async function apply(enabled: boolean) {
		error = '';
		await runAction(() => setRemoteAccess(enabled), {
			busy: (b) => (busy = b),
			onError: (m) => (error = m),
			onSuccess: (info) => {
				ra = info;
				toast.success(enabled ? 'Remote access is on. The database server restarted.' : 'The database server now accepts local connections only.');
			},
			invalidate: 'never'
		});
		confirmOn = false;
		confirmOff = false;
	}

	async function reread() {
		reading = true;
		error = '';
		try {
			const info = await getDbServer();
			ra = info.remote_access ?? null;
			if (!ra) error = 'The remote access setting is still unavailable. Check that the panel helper and the database server are running.';
		} catch (err) {
			error = requestError(err);
		} finally {
			reading = false;
		}
	}

	function toggle(on: boolean) {
		if (busy || !ra || on === ra.enabled) return;
		if (on) confirmOn = true;
		else confirmOff = true;
	}
</script>

<div class="mb-5">
	<Panel title="Remote access">
		{#if !ra}
			<div class="grid gap-3">
				<Alert.Root role="status">
					<TriangleAlert />
					<p class="text-xs">Could not read the remote access setting, so this page cannot say whether the database server accepts connections from other hosts.</p>
				</Alert.Root>
				{#if error}<Alert.Root variant="destructive">{error}</Alert.Root>{/if}
				<div><Button variant="outline" size="sm" disabled={reading} onclick={reread}><RefreshCw />{reading ? 'Reading…' : 'Try again'}</Button></div>
			</div>
		{:else}
			{@const view = remoteAccessView(ra)}
			<div class="grid gap-3">
				<div class="grid gap-2">
					{#if canEdit}
						<div class="flex items-center gap-2.5">
							<Switch
								id="db-remote"
								aria-label="Remote access"
								aria-describedby="db-remote-desc db-remote-status"
								bind:checked={() => ra?.enabled ?? false, toggle}
								disabled={busy || ra.setting === 'custom'}
							/>
							<label for="db-remote" class="text-xs font-medium">Accept connections from other hosts</label>
						</div>
					{/if}
					<p id="db-remote-desc" class="max-w-prose text-xs leading-relaxed text-muted-foreground">{remoteAccessIntro(ra)}</p>
				</div>

				<Alert.Root id="db-remote-status" variant={view.tone === 'ok' ? 'success' : view.tone === 'warn' ? 'destructive' : 'default'} role="status">
					{#if view.tone === 'ok'}<ShieldCheck />{:else if view.tone === 'warn'}<TriangleAlert />{:else}<Globe />{/if}
					<Alert.Description class="grid max-w-prose gap-1.5 [&_p:not(:last-child)]:mb-0">
						<p>{view.status}</p>
						{#each view.notes as note (note)}<p class="text-foreground">{note}</p>{/each}
					</Alert.Description>
				</Alert.Root>

				{#if ra.enabled}
					<p class="text-xs text-muted-foreground">
						To connect from another host, give the database user that host as its <strong>Allowed host</strong> (Users tab; <code>localhost</code> users cannot connect remotely) and allow port {port} in the firewall for that host only. The panel does not open the firewall.
					</p>
				{/if}

				{#if error}<Alert.Root variant="destructive">{error}</Alert.Root>{/if}

				{#if canEdit}
					{#if view.restrict}
						<div><Button variant="outline" size="sm" disabled={busy} onclick={() => (confirmOff = true)}><ShieldCheck />Restrict to this server only</Button></div>
					{/if}
					{#if busy}<p class="text-xs text-muted-foreground" role="status">Restarting the database server…</p>{/if}
				{:else}
					<p class="text-xs text-muted-foreground">Only admins can change Remote access.</p>
				{/if}
			</div>
		{/if}
	</Panel>
</div>

<Modal bind:open={confirmOn} title="Turn on remote access?" {busy}>
	<div class="grid gap-3 text-sm">
		<p>The database server will listen on every IPv4 interface (0.0.0.0) on port {port} and restart now. Sites lose their database connection for a few seconds.</p>
		<p>Other hosts still cannot log in until you also:</p>
		<ul class="list-disc space-y-1 pl-5 text-xs">
			<li>give the database user an <strong>Allowed host</strong> other than <code>localhost</code>: the app server's IP address or hostname (Users tab);</li>
			<li>allow port {port} in the firewall, only from the hosts that need it. The panel does not open the firewall.</li>
		</ul>
		<p class="text-xs text-muted-foreground">Use strong passwords: anyone who can reach port {port} can try to log in.</p>
	</div>
	{#snippet footer()}
		<Button variant="outline" size="sm" disabled={busy} onclick={() => (confirmOn = false)}>Cancel</Button>
		<Button variant="destructive" size="sm" disabled={busy} onclick={() => apply(true)}><Globe />{busy ? 'Restarting the database…' : 'Turn on remote access'}</Button>
	{/snippet}
</Modal>

<Modal bind:open={confirmOff} title="Restrict to this server only?" {busy}>
	{#if ra}
		<div class="grid gap-2 text-sm">
			{#each restrictWarning(ra, accounts) as line (line)}<p>{line}</p>{/each}
			{#if accounts && accounts.length > 0}
				<ul class="max-h-40 list-disc overflow-y-auto pl-5 font-mono text-xs">
					{#each accounts as a (a)}<li>{a}</li>{/each}
				</ul>
			{/if}
		</div>
	{/if}
	{#snippet footer()}
		<Button variant="outline" size="sm" disabled={busy} onclick={() => (confirmOff = false)}>Cancel</Button>
		<Button size="sm" disabled={busy} onclick={() => apply(false)}><ShieldCheck />{busy ? 'Restarting the database…' : 'Restrict and restart'}</Button>
	{/snippet}
</Modal>
