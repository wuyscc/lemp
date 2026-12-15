<script lang="ts">
	import { invalidateAll } from '$app/navigation';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import PageRequest from '#lib/components/PageRequest.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import MonitoringChannels from '#lib/components/MonitoringChannels.svelte';
	import { getMonitoringStatus } from '#lib/api/monitoring.js';
	import { localTabs } from '#lib/local-tabs.svelte.js';
	import { pageRequest } from '#lib/request-state.svelte.js';
	import MonitorSettings from './MonitorSettings.svelte';
	import MonitorStatus from './MonitorStatus.svelte';

	let { data } = $props();
	const selection = localTabs(['status', 'channels', 'settings'] as const);
	let statusRequest = $derived(data.status);
	let interval = $state<number>();
	$effect(() => {
		const settings = data.settings;
		let active = true;
		void settings.then((result) => { if (active && result.ok) interval = result.value.settings.interval_seconds; });
		return () => { active = false; };
	});

	$effect(() => {
		if (selection.tab !== 'status') return;
		const timer = setInterval(() => {
			if (!document.hidden) statusRequest = pageRequest(getMonitoringStatus().then((status) => ({ status })));
		}, 15000);
		return () => clearInterval(timer);
	});
</script>

<svelte:head><title>Monitoring · meow</title></svelte:head>
<PageHeader title="Monitoring" subtitle="Service, disk, certificate and site checks with alerts to email, Telegram or a webhook" />

<SegTabs manual label="Monitoring" tabs={[{ value: 'status', label: 'Status' }, { value: 'channels', label: 'Channels' }, { value: 'settings', label: 'Settings' }]}
	bind:value={() => selection.tab, selection.select}>
	{#snippet panel(section)}
		{#if section === 'settings'}
			<PageRequest request={data.settings} label="Loading monitoring settings" kind="form">
				{#snippet children(result)}<MonitorSettings settings={result.settings} />{/snippet}
			</PageRequest>
		{:else if section === 'status' && selection.tab === 'status'}
			<PageRequest request={statusRequest} label="Loading monitoring status" kind="cards"
				retry={() => { statusRequest = pageRequest(getMonitoringStatus().then((status) => ({ status }))); }}>
				{#snippet children(result)}<MonitorStatus status={result.status} {interval} />{/snippet}
			</PageRequest>
		{:else if section === 'channels' && selection.tab === 'channels'}
			<PageRequest request={data.channels} label="Loading monitoring channels" kind="cards" retry={invalidateAll}>
				{#snippet children(result)}<MonitoringChannels channels={result.channels} siteRules={data.rules!.site} />{/snippet}
			</PageRequest>
		{/if}
	{/snippet}
</SegTabs>
