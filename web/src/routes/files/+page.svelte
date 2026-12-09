<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import SiteFiles from './SiteFiles.svelte';

	let { data } = $props();
</script>

<PageRequest request={data.request} label="Loading sites for file browsing" kind="table">
	{#snippet children(result)}
		<SiteFiles data={{ ...data, ...result }} />
	{/snippet}
</PageRequest>
