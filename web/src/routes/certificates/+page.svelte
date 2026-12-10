<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import CertificatesList from './CertificatesList.svelte';

	let { data } = $props();
</script>

<PageRequest title="Certificates" subtitle="Let's Encrypt and uploaded TLS certificates" request={data.request} label="Loading certificates" kind="table">
	{#snippet children(result)}
		<CertificatesList data={{ ...data, ...result }} />
	{/snippet}
</PageRequest>
