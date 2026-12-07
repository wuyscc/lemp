<script lang="ts">
	import { STATUS_DOT, STATUS_LABEL, type ServiceStatus } from '#lib/api/system.js';
	let { status }: { status: ServiceStatus } = $props();
</script>

<span class="inline-flex items-center gap-1.5 text-xs">
	<span class="size-1.5 {STATUS_DOT[status]}" aria-hidden="true"></span>
	{STATUS_LABEL[status]}
</span>
