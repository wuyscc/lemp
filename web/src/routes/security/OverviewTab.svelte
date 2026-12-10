<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { invalidateAll } from '$app/navigation';
	import { Input } from '#lib/components/ui/input/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import Panel from '#lib/components/Panel.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import TwoFactorCard from '#lib/components/TwoFactorCard.svelte';
	import { requestError } from '#lib/errors.js';
	import { stamp } from '#lib/api/backups.js';
	import { changeFail2ban, revokeSession as apiRevokeSession, type Fail2ban, type Firewall, type SessionInfo, type TotpStatus } from '#lib/api/security.js';

	let {
		totp,
		sessions,
		fail2ban,
		firewall
	}: {
		totp: TotpStatus;
		sessions: SessionInfo[];
		fail2ban: Fail2ban | null;
		firewall: Firewall | null;
	} = $props();

	let actionError = $state('');
	let banError = $state('');
	let banBusy = $state(false);
	let jail = $state('');
	let ip = $state('');

	async function change(action: 'ban' | 'unban', name: string, address: string) {
		if (banBusy) return;
		banBusy = true;
		banError = '';
		try {
			await changeFail2ban(action, name, address.trim());
			await invalidateAll();
		} catch (e) {
			banError = requestError(e);
		} finally {
			banBusy = false;
		}
	}

	async function revokeSession(s: SessionInfo) {
		actionError = '';
		try {
			await apiRevokeSession(s.id);
		} catch (e) {
			actionError = requestError(e);
		}
		await invalidateAll();
	}
</script>

<div class="grid gap-6 md:grid-cols-2">
	<TwoFactorCard status={totp} />

	<Panel title="Active sessions" count={sessions.length}>
		{#if actionError}<Alert.Root variant="destructive" class="mb-3">{actionError}</Alert.Root>{/if}
		<ul class="grid gap-2 text-sm">
			{#each sessions as s (s.id)}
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
		{#if fail2ban === null}
			<p role="alert" class="text-xs text-destructive">Could not read fail2ban status.</p>
		{:else if !fail2ban.installed}
			<p class="text-xs text-muted-foreground">fail2ban is not installed.</p>
		{:else if !fail2ban.running}
			<p class="text-xs text-muted-foreground">fail2ban is installed but not running.</p>
		{:else if fail2ban.jails.length === 0}
			<p class="text-xs text-muted-foreground">No jails configured.</p>
		{:else}
			{#if banError}<Alert.Root variant="destructive" class="mb-3">{banError}</Alert.Root>{/if}
			<div class="mb-4 grid gap-2">
				<label for="fail2ban-jail" class="text-sm">Jail</label>
				<NativeSelect id="fail2ban-jail" bind:value={jail}>
					<option value="">Select a jail</option>
					{#each fail2ban.jails as j (j.name)}<option value={j.name}>{j.name}</option>{/each}
				</NativeSelect>
				<label for="fail2ban-ip" class="text-sm">IP address</label>
				<Input id="fail2ban-ip" bind:value={ip} spellcheck="false" />
				<div class="flex gap-2">
					<Button type="button" size="sm" variant="outline" disabled={banBusy || !jail || !ip.trim()} onclick={() => change('ban', jail, ip)}>Ban IP</Button>
					<Button type="button" size="sm" variant="outline" disabled={banBusy || !jail || !ip.trim()} onclick={() => change('unban', jail, ip)}>Unban IP</Button>
				</div>
			</div>
			<ul class="grid gap-3 text-sm">
				{#each fail2ban.jails as j (j.name)}
					<li>
						<div class="flex items-center justify-between gap-3">
							<span class="font-medium">{j.name}</span>
							<span class="text-xs text-muted-foreground tabular-nums">{j.currently_banned} banned · {j.total_banned} total · {j.currently_failed} failing</span>
						</div>
						{#if j.banned_ips.length > 0}
							<p class="mt-1 flex flex-wrap gap-1">
								{#each j.banned_ips as address}
									<Button type="button" size="sm" variant="outline" disabled={banBusy}
										aria-label={`Unban ${address} from ${j.name}`} onclick={() => change('unban', j.name, address)}>
										{address}<span aria-hidden="true">×</span>
									</Button>
								{/each}
								{#if j.ips_truncated}<span class="text-xs text-muted-foreground">and more</span>{/if}
							</p>
						{/if}
					</li>
				{/each}
			</ul>
			{#if fail2ban.truncated}<p class="mt-2 text-xs text-muted-foreground">Only the first jails are shown.</p>{/if}
		{/if}
	</Panel>

	<Panel title="Firewall">
		{#if firewall === null}
			<p role="alert" class="text-xs text-destructive">Could not read firewall status.</p>
		{:else}
			<ul class="grid gap-3 text-sm">
				{#each firewall.backends as b (b.name)}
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
			{#if firewall.backends.every((b) => !b.active)}<p class="mt-3 text-xs text-muted-foreground">No active firewall was detected.</p>{/if}
		{/if}
	</Panel>
</div>
