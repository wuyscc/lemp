<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import NginxEditor from './NginxEditor.svelte';

	let { data } = $props();
</script>

<PageRequest request={data.request} label="Loading Nginx files" kind="form">
	{#snippet children(result)}
		<NginxEditor data={{ ...data, ...result }} />
	{/snippet}
</PageRequest>
