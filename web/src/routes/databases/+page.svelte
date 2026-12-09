<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import DatabaseRegistry from './DatabaseRegistry.svelte';
	import { invalidate } from '$app/navigation';

	let { data } = $props();
</script>

<PageRequest request={data.request} label="Loading database registry" kind="table" identity={data.tab} retry={() => invalidate('app:database-registry')}>
	{#snippet children(result)}
		<DatabaseRegistry data={{ ...data, ...result }} />
	{/snippet}
</PageRequest>
