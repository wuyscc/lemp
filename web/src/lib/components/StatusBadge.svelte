<script lang="ts">
	let { status }: { status: string } = $props();
	const active = $derived(status === 'active');
</script>

<span class="inline-flex items-center gap-1.5 text-xs">
	<span class="size-1.5 {active ? 'bg-ok' : 'bg-muted-foreground'}" aria-hidden="true"></span>
	{active ? 'Active' : 'Disabled'}
</span>
