<script lang="ts">
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { Plus } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import PasskeysCard from '#lib/components/PasskeysCard.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import OverviewTab from './OverviewTab.svelte';
	import AuditTab from './AuditTab.svelte';
	import TokensTab from './TokensTab.svelte';

	let { data } = $props();
	let createTokenOpen = $state(false);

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
</script>

<svelte:head><title>Security · meow</title></svelte:head>

<PageHeader title="Security" subtitle="Two-factor sign-in, sessions, API tokens and an audit trail of every change">
	{#if data.tab === 'tokens'}
		<Button onclick={() => (createTokenOpen = true)} class="h-9 text-[11px] tracking-[0.14em] uppercase"><Plus />Create token</Button>
	{/if}
</PageHeader>

<SegTabs label="Security" tabs={[{ value: 'overview', label: 'Overview' }, { value: 'audit', label: 'Audit log' }, { value: 'tokens', label: 'API tokens' }]} bind:value={() => data.tab, setTab}>


{#if data.tab === 'overview'}
	<div class="grid gap-6">
		<OverviewTab totp={data.totp} sessions={data.sessions} fail2ban={data.fail2ban} firewall={data.firewall} />
		<PasskeysCard passkeys={data.passkeys} />
	</div>
{:else if data.tab === 'audit'}
	<AuditTab audit={data.audit} meta={data.meta} ongo={go} />
{:else}
	<TokensTab tokens={data.tokens} bind:createOpen={createTokenOpen} />
{/if}

</SegTabs>
