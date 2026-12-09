<script lang="ts">
	import { Button } from '#lib/components/ui/button/index.js';

	let { message, retry }: { message: string; retry: () => void } = $props();
</script>

<div class="flex flex-wrap items-center gap-x-3 gap-y-1 py-2 text-sm">
	<p role="alert" class="text-destructive">{message}</p>
	<Button variant="outline" size="sm" onclick={retry}>Retry</Button>
</div>
