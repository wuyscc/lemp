<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import SettingsForm from './SettingsForm.svelte';

	let { data } = $props();
</script>

<PageRequest title="Settings" subtitle="Server-wide settings." request={data.request} label="Loading settings" kind="form">
	{#snippet children(result)}
		<SettingsForm timezone={result.timezone} acmeEmail={result.acmeEmail} siteRules={data.rules?.site} user={data.user} />
	{/snippet}
</PageRequest>
