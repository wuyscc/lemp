<script lang="ts">
	import VersionForm from './VersionForm.svelte';
	import HelperUnavailable from '#lib/components/HelperUnavailable.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	let { data } = $props();
</script>

<svelte:head><title>PHP · meow-lemp</title></svelte:head>

<PageHeader title="PHP" subtitle="Overrides apply to every site on that PHP version; individual sites can set their own on the site's PHP tab" />
{#if data.error}
	<HelperUnavailable />
{:else if data.versions.length === 0}
	<div class="border bg-card p-8 text-center text-sm">No PHP versions are installed.</div>
{:else}
	<div class="grid gap-4">
		{#each data.versions as v (v.version)}
			<VersionForm version={v} limits={data.ini_limits} />
		{/each}
	</div>
{/if}
