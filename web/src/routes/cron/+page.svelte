<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import CronEntries from './CronEntries.svelte';
	let { data } = $props();
</script>

<svelte:head><title>Cron · meow</title></svelte:head>
<PageRequest request={data.request} title="Cron" subtitle="Scheduled PHP scripts per site, run as the web user" label="Loading scheduled scripts" kind="table" identity={data.selection}>
	{#snippet children(result)}
		<CronEntries data={{ ...data, ...result }} />
	{/snippet}
</PageRequest>
