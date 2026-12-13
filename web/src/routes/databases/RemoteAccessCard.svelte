<script lang="ts">
	import { Globe, ShieldCheck, TriangleAlert } from '@lucide/svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Switch } from '#lib/components/ui/switch/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import type { User } from '#lib/api/auth.js';
	import { setRemoteAccess, type RemoteAccess } from '#lib/api/databases.js';
	import { can } from '#lib/access.js';
	import { remoteAccessView } from '#lib/db-remote.js';
	import { requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.js';

	let { access: initial, user }: { access: RemoteAccess; user?: User | null } = $props();
	const canEdit = $derived(can(user, 'admin'));

	// The reply of a change replaces the page's read until the page reads again.
	let ra = $derived(initial);
	const view = $derived(remoteAccessView(ra));
	const port = $derived(ra.port || 3306);
	let busy = $state(false);
	let error = $state('');
	let confirmOn = $state(false);

	async function apply(enabled: boolean) {
		busy = true;
		error = '';
		try {
			ra = await setRemoteAccess(enabled);
			confirmOn = false;
			toast.success(enabled ? 'Remote access is on. The database server restarted.' : 'The database server now accepts local connections only.');
		} catch (err) {
			error = requestError(err);
			confirmOn = false;
		} finally {
			busy = false;
		}
	}

	function toggle(on: boolean) {
		if (busy || on === ra.enabled) return;
		if (on) confirmOn = true;
		else void apply(false);
	}
</script>

<div class="mb-5">
	<Panel title="Remote access">
		<div class="grid gap-3">
			<div class="flex items-start justify-between gap-4">
				<p id="db-remote-desc" class="text-xs leading-relaxed text-muted-foreground">
					Lets apps on other servers connect to this database server on port {port}. Off, it listens on 127.0.0.1 only, which is all sites on this server need.
					Changing it restarts the database server, so sites lose their database connection for a few seconds.
				</p>
				{#if canEdit}
					<Switch
						id="db-remote"
						aria-label="Remote access"
						aria-describedby="db-remote-desc db-remote-status"
						bind:checked={() => ra.enabled, toggle}
						disabled={busy || ra.setting === 'custom'}
						class="mt-0.5"
					/>
				{/if}
			</div>

			<Alert.Root id="db-remote-status" variant={view.tone === 'ok' ? 'success' : view.tone === 'warn' ? 'destructive' : 'default'} role="status">
				{#if view.tone === 'ok'}<ShieldCheck />{:else if view.tone === 'warn'}<TriangleAlert />{:else}<Globe />{/if}
				<p class="text-xs">{view.status}</p>
				{#each view.notes as note (note)}<p class="text-xs text-foreground">{note}</p>{/each}
			</Alert.Root>

			{#if ra.enabled}
				<p class="text-xs text-muted-foreground">
					To connect from another host, give the database user that host as its <strong>Allowed host</strong> (Users tab; <code>localhost</code> users cannot connect remotely) and allow port {port} in the firewall for that host only. The panel does not open the firewall.
				</p>
			{/if}

			{#if error}<Alert.Root variant="destructive">{error}</Alert.Root>{/if}

			{#if canEdit}
				{#if view.restrict}
					<div><Button variant="outline" size="sm" disabled={busy} onclick={() => apply(false)}><ShieldCheck />{busy ? 'Restarting the database…' : 'Restrict to this server only'}</Button></div>
				{:else if busy}
					<p class="text-xs text-muted-foreground" role="status">Restarting the database server…</p>
				{/if}
			{:else}
				<p class="text-xs text-muted-foreground">Only admins can change Remote access.</p>
			{/if}
		</div>
	</Panel>
</div>

<Modal bind:open={confirmOn} title="Turn on remote access?" busy={busy}>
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
