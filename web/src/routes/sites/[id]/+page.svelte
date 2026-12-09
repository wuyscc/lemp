<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import SiteSettings from './SiteSettings.svelte';

	let { data, params } = $props();
</script>

<PageRequest request={data.request} label="Loading site settings" identity={params.id} kind="form">
	{#snippet children(result)}
		<SiteSettings data={{ ...data, ...result }} />
	{/snippet}
</PageRequest>
