<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { invalidateAll } from '$app/navigation';
	import { Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import Panel from '#lib/components/Panel.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import PasskeysCard from '#lib/components/PasskeysCard.svelte';
	import { fail2banSummary, firewallSummary } from '#lib/security-summary.js';
	import TwoFactorCard from '#lib/components/TwoFactorCard.svelte';
	import { requestError } from '#lib/errors.js';
	import { stamp } from '#lib/api/backups.js';
	import { revokeSession as apiRevokeSession, type Fail2ban, type Firewall, type Passkey, type SessionInfo, type TotpStatus } from '#lib/api/security.js';

	let {
		totp,
		sessions,
		passkeys,
		fail2ban,
		firewall
	}: {
		totp: TotpStatus;
		sessions: SessionInfo[];
		passkeys: Passkey[];
		fail2ban: Fail2ban | null;
		firewall: Firewall | null;
	} = $props();

	let actionError = $state('');

	const f2b = $derived(fail2banSummary(fail2ban));
	const fw = $derived(firewallSummary(firewall));
	const tiles = $derived([
		{ title: 'Banned IPs', summary: f2b, href: '/security?tab=fail2ban', link: 'Fail2ban', unavailable: fail2ban === null },
		{ title: 'Firewall', summary: fw, href: '/security?tab=firewall', link: 'Firewall', unavailable: firewall === null }
	]);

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
	{#each tiles as t (t.title)}
		<Panel title={t.title} href={t.href} linkLabel={t.link}>
			<p class="text-lg font-semibold {t.unavailable ? 'text-muted-foreground' : ''}">{t.summary.value}</p>
			<p class="text-xs text-muted-foreground">{t.summary.detail}</p>
		</Panel>
	{/each}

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

	<PasskeysCard {passkeys} />
</div>
