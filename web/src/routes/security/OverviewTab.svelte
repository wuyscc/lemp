<script lang="ts">
	import { invalidateAll } from '$app/navigation';
	import { Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import Panel from '#lib/components/Panel.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import TwoFactorCard from '#lib/components/TwoFactorCard.svelte';
	import { api } from '#lib/api/client.js';
	import { requestError } from '#lib/errors.js';
	import { stamp } from '#lib/api/backups.js';
	import type { Fail2ban, Firewall, SessionInfo, TotpStatus } from '#lib/api/security.js';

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

	const alert = 'border border-destructive px-3 py-2 text-xs text-destructive';
	let actionError = $state('');

	async function revokeSession(s: SessionInfo) {
		actionError = '';
		try {
			await api('DELETE', `security/sessions/${s.id}`);
		} catch (e) {
			actionError = requestError(e);
		}
		await invalidateAll();
	}
</script>

<div class="grid gap-6 md:grid-cols-2">
	<TwoFactorCard status={totp} />

	<Panel title="Active sessions" count={sessions.length}>
		{#if actionError}<p role="alert" class="{alert} mb-3">{actionError}</p>{/if}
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
			<ul class="grid gap-3 text-sm">
				{#each fail2ban.jails as j (j.name)}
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
