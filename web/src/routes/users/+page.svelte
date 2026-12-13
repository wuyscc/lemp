<script lang="ts">
	import PageRequest from '#lib/components/PageRequest.svelte';
	import UsersList from './UsersList.svelte';

	let { data } = $props();
</script>

<svelte:head><title>Users · meow</title></svelte:head>

<PageRequest title="Users" subtitle="Who can sign in to the panel and what each person may do" request={data.request} label="Loading users" kind="table">
	{#snippet children(result)}
		<UsersList users={result.users} me={data.user} />
	{/snippet}
</PageRequest>
