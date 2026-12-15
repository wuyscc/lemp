<script lang="ts">
	import PageHeader from '#lib/components/PageHeader.svelte';
	import PageRequest from '#lib/components/PageRequest.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import { localTabs } from '#lib/local-tabs.svelte.js';
	import { tabRequest } from '#lib/request-state.svelte.js';
	import { SCOPES } from '#lib/package-updates.js';
	import { loadUpdatesTab } from './load-tab.js';
	import UpdatesTab from './UpdatesTab.svelte';

	let { data } = $props();
	const tabs = localTabs(['lemp', 'system'] as const);
	const updates = tabRequest(tabs, 'app:updates', () => data.revision, (tab) => loadUpdatesTab(tab));
</script>

<svelte:head><title>Updates · meow</title></svelte:head>

<PageHeader title="Updates" subtitle="Package upgrades for the LEMP stack and the rest of the server" />

<SegTabs manual label="Package scope" tabs={SCOPES} bind:value={() => tabs.tab, (value) => tabs.select(value)}>
	<PageRequest {...updates.source} label={tabs.tab === 'lemp' ? 'Loading LEMP packages' : 'Loading system packages'} kind="table">
		{#snippet children(result)}
			{#key result.tab}
				<UpdatesTab scope={result.tab} initial={result.status} />
			{/key}
		{/snippet}
	</PageRequest>
</SegTabs>
