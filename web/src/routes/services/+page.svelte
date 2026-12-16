<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import ServicesList from './ServicesList.svelte';
	let { data } = $props();
</script>

<svelte:head><title>Services · meow</title></svelte:head>
<PageRequest request={data.request} title="Services" subtitle="Stack services, security tools, and scheduled tasks" label="Loading services" kind="table">
	{#snippet children(result)}
		<ServicesList data={{ ...data, ...result }} />
	{/snippet}
</PageRequest>
