<script lang="ts">
	import DatabaseRegistry from './DatabaseRegistry.svelte';
	let { data } = $props();
</script>

<DatabaseRegistry registry={data.registry} user={data.user} />
