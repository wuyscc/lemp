<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import LogViewer from './LogViewer.svelte';

	let { data } = $props();
</script>

<PageRequest title="Logs" subtitle="Nginx, site, PHP-FPM, and database logs." request={data.request} label="Loading log sources" kind="log">
	{#snippet children(result)}
		<LogViewer data={{ ...data, ...result }} />
	{/snippet}
</PageRequest>
