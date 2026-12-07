<script lang="ts">
	import type { ServiceStatus } from '#lib/api/system.js';
	import { STATUS_LABEL } from '#lib/format.js';
	import { SERVICE_STATUS_DOT } from '#lib/status.js';
	let { status }: { status: ServiceStatus } = $props();
</script>

<span class="inline-flex items-center gap-1.5 text-xs">
	<span class="size-1.5 {SERVICE_STATUS_DOT[status]}" aria-hidden="true"></span>
	{STATUS_LABEL[status]}
</span>
