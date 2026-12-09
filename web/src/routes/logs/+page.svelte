<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import LogViewer from './LogViewer.svelte';

	let { data } = $props();
</script>

<PageRequest request={data.request} label="Loading log sources" kind="table">
	{#snippet children(result)}
		<LogViewer data={{ ...data, ...result }} />
	{/snippet}
</PageRequest>
