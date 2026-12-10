<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import SiteSettings from './SiteSettings.svelte';

	let { data, params } = $props();
</script>

<PageRequest title="Site settings" request={data.request} label="Loading site settings" identity={params.id} kind="form">
	{#snippet children(result)}
		{#key result.site.id}<SiteSettings data={{ ...data, ...result }} />{/key}
	{/snippet}
</PageRequest>
