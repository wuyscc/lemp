<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import SiteFiles from './SiteFiles.svelte';

	let { data } = $props();
</script>

<PageRequest title="Files" subtitle="Browse and edit site files; access is limited to each site's folder" request={data.request} label="Loading sites for file browsing" kind="table">
	{#snippet children(result)}
		<SiteFiles data={{ ...data, ...result }} />
	{/snippet}
</PageRequest>
