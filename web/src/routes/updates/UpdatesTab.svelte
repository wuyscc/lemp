<script lang="ts">
	import type { ColumnDef } from '@tanstack/table-core';
	import { goto } from '$app/navigation';
	import { ArrowRight, ArrowUpCircle, PackageCheck, PackageSearch, RefreshCw, ShieldAlert } from '@lucide/svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Badge, type BadgeVariant } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import { ApiError } from '#lib/api/client.js';
	import {
		checkPackages, checkSystemPackages, startPackageUpgrade, type PackageScope, type PackageStatus
	} from '#lib/api/system.js';
	import { requestError } from '#lib/errors.js';
	import CopyCommand from '#lib/components/CopyCommand.svelte';
	import { toast } from '#lib/toast.js';
	import {
		advisoryStatusLabel, advisorySummaryBadges, formatAdvisoryComponent, formatAdvisorySeverity,
		groupAdvisoryFindings, hasAdvisories, relativeTime, upgradeCommand, upgradeConfirm, upgradeLabel,
		updatesSummary, versionDiff, type AdvisoryBadgeKey
	} from '#lib/package-updates.js';
	import type { AdvisoryFindingStatus } from '#lib/api/system.js';

	let { scope, initial }: { scope: PackageScope; initial: PackageStatus } = $props();

	let checking = $state(false);
	let checkError = $state('');
	let confirmOpen = $state(false);
	let starting = $state(false);
	let startError = $state('');

	let checked = $state<PackageStatus | null>(null);
	const status = $derived(checked ?? initial);
	const count = $derived(status.updates.length);
	const summary = $derived(updatesSummary(scope, status));
	const command = $derived(upgradeCommand(scope));
	const confirm = $derived(upgradeConfirm(scope, count));
	const failure = $derived(checkError || status.error || '');
	const advisories = $derived(status.advisories);
	const showAdvisories = $derived(hasAdvisories(advisories) || Boolean(advisories?.error));
	const advisoryBadges = $derived(advisories ? advisorySummaryBadges(advisories.summary) : []);
	const advisoryGroups = $derived(advisories ? groupAdvisoryFindings(advisories.findings) : []);

	const SUMMARY_BADGE_VARIANT: Record<AdvisoryBadgeKey, BadgeVariant> = {
		critical: 'destructive',
		kev: 'destructive',
		high: 'default',
		eol: 'destructive',
		medium: 'secondary',
		low: 'outline'
	};

	const STATUS_BADGE_VARIANT: Record<AdvisoryFindingStatus, BadgeVariant> = {
		fix_available: 'default',
		no_fix_yet: 'secondary',
		eol_branch: 'destructive'
	};

	function severityBadgeVariant(severity: string): BadgeVariant {
		switch (severity.toLowerCase()) {
			case 'critical':
				return 'destructive';
			case 'high':
				return 'default';
			case 'medium':
				return 'secondary';
			default:
				return 'outline';
		}
	}

	type PkgUpdate = PackageStatus['updates'][number];

	// Re-render the relative check time while the page stays open.
	let now = $state(Date.now());
	$effect(() => {
		const t = setInterval(() => (now = Date.now()), 30_000);
		return () => clearInterval(t);
	});

	async function check() {
		if (checking) return;
		checking = true;
		checkError = '';
		try {
			checked = await (scope === 'lemp' ? checkPackages() : checkSystemPackages());
			now = Date.now();
		} catch (e) {
			checkError = requestError(e);
		} finally {
			checking = false;
		}
	}

	async function upgrade() {
		if (starting) return;
		starting = true;
		startError = '';
		try {
			const r = await startPackageUpgrade(scope);
			confirmOpen = false;
			await goto(`/tools/jobs/${r.job}?source=updates`);
		} catch (e) {
			if (e instanceof ApiError && e.status === 409) {
				confirmOpen = false;
				toast.error('Another task is running. Try the upgrade again after it finishes.');
			} else {
				startError = requestError(e);
			}
		} finally {
			starting = false;
		}
	}
</script>

<section aria-labelledby="updates-summary-{scope}" class="border bg-card">
	<header class="flex flex-wrap items-start justify-between gap-x-6 gap-y-3 border-b px-4 py-4">
		<div class="grid min-w-0 gap-1">
			<h2 id="updates-summary-{scope}" class="text-base font-semibold sm:text-lg" aria-live="polite">{summary}</h2>
			<p class="text-xs whitespace-nowrap text-muted-foreground">
				{#if checking}
					Checking the repositories…
				{:else if status.checked_at}
					Checked <time datetime={status.checked_at} title={new Date(status.checked_at).toLocaleString()}>{relativeTime(status.checked_at, now)}</time>
				{:else}
					Never checked
				{/if}
			</p>
		</div>
		<Button variant="outline" size="sm" disabled={checking} onclick={check}>
			<RefreshCw class={checking ? 'motion-safe:animate-spin' : undefined} />{checking ? 'Checking…' : 'Check now'}
		</Button>
	</header>

	{#if failure || (status.stale && status.checked_at)}
		<div class="grid gap-2 border-b px-4 py-3">
			{#if failure}
				<Alert.Root variant="destructive" role="alert" class="text-sm">
					<p>The last check failed: {failure}</p>
					{#if status.checked_at}<p class="text-xs">The list below is from the last successful check.</p>{/if}
				</Alert.Root>
			{:else}
				<p role="status" class="border-l-2 border-primary pl-3 text-xs text-muted-foreground">This list is out of date. Check now to see the current versions.</p>
			{/if}
		</div>
	{/if}

	{#if count > 0}
		{#snippet installedCell(row: PkgUpdate)}
			{@const d = versionDiff(row.installed, row.candidate)}
			<span class="text-muted-foreground">{d.common}</span>{d.installed}
		{/snippet}
		{#snippet arrowCell()}
			<ArrowRight class="size-3.5" aria-hidden="true" />
		{/snippet}
		{#snippet candidateCell(row: PkgUpdate)}
			{@const d = versionDiff(row.installed, row.candidate)}
			<span class="text-muted-foreground">{d.common}</span><span class="font-semibold text-primary">{d.candidate}</span>
		{/snippet}
		{@const columns: ColumnDef<PkgUpdate, unknown>[] = [
			{ id: 'name', header: 'Package', meta: { headClass: 'pl-4', cellClass: 'font-medium wrap-anywhere whitespace-normal md:pl-4 max-md:col-span-3 max-md:p-0 max-md:pb-1' }, accessorKey: 'name' },
			{ id: 'installed', header: 'Installed', meta: { cellClass: 'font-mono text-xs wrap-anywhere whitespace-normal max-md:p-0' }, cell: ({ row }) => renderSnippet(installedCell, row.original) },
			{ id: 'arrow', header: 'Changes to', meta: { srOnlyHeader: true, headClass: 'w-6 px-0', cellClass: 'w-6 px-0 text-muted-foreground max-md:p-0' }, cell: () => renderSnippet(arrowCell, undefined) },
			{ id: 'candidate', header: 'Candidate', meta: { headClass: 'pr-4', cellClass: 'font-mono text-xs wrap-anywhere whitespace-normal md:pr-4 max-md:p-0' }, cell: ({ row }) => renderSnippet(candidateCell, row.original) }
		]}
		<DataTable
			data={status.updates}
			{columns}
			bordered={false}
			responsive={false}
			getRowId={(r) => r.name}
			tableClass="max-md:block"
			rowClass={() => 'max-md:grid max-md:grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)] max-md:gap-x-2 max-md:px-4 max-md:py-2.5'}
		/>
	{:else if status.checked_at}
		<EmptyState bare icon={PackageCheck} title="Nothing to upgrade"
			description={scope === 'lemp' ? 'The last check found no newer nginx, PHP or database packages.' : 'The last check found no newer packages on this server.'} />
	{:else}
		<EmptyState bare icon={PackageSearch} title="No check yet"
			description="Check now to ask the package repositories which packages have newer versions." />
	{/if}

	<footer class="flex flex-wrap items-center justify-between gap-3 border-t px-4 py-3">
		<CopyCommand {command} />
		{#if count > 0}
			<Button disabled={checking || starting} onclick={() => { startError = ''; confirmOpen = true; }}>
				<ArrowUpCircle />{upgradeLabel(count)}
			</Button>
		{/if}
	</footer>
</section>

{#if showAdvisories && advisories}
	<section aria-labelledby="advisories-summary-{scope}" class="mt-4 border bg-card">
		<header class="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 border-b px-4 py-4">
			<div class="flex min-w-0 items-center gap-2">
				<ShieldAlert class="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
				<h3 id="advisories-summary-{scope}" class="text-base font-semibold">Security advisories</h3>
			</div>
			{#if advisoryBadges.length > 0}
				<div class="flex flex-wrap items-center gap-1.5">
					{#each advisoryBadges as badge (badge.key)}
						<Badge variant={SUMMARY_BADGE_VARIANT[badge.key]}>{badge.label}</Badge>
					{/each}
				</div>
			{/if}
		</header>

		{#if advisories.error}
			<div class="border-b px-4 py-3">
				<p role="status" class="border-l-2 border-primary pl-3 text-xs text-muted-foreground">
					Advisory feed check failed: {advisories.error}.{advisories.stale ? ' Showing cached advisories.' : ''}
				</p>
			</div>
		{/if}

		{#if advisories.eol.length > 0}
			<div class="grid gap-2 border-b px-4 py-3">
				{#each advisories.eol as notice (`${notice.component}:${notice.package}:${notice.branch}`)}
					<div class="flex flex-wrap items-center justify-between gap-2 text-xs">
						<div class="flex flex-wrap items-center gap-2">
							<Badge variant="destructive">EOL</Badge>
							<span class="font-medium">{formatAdvisoryComponent(notice.component)}</span>
							<span class="font-mono text-muted-foreground">{notice.package} ({notice.installed})</span>
						</div>
						<span class="text-muted-foreground">Branch {notice.branch} reached EOL on {notice.eol_date}</span>
					</div>
				{/each}
			</div>
		{/if}

		{#if advisoryGroups.length > 0}
			<div class="overflow-x-auto">
				<table class="w-full text-left text-sm">
					<thead class="border-b text-xs text-muted-foreground">
						<tr>
							<th class="py-2.5 pl-4 pr-3 font-medium">Component</th>
							<th class="px-3 py-2.5 font-medium">CVE</th>
							<th class="px-3 py-2.5 font-medium">Severity</th>
							<th class="px-3 py-2.5 font-medium">Status</th>
							<th class="py-2.5 pl-3 pr-4 font-medium">Version</th>
						</tr>
					</thead>
					<tbody class="divide-y">
						{#each advisoryGroups as group (`${group.component}:${group.package}`)}
							{#each group.findings as finding, idx (`${finding.id}:${finding.package}`)}
								<tr class="align-top">
									<td class="py-2.5 pl-4 pr-3 font-medium whitespace-nowrap">
										{#if idx === 0}
											<span>{formatAdvisoryComponent(group.component)}</span>
											<span class="ml-1 font-mono text-xs font-normal text-muted-foreground">{group.package}</span>
										{/if}
									</td>
									<td class="px-3 py-2.5 whitespace-nowrap">
										<div class="flex flex-wrap items-center gap-1.5">
											{#if finding.url && /^https?:\/\//i.test(finding.url)}
												<a href={finding.url} target="_blank" rel="noopener noreferrer" class="font-mono text-xs font-medium text-primary underline-offset-4 hover:underline">
													{finding.id}
												</a>
											{:else}
												<span class="font-mono text-xs font-medium">{finding.id}</span>
											{/if}
											{#if finding.kev}
												<Badge variant="destructive">KEV</Badge>
											{/if}
										</div>
									</td>
									<td class="px-3 py-2.5 whitespace-nowrap">
										<Badge variant={severityBadgeVariant(finding.severity)}>{formatAdvisorySeverity(finding.severity)}</Badge>
									</td>
									<td class="px-3 py-2.5 whitespace-nowrap">
										<Badge variant={STATUS_BADGE_VARIANT[finding.status]}>{advisoryStatusLabel(finding.status)}</Badge>
									</td>
									<td class="py-2.5 pl-3 pr-4 font-mono text-xs whitespace-nowrap">
										<span>{finding.installed}</span>
										{#if finding.fixed}
											<ArrowRight class="mx-1 inline size-3 text-muted-foreground" aria-hidden="true" />
											<span class="font-semibold text-primary">{finding.fixed}</span>
										{/if}
									</td>
								</tr>
							{/each}
						{/each}
					</tbody>
				</table>
			</div>
		{/if}
	</section>
{/if}

<Modal bind:open={confirmOpen} title={confirm.title} busy={starting}>
	<div class="grid gap-3 text-sm">
		<p class="text-xs text-muted-foreground">The panel runs this on the server:</p>
		<code class="block overflow-x-auto border bg-background px-2 py-1.5 text-xs whitespace-nowrap">{confirm.command}</code>
		<ul class="grid list-disc gap-1.5 pl-5 text-xs leading-relaxed">
			{#each confirm.lines as line (line)}<li>{line}</li>{/each}
		</ul>
		{#if startError}<Alert.Root variant="destructive" role="alert">{startError}</Alert.Root>{/if}
	</div>
	{#snippet footer()}
		<Button variant="outline" disabled={starting} onclick={() => (confirmOpen = false)}>Cancel</Button>
		<Button disabled={starting} onclick={upgrade}><ArrowUpCircle />{starting ? 'Starting…' : upgradeLabel(count)}</Button>
	{/snippet}
</Modal>
