<script lang="ts">
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { Table } from '#lib/components/ui/table/index.js';
	import { onMount } from 'svelte';
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { goto, invalidateAll } from '$app/navigation';
	import { page } from '$app/state';
	import { Activity, Bell, Clock, Save } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Field from '#lib/components/Field.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import StatCard from '#lib/components/StatCard.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import HelperUnavailable from '#lib/components/HelperUnavailable.svelte';
	import MonitoringChannels from '#lib/components/MonitoringChannels.svelte';
	import { formError as mapFormError } from '#lib/errors.js';
	import { settingsSchema } from '#lib/schemas/monitoring.js';
	import { KIND_LABEL, STATUS_LABEL, ago, duration, errorText, stamp, updateMonitoringSettings } from '#lib/api/monitoring.js';
	import { MONITOR_STATUS_DOT } from '#lib/status.js';

	let { data } = $props();
	const tab = $derived(page.url.searchParams.get('tab') === 'channels' ? 'channels' : page.url.searchParams.get('tab') === 'settings' ? 'settings' : 'status');
	function setTab(v: string) {
		const u = new URL(page.url.href);
		if (v === 'channels' || v === 'settings') u.searchParams.set('tab', v);
		else u.searchParams.delete('tab');
		goto(u);
	}

	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const th = 'px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase';
	const td = 'px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5';

	// The checks run every interval in the panel process; keep the view fresh.
	onMount(() => {
		const t = setInterval(() => {
			if (tab === 'status') invalidateAll();
		}, 15000);
		return () => clearInterval(t);
	});

	const st = $derived(data.status);
	const failing = $derived(st.checks.filter((c) => c.status === 'failing').length);
	const helperDown = $derived(st.checks.some((c) => c.kind === 'helper' && c.status === 'failing'));
	const nameOf = (key: string) => st.checks.find((c) => c.key === key)?.name ?? key.split(':').slice(1).join(':');

	// ---- settings ----
	let saved = $state(false);
	let formError = $state('');
	// Initial values only; a save re-reads the page data.
	// svelte-ignore state_referenced_locally
	const sf = superForm(defaults(data.settings, zod4(settingsSchema)), {
		SPA: true,
		validators: zod4Client(settingsSchema),
		resetForm: false,
		async onUpdate({ form }) {
			formError = '';
			saved = false;
			if (!form.valid) return;
			try {
				await updateMonitoringSettings(form.data);
			} catch (e) {
				formError = mapFormError(form, e);
				return;
			}
			saved = true;
			await invalidateAll();
		}
	});
	const { form, errors, enhance, submitting } = sf;
</script>

<PageHeader title="Monitoring" subtitle="Service, disk, certificate and site checks with alerts to email, Telegram or a webhook" />

<SegTabs label="Monitoring"
		tabs={[
			{ value: 'status', label: `Status${failing ? ` (${failing})` : ''}` },
			{ value: 'channels', label: `Channels (${data.channels.length})` },
			{ value: 'settings', label: 'Settings' }
		]}
		bind:value={() => tab, setTab}>


{#if tab === 'status'}
	{#if helperDown}
		<div class="mb-6"><HelperUnavailable /></div>
	{/if}
	<div class="grid gap-px border bg-border sm:grid-cols-3">
		<StatCard label="Failing checks" icon={Activity} value={failing} caption={`${st.checks.length} checks in total`} />
		<StatCard label="Open incidents" icon={Bell} value={st.open_incidents.length} caption={st.channels === 0 ? 'No channel enabled: nobody is notified' : `${st.channels} ${st.channels === 1 ? 'channel' : 'channels'} enabled`} />
		<StatCard label="Last check" icon={Clock} value={st.last_run ? ago(st.last_run) : undefined} unit={st.last_run ? 'ago' : undefined} caption={st.enabled ? `Every ${data.settings.interval_seconds} s` : 'Monitoring is turned off'} />
	</div>

	<div class="mt-6 grid gap-6">
		<Panel title="Checks" count={st.checks.length}>
			{#if st.checks.length === 0}
				<p class="text-xs text-muted-foreground">{st.enabled ? 'No check has run yet.' : 'Monitoring is turned off in Settings.'}</p>
			{:else}
				<Table class="w-full text-sm max-md:block">
					<thead class="border-b max-md:sr-only">
						<tr>
							<th scope="col" class={th}>Check</th>
							<th scope="col" class={th}>Status</th>
							<th scope="col" class={th}>Detail</th>
							<th scope="col" class={th}>Since</th>
							<th scope="col" class={th}>Last checked</th>
						</tr>
					</thead>
					<tbody class="max-md:block">
						{#each st.checks as c (c.key)}
							<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:py-2">
								<td class="{td} font-medium">{c.name} <span class="ml-1 align-middle"><Chip>{KIND_LABEL[c.kind]}</Chip></span></td>
								<td class={td}>
									<span class="inline-flex items-center gap-1.5 text-xs"><span class="size-1.5 {MONITOR_STATUS_DOT[c.status]}" aria-hidden="true"></span>{STATUS_LABEL[c.status]}</span>
								</td>
								<td class="{td} text-xs {c.status === 'failing' ? 'text-destructive' : 'text-muted-foreground'}">{c.status === 'unknown' ? 'Cannot be determined right now' : errorText(c.error) || '—'}</td>
								<td class="{td} text-xs tabular-nums">{stamp(c.since)}</td>
								<td class="{td} text-xs tabular-nums text-muted-foreground">{ago(c.last_checked)} ago</td>
							</tr>
						{/each}
					</tbody>
				</Table>
			{/if}
		</Panel>

		<Panel title="Open incidents" count={st.open_incidents.length}>
			{#if st.open_incidents.length === 0}
				<p class="text-xs text-muted-foreground">No open incidents.</p>
			{:else}
				<ul class="grid gap-2 text-sm">
					{#each st.open_incidents as i (i.id)}
						<li class="flex flex-wrap items-center justify-between gap-x-3 gap-y-0.5">
							<span class="flex min-w-0 items-center gap-2"><span class="size-1.5 shrink-0 bg-destructive" aria-hidden="true"></span><span class="break-words">{i.message}</span></span>
							<span class="shrink-0 text-xs text-muted-foreground tabular-nums">since {stamp(i.opened_at)}</span>
						</li>
					{/each}
				</ul>
			{/if}
		</Panel>

		<Panel title="History" count={st.recent_incidents.length ? `last ${st.recent_incidents.length}` : undefined}>
			{#if st.recent_incidents.length === 0}
				<p class="text-xs text-muted-foreground">No closed incidents yet.</p>
			{:else}
				<ul class="grid gap-2 text-sm">
					{#each st.recent_incidents as i (i.id)}
						<li class="flex flex-wrap items-center justify-between gap-x-3 gap-y-0.5">
							<span class="min-w-0 break-words">{i.message} <span class="text-xs text-muted-foreground">({nameOf(i.key)})</span></span>
							<span class="shrink-0 text-xs text-muted-foreground tabular-nums">{stamp(i.opened_at)} · {duration(i.opened_at, i.closed_at ?? i.opened_at)}</span>
						</li>
					{/each}
				</ul>
			{/if}
		</Panel>
	</div>
{:else if tab === 'channels'}
	<MonitoringChannels channels={data.channels} siteRules={data.rules!.site} />
{:else}
	<Panel title="Thresholds and timing">
		<form method="POST" use:enhance novalidate class="grid max-w-xl gap-4">
			<label class="flex items-center gap-2 text-sm"><Checkbox bind:checked={$form.enabled} />Run checks</label>
			<div class="grid items-start gap-4 sm:grid-cols-2">
				<Field id="s-interval" label="Check interval (seconds)" error={$errors.interval_seconds} hint="30 to 3600.">
					<Input id="s-interval" type="number" bind:value={$form.interval_seconds} aria-invalid={$errors.interval_seconds ? 'true' : undefined} />
				</Field>
				<Field id="s-failures" label="Consecutive failures" error={$errors.failures} hint="Failed checks in a row before an incident opens. One success closes it.">
					<Input id="s-failures" type="number" bind:value={$form.failures} aria-invalid={$errors.failures ? 'true' : undefined} />
				</Field>
				<Field id="s-disk" label="Disk usage alert (%)" error={$errors.disk_percent} hint="Usage of the sites volume at or above this fails.">
					<Input id="s-disk" type="number" bind:value={$form.disk_percent} aria-invalid={$errors.disk_percent ? 'true' : undefined} />
				</Field>
				<Field id="s-cert" label="Certificate expiry (days)" error={$errors.cert_days} hint="Certificates with this many days left or fewer fail.">
					<Input id="s-cert" type="number" bind:value={$form.cert_days} aria-invalid={$errors.cert_days ? 'true' : undefined} />
				</Field>
				<Field id="s-cool" label="Alert cooldown (minutes)" error={$errors.cooldown_minutes} hint="Minimum gap between alerts of one check. At most 20 alerts per hour overall.">
					<Input id="s-cool" type="number" bind:value={$form.cooldown_minutes} aria-invalid={$errors.cooldown_minutes ? 'true' : undefined} />
				</Field>
			</div>
			<p class="text-xs text-muted-foreground">Site probes are switched on per site under Sites, General.</p>
			{#if formError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{formError}</p>{/if}
			<div class="flex items-center gap-3">
				<Button type="submit" disabled={$submitting} class="h-9 {btn}"><Save />Save</Button>
				{#if saved}<span role="status" class="text-xs text-ok">Saved.</span>{/if}
			</div>
		</form>
	</Panel>
{/if}

</SegTabs>
