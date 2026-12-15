<script lang="ts">
	import type { ClamAVReportSummary } from '#lib/api/host-security.js';
	import ClamAVReportFindings from './ClamAVReportFindings.svelte';

	let { reports }: { reports: ClamAVReportSummary[] } = $props();
</script>

<ul class="divide-y rounded border">
	{#each reports as report (report.id)}
		<li class="p-3 text-sm">
			<div class="flex flex-wrap items-baseline justify-between gap-2">
				<strong>{report.domain}</strong>
				<span class="capitalize text-muted-foreground">{report.status} · {new Date(report.at).toLocaleString()}</span>
			</div>
			{#if report.error}<p class="mt-1 text-xs text-destructive">{report.error}</p>{/if}
			{#if report.finding_count}
				<ClamAVReportFindings id={report.id} count={report.finding_count} />
			{/if}
		</li>
	{/each}
</ul>
