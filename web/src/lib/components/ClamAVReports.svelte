<script lang="ts">
	import { Badge } from '#lib/components/ui/badge/index.js';
	import type { ClamAVReportSummary } from '#lib/api/host-security.js';
	import ClamAVReportFindings from './ClamAVReportFindings.svelte';

	let { reports }: { reports: ClamAVReportSummary[] } = $props();

	function dotClass(report: ClamAVReportSummary): string {
		if (report.error || report.status === 'failed' || report.status === 'error') return 'bg-destructive';
		if (report.finding_count > 0 || report.status === 'infected') return 'bg-destructive';
		return 'bg-ok';
	}
</script>

<ul class="divide-y border">
	{#each reports as report (report.id)}
		<li class="p-3 text-sm">
			<div class="flex flex-wrap items-center justify-between gap-2">
				<div class="flex min-w-0 items-start gap-2">
					<span class="mt-1.5 size-1.5 shrink-0 {dotClass(report)}" aria-hidden="true"></span>
					<div class="flex min-w-0 flex-wrap items-center gap-2">
						<strong class="min-w-0 wrap-anywhere">{report.domain}</strong>
						<Badge
							variant={report.finding_count > 0 || report.error ? 'destructive' : 'outline'}
							class="rounded-none text-[10px] uppercase tracking-wider"
						>
							{report.finding_count > 0 ? `${report.finding_count} ${report.finding_count === 1 ? 'finding' : 'findings'}` : report.status}
						</Badge>
					</div>
				</div>
				<span class="text-xs tabular-nums text-muted-foreground">{new Date(report.at).toLocaleString()}</span>
			</div>
			{#if report.error}<p class="mt-1.5 wrap-anywhere text-xs text-destructive">{report.error}</p>{/if}
			{#if report.finding_count}
				<ClamAVReportFindings id={report.id} count={report.finding_count} />
			{/if}
		</li>
	{/each}
</ul>
