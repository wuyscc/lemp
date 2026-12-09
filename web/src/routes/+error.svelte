<script lang="ts">
	import { invalidateAll } from '$app/navigation';
	import { page } from '$app/state';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import RetryMessage from '#lib/components/RetryMessage.svelte';
</script>

<PageHeader title="Could not load this page" />
<RetryMessage message={page.error?.message ?? 'An unexpected error occurred.'} retry={() => invalidateAll()} />
