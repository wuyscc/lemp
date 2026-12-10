<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import ToolsList from './ToolsList.svelte';
	let { data } = $props();
</script>

<svelte:head><title>Tools · meow</title></svelte:head>
<PageRequest request={data.request} title="Tools" subtitle="Installer commands (meow), run as background jobs" label="Loading tools" kind="cards">
	{#snippet children(result)}
		<ToolsList data={{ ...data, ...result }} />
	{/snippet}
</PageRequest>
