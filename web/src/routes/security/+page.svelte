<script lang="ts">
	import { invalidate } from '$app/navigation';
	import { Plus } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import PageRequest from '#lib/components/PageRequest.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import { localTabs } from '#lib/local-tabs.svelte.js';
	import { tabRequest } from '#lib/request-state.svelte.js';
	import { can } from '#lib/access.js';
	import { loadSecurityTab } from './load-tab.js';
	import OverviewTab from './OverviewTab.svelte';
	import AuditTab from './AuditTab.svelte';
	import TokensTab from './TokensTab.svelte';
	import BansTab from './BansTab.svelte';

	import Fail2banTab from './Fail2banTab.svelte';
	import FirewallTab from './FirewallTab.svelte';
	import NFTablesSettings from './NFTablesSettings.svelte';
	import ProbePolicy from './ProbePolicy.svelte';
	import ProbeMonitor from './ProbeMonitor.svelte';
	import ClamAVSettings from './ClamAVSettings.svelte';

	const loadingLabel: Record<string, string> = {
		fail2ban: 'Loading fail2ban status',
		probes: 'Loading probe protection',
		firewall: 'Loading firewall status',
		clamav: 'Loading ClamAV',
		tokens: 'Loading API tokens',
		bans: 'Loading login bans'
	};
	let { data } = $props();
	let createTokenOpen = $state(false);
	const isAdmin = $derived(can(data.user, 'admin'));
	const tabs = localTabs(['overview', 'fail2ban', 'probes', 'firewall', 'audit', 'tokens', 'bans', 'clamav'] as const, {
		audit: ['q', 'user', 'method', 'status', 'from', 'to', 'page']
	});
	const tabList = $derived([
		{ value: 'overview', label: 'Overview' },
		{ value: 'fail2ban', label: 'Fail2ban' },
		{ value: 'probes', label: 'Probes' },
		{ value: 'firewall', label: 'Firewall' },
		...(isAdmin || tabs.tab === 'clamav' ? [{ value: 'clamav', label: 'ClamAV' }] : []),
		{ value: 'audit', label: 'Audit log' },
		{ value: 'tokens', label: 'API tokens' },
		...(isAdmin ? [{ value: 'bans', label: 'Login bans' }] : [])
	]);
	const invalidateSecurity = () => invalidate('app:security');
	const security = tabRequest(tabs, 'app:security', () => data.revision,
		(tab, params) => loadSecurityTab(tab, params, fetch, isAdmin));
</script>

<svelte:head><title>Security · meow</title></svelte:head>

<PageHeader title="Security" subtitle="Two-factor sign-in, sessions, fail2ban, probes, firewall, ClamAV, API tokens, login bans, and audit history">
	{#if tabs.tab === 'tokens'}
		<Button onclick={() => (createTokenOpen = true)} class="text-xs"><Plus />Create token</Button>
	{/if}
</PageHeader>

<SegTabs manual label="Security" tabs={tabList} bind:value={() => tabs.tab, (value) => { createTokenOpen = false; tabs.select(value); }}>
	{#if tabs.tab === 'audit'}
		<AuditTab source={security.source} params={tabs.params} ongo={tabs.update} />
	{:else}
		<PageRequest {...security.source} label={loadingLabel[tabs.tab] ?? 'Loading security overview'}
			kind={tabs.tab === 'overview' ? 'cards' : 'table'}>
			{#snippet children(security)}
				{#if security.tab === 'overview'}
					<div class="grid gap-6">
						<OverviewTab totp={security.totp} sessions={security.sessions} passkeys={security.passkeys} fail2ban={security.fail2ban} firewall={security.firewall} />
					</div>
				{:else if security.tab === 'fail2ban'}
					<Fail2banTab fail2ban={security.fail2ban} />
				{:else if security.tab === 'probes'}
					{#if isAdmin}
						<ProbeMonitor initial={security.probeMonitor} policy={security.probes} editable={isAdmin} refreshPolicy={() => invalidateSecurity()} />
					{:else}
						<div class="grid gap-4">
							{#if security.probes}<ProbePolicy initial={security.probes} editable={false} refresh={() => invalidateSecurity()} />{/if}
							<p class="text-sm text-muted-foreground">Probe monitoring findings and settings are available to administrators.</p>
						</div>
					{/if}
				{:else if security.tab === 'firewall'}
					<div class="grid gap-4">
						{#if security.nftables}<NFTablesSettings initial={security.nftables} editable={isAdmin} />{/if}
						<FirewallTab firewall={security.firewall} />
					</div>
				{:else if security.tab === 'clamav'}
					{#if security.clamav && security.sites}
						<ClamAVSettings initial={security.clamav} sites={security.sites} />
					{:else}
						<p class="text-sm text-muted-foreground">ClamAV settings and scan reports are available to administrators.</p>
					{/if}
				{:else if security.tab === 'tokens'}
					<TokensTab tokens={security.tokens} bind:createOpen={createTokenOpen} />
				{:else if security.tab === 'bans'}
					<BansTab bans={security.bans} />
				{/if}
			{/snippet}
		</PageRequest>
	{/if}
</SegTabs>
