<script lang="ts">
	import { Plus } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import PageRequest from '#lib/components/PageRequest.svelte';
	import PasskeysCard from '#lib/components/PasskeysCard.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import { localTabs } from '#lib/local-tabs.svelte.js';
	import { tabRequest } from '#lib/tab-request.svelte.js';
	import { loadSecurityTab } from './load-tab.js';
	import OverviewTab from './OverviewTab.svelte';
	import AuditTab from './AuditTab.svelte';
	import TokensTab from './TokensTab.svelte';

	let { data } = $props();
	let createTokenOpen = $state(false);
	const tabs = localTabs(['overview', 'audit', 'tokens'] as const, {
		audit: ['q', 'user', 'method', 'status', 'from', 'to', 'page']
	});
	const security = tabRequest(tabs, 'app:security', () => data.revision,
		(tab, params) => loadSecurityTab(tab, params));
</script>

<svelte:head><title>Security · meow</title></svelte:head>

<PageHeader title="Security" subtitle="Two-factor sign-in, sessions, API tokens, and audit history">
	{#if tabs.tab === 'tokens'}
		<Button onclick={() => (createTokenOpen = true)} class="text-xs"><Plus />Create token</Button>
	{/if}
</PageHeader>

<SegTabs manual label="Security" tabs={[{ value: 'overview', label: 'Overview' }, { value: 'audit', label: 'Audit log' }, { value: 'tokens', label: 'API tokens' }]} bind:value={() => tabs.tab, (value) => { createTokenOpen = false; tabs.select(value); }}>
	{#if tabs.tab === 'audit'}
		<AuditTab source={security.source} params={tabs.params} ongo={tabs.update} />
	{:else}
		<PageRequest {...security.source} label={tabs.tab === 'tokens' ? 'Loading API tokens' : 'Loading security overview'}
			kind={tabs.tab === 'overview' ? 'cards' : 'table'}>
			{#snippet children(security)}
				{#if security.tab === 'overview'}
					<div class="grid gap-6">
						<OverviewTab totp={security.totp} sessions={security.sessions} fail2ban={security.fail2ban} firewall={security.firewall} />
						<PasskeysCard passkeys={security.passkeys} />
					</div>
				{:else if security.tab === 'tokens'}
					<TokensTab tokens={security.tokens} bind:createOpen={createTokenOpen} />
				{/if}
			{/snippet}
		</PageRequest>
	{/if}
</SegTabs>
