<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import SitesList from './SitesList.svelte';

	let { data } = $props();
</script>

<PageRequest title="Sites" subtitle="Manage sites, PHP versions, and certificates." request={data.request} label="Loading sites" kind="cards">
	{#snippet children(result)}
		<SitesList data={{ ...data, ...result }} />
	{/snippet}
</PageRequest>
