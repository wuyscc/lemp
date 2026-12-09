<script lang="ts">
	import { goto, invalidate } from '$app/navigation';
	import { page } from '$app/state';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import PageRequest from '#lib/components/PageRequest.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import BackupTab from './BackupTab.svelte';

	let { data } = $props();
	const tab = $derived(data.tab);

	function go(changes: Record<string, string | null>) {
		const u = new URL(page.url.href);
		for (const [k, v] of Object.entries(changes)) {
			if (v) u.searchParams.set(k, v);
			else u.searchParams.delete(k);
		}
		if (!('page' in changes)) u.searchParams.delete('page');
		goto(u);
	}
	const setTab = (v: string) => go({ tab: v === 'runs' || v === 'targets' ? v : null, status: null, site: null });

</script>

<svelte:head><title>Backups · meow</title></svelte:head>

<PageHeader title="Backups" subtitle="Scheduled site and database archives with optional S3 or SFTP copies" />

<SegTabs label="Backups" tabs={[{ value: 'jobs', label: 'Jobs' }, { value: 'runs', label: 'Runs' }, { value: 'targets', label: 'Targets' }]} bind:value={() => tab, setTab}>
	<PageRequest request={data.request} label={'Loading backup ' + tab} identity={tab} retry={() => invalidate('app:backups')}>
		{#snippet children(backup)}
			<BackupTab {backup} request={data.request} rules={data.rules!} ongo={go} />
		{/snippet}
	</PageRequest>
</SegTabs>
