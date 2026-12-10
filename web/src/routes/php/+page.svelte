<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import PhpVersions from './PhpVersions.svelte';
	let { data } = $props();
</script>

<svelte:head><title>PHP · meow</title></svelte:head>
<PageRequest request={data.request} title="PHP" subtitle="Manage PHP versions, extensions, and global php.ini overrides" label="Loading PHP versions" kind="php">
	{#snippet children(result)}
		<PhpVersions data={{ ...data, ...result }} />
	{/snippet}
</PageRequest>
