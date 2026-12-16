<script lang="ts">
	import { untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { Clock, Download, ExternalLink, FileSearch, Play, Plus, RefreshCw, Save, ShieldAlert, X } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { Switch } from '#lib/components/ui/switch/index.js';
	import ClamAVReports from '#lib/components/ClamAVReports.svelte';
	import Field from '#lib/components/Field.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import SitePicker from '#lib/components/SitePicker.svelte';
	import type { SiteSelectionPage } from '#lib/site-selection.svelte.js';
	import { toast } from '#lib/toast.js';
	import { clamAVJobHref, type ClamAVStatus } from '#lib/api/host-security.js';
	import {
		clamavVersionLabel,
		createClamAVSettingsController,
		FEED_NAMES,
		feedDotClass,
		feedStatusLabel,
		hours24,
		JOB_NAMES,
		jobDotClass,
		maxScanTimes,
		minutes60,
		pad2
	} from '#lib/clamav-settings.js';

	const dateTime = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' });

	let { initial, sites }: { initial: ClamAVStatus; sites: SiteSelectionPage } = $props();

	const controller = createClamAVSettingsController({
		initial: untrack(() => initial),
		navigate: (href) => goto(href),
		onChange: (next) => {
			vm = next;
		}
	});
	let vm = $state(controller.state);

	$effect(() => {
		controller.hydrate(initial);
	});

	$effect(() => () => controller.dispose());

	async function save(event: SubmitEvent) {
		event.preventDefault();
		if (await controller.save()) {
			toast.success('ClamAV settings saved');
		}
	}
</script>

<div class="@container grid min-w-0 gap-4">
	{#if vm.error}
		<p class="flex items-start gap-2 border border-destructive/30 bg-destructive/5 p-3 text-sm text-destructive" role="alert">
			<ShieldAlert class="mt-0.5 size-4 shrink-0" />{vm.error}
		</p>
	{/if}

	{#if !vm.current.installed}
		<Panel title="ClamAV">
			<p class="mb-3 text-sm text-muted-foreground">Install ClamAV to scan managed sites for malware.</p>
			<Button disabled={vm.actionsDisabled} onclick={() => controller.dispatch('install')}>
				<Download />{vm.installRunning ? 'Installing…' : 'Install ClamAV'}
			</Button>
		</Panel>
	{:else}
		<section class="min-w-0 border bg-card text-card-foreground" aria-labelledby="clamav-feeds-title">
			<header class="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 border-b px-4 py-3">
				<div class="min-w-0 space-y-0.5">
					<h2 id="clamav-feeds-title" class="text-sm font-semibold">Signature feeds</h2>
					<p class="wrap-anywhere text-xs text-muted-foreground" title={vm.current.version}>
						{clamavVersionLabel(vm.current.version)}
					</p>
				</div>
				<Button variant="outline" size="sm" disabled={vm.actionsDisabled} onclick={() => controller.dispatch('update')}>
					<RefreshCw class={vm.updateRunning ? 'motion-safe:animate-spin' : ''} />{vm.updateRunning ? 'Updating…' : 'Update signatures'}
				</Button>
			</header>

			{#if vm.current.feeds?.length}
				<ul class="divide-y">
					{#each vm.current.feeds as feed (feed.id)}
						<li class="grid gap-x-5 gap-y-2 px-4 py-2.5 @3xl:grid-cols-[minmax(0,1fr)_minmax(0,1fr)] @3xl:items-center">
							<div class="min-w-0 space-y-0.5">
								<p class="wrap-anywhere text-sm font-medium">{FEED_NAMES[feed.id] ?? feed.id}</p>
								<p class="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted-foreground">
									<span class="inline-flex items-center gap-1.5">
										<span class="size-1.5 shrink-0 {feedDotClass(feed.status, feed.enabled, feed.error)}" aria-hidden="true"></span>
										<span class={feed.enabled && feed.error ? 'text-destructive' : 'capitalize'}>
											{feedStatusLabel(feed)}
										</span>
									</span>
									<span class="border-l pl-2">{feed.signed ? 'Signed' : 'Unsigned'}</span>
								</p>
							</div>
							<dl class="grid grid-cols-2 gap-x-3 text-xs text-muted-foreground tabular-nums">
								<div class="min-w-0">
									<dt>Updated</dt>
									<dd class="wrap-anywhere text-card-foreground">
										{#if feed.updated_at}
											<time datetime={feed.updated_at}>{dateTime.format(new Date(feed.updated_at))}</time>
										{:else}
											<span class="text-muted-foreground">Never</span>
										{/if}
									</dd>
								</div>
								<div class="min-w-0">
									<dt>Checked</dt>
									<dd class="wrap-anywhere text-card-foreground">
										{#if feed.checked_at}
											<time datetime={feed.checked_at}>{dateTime.format(new Date(feed.checked_at))}</time>
										{:else}
											<span class="text-muted-foreground">Never</span>
										{/if}
									</dd>
								</div>
							</dl>
							{#if feed.error}<p class="wrap-anywhere text-xs text-destructive @3xl:col-span-2">{feed.error}</p>{/if}
						</li>
					{/each}
				</ul>
			{:else}
				<p class="px-4 py-3 text-sm text-muted-foreground">Signature status is unavailable.</p>
			{/if}
		</section>

		<div class="grid min-w-0 items-start gap-4 @4xl:grid-cols-[minmax(0,1.45fr)_minmax(0,1fr)]">
			<div class="min-w-0">
				<Panel title="Site scans & reports" count={vm.current.reports?.length || undefined}>
					<div class="flex flex-wrap items-end gap-2">
						<div class="min-w-36 max-w-80 flex-1">
							<Field id="clamav-site" label="Scan scope">
								<SitePicker id="clamav-site" initial={sites} value={vm.pickedDomain} byDomain emptyLabel="All sites" onpick={(v) => controller.setPickedDomain(v)} disabled={vm.actionsDisabled} />
							</Field>
						</div>
						<Button disabled={vm.actionsDisabled} onclick={() => controller.dispatch('scan')}><Play />{vm.scanRunning ? 'Scanning…' : 'Scan now'}</Button>
					</div>
					<p class="mt-2 text-xs text-muted-foreground">Scans report findings without deleting or quarantining files.</p>

					<div class="mt-4 border-t pt-3">
						{#if vm.current.reports?.length}
							<ClamAVReports reports={vm.current.reports} />
						{:else}
							<div class="flex items-start gap-3 py-1.5">
								<FileSearch class="mt-0.5 size-4 shrink-0 text-muted-foreground" />
								<div>
									<p class="text-sm font-medium">No scan reports yet</p>
									<p class="mt-0.5 text-xs text-muted-foreground">Run a scan to see results by site.</p>
								</div>
							</div>
						{/if}
					</div>

					{#if vm.jobs.length}
						<div class="mt-4 border-t pt-3">
							<h3 class="text-xs font-semibold">Recent jobs</h3>
							<ul class="mt-1 divide-y" aria-live="polite">
								{#each vm.jobs as job (job.kind)}
									<li class="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 py-2.5 last:pb-0">
										<div class="flex min-w-0 items-start gap-2">
											<span class="mt-1.5 size-1.5 shrink-0 {jobDotClass(job.state)}" aria-hidden="true"></span>
											<div class="min-w-0">
												<p class="wrap-anywhere text-sm font-medium">{JOB_NAMES[job.kind]}</p>
												<p class="flex flex-wrap gap-x-2 text-xs tabular-nums text-muted-foreground">
													<span class="capitalize {job.state === 'failed' || job.state === 'interrupted' ? 'text-destructive' : ''}">{job.state}</span>
													{#if job.at}<time datetime={job.at}>{dateTime.format(new Date(job.at))}</time>{/if}
												</p>
											</div>
										</div>
										{#if job.id}
											<a class="inline-flex items-center gap-1 text-xs text-primary underline-offset-4 hover:underline focus-visible:underline" href={clamAVJobHref(job.id)} aria-label={'View ' + JOB_NAMES[job.kind] + ' output'}>
												View output<ExternalLink class="size-3" />
											</a>
										{/if}
									</li>
								{/each}
							</ul>
						</div>
					{/if}
				</Panel>
			</div>

			<div class="min-w-0">
				<Panel title="Scan settings">
					<form onsubmit={save} class="space-y-4">
						<div>
							<div class="flex items-start justify-between gap-3">
								<div class="min-w-0">
									<label for="clamav-daily" class="cursor-pointer text-sm font-medium">Daily scans</label>
									<p id="clamav-daily-description" class="mt-1 text-xs text-muted-foreground">
										Update signatures and scan all active managed sites.
									</p>
								</div>
								<Switch
									id="clamav-daily"
									bind:checked={() => vm.daily, (v) => controller.setDaily(v)}
									disabled={vm.actionsDisabled}
									aria-describedby="clamav-daily-description"
								/>
							</div>

							{#if vm.daily}
								<fieldset disabled={vm.actionsDisabled} class="mt-3 min-w-0 space-y-2">
									<legend class="text-xs text-muted-foreground">Scan times (server time, 24-hour)</legend>
									<div class="flex flex-wrap items-center gap-2">
										{#each vm.times as slot, i (i)}
											<div class="inline-flex h-8 items-center gap-1 border bg-background px-2 text-sm tabular-nums">
												<Clock class="mr-0.5 size-3.5 shrink-0 text-muted-foreground" />
												<label for={`clamav-hour-${i}`} class="sr-only">Scan hour {i + 1}</label>
												<select
													id={`clamav-hour-${i}`}
													class="bg-transparent focus-visible:outline focus-visible:outline-ring disabled:opacity-50"
													bind:value={() => slot.hour, (v) => controller.setTimeHour(i, Number(v))}
												>
													{#each hours24 as h (h)}<option value={h}>{pad2(h)}</option>{/each}
												</select>
												<span class="text-muted-foreground">:</span>
												<label for={`clamav-minute-${i}`} class="sr-only">Scan minute {i + 1}</label>
												<select
													id={`clamav-minute-${i}`}
													class="bg-transparent focus-visible:outline focus-visible:outline-ring disabled:opacity-50"
													bind:value={() => slot.minute, (v) => controller.setTimeMinute(i, Number(v))}
												>
													{#each minutes60 as m (m)}<option value={m}>{pad2(m)}</option>{/each}
												</select>
												{#if vm.times.length > 1}
													<Button type="button" variant="ghost" size="icon-xs" class="-mr-1 text-muted-foreground hover:text-destructive" aria-label={`Remove scan time ${pad2(slot.hour)}:${pad2(slot.minute)}`} onclick={() => controller.removeTime(i)}>
														<X />
													</Button>
												{/if}
											</div>
										{/each}
										<Button type="button" variant="outline" size="sm" disabled={vm.actionsDisabled || vm.times.length >= maxScanTimes} onclick={() => controller.addTime()}>
											<Plus />Add time
										</Button>
									</div>
								</fieldset>
							{/if}
						</div>

						<div class="border-t pt-3">
							<fieldset class="min-w-0">
								<legend class="text-sm font-medium">Third-party definitions</legend>
								<p class="mt-1 mb-2 text-xs text-muted-foreground">These optional feeds are unsigned.</p>
								<div class="divide-y">
									<label for="clamav-interserver" class="flex cursor-pointer items-center gap-2.5 py-2 text-sm">
										<Checkbox
											id="clamav-interserver"
											bind:checked={() => vm.interserver, (v) => controller.setInterserver(v)}
											disabled={vm.actionsDisabled}
										/>
										<span>InterServer</span>
									</label>
									<label for="clamav-lmd" class="flex cursor-pointer items-center gap-2.5 py-2 text-sm">
										<Checkbox
											id="clamav-lmd"
											bind:checked={() => vm.lmd, (v) => controller.setLmd(v)}
											disabled={vm.actionsDisabled}
										/>
										<span>Linux Malware Detect</span>
									</label>
								</div>
							</fieldset>
						</div>

						<div class="flex flex-wrap items-center justify-between gap-2 border-t pt-3">
							<Button type="submit" disabled={vm.actionsDisabled || !vm.changed}><Save />Save settings</Button>
							{#if vm.changed}<span class="text-xs text-muted-foreground">Unsaved changes</span>{/if}
						</div>
					</form>
				</Panel>
			</div>
		</div>
	{/if}
</div>
