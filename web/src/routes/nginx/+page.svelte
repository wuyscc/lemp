<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import NginxEditor from './NginxEditor.svelte';

	let { data } = $props();
</script>

<PageRequest title="Nginx" subtitle="Edit site and snippet configurations. Test changes before applying them." request={data.request} label="Loading Nginx files" kind="editor">
	{#snippet children(result)}
		<NginxEditor data={{ ...data, ...result }} />
	{/snippet}
</PageRequest>
