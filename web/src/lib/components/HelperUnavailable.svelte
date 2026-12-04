<script lang="ts">
	import { invalidateAll } from '$app/navigation';
	import { Button } from '#lib/components/ui/button/index.js';
	import Panel from '#lib/components/Panel.svelte';
</script>

<Panel title="Helper unavailable">
	<div role="alert" class="flex flex-wrap items-center justify-between gap-3">
		<p class="text-sm">The privileged helper is not reachable. Check that lemp-panel-helper is running.</p>
		<Button variant="outline" onclick={() => invalidateAll()} class="h-9 text-[11px] tracking-[0.14em] uppercase">Retry</Button>
	</div>
</Panel>
