<script lang="ts">
	import { STATE_LABEL, type JobState } from '#lib/api/tools.js';
	let { state }: { state: JobState } = $props();
</script>

<span class="inline-flex items-center gap-1.5 text-xs">
	<span
		class="size-1.5 {state === 'ok' ? 'bg-ok' : state === 'running' ? 'animate-pulse bg-primary' : 'bg-destructive'}"
		aria-hidden="true"
	></span>
	{STATE_LABEL[state]}
</span>
