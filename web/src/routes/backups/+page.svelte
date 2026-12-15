<script lang="ts">
	import PageHeader from '#lib/components/PageHeader.svelte';
	import PageRequest from '#lib/components/PageRequest.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import { localTabs } from '#lib/local-tabs.svelte.js';
	import { tabRequest } from '#lib/request-state.svelte.js';
	import { loadBackupTab } from './load-tab.js';
	import BackupTab from './BackupTab.svelte';

	let { data } = $props();
	const tabs = localTabs(['jobs', 'runs', 'targets'] as const, { runs: ['status', 'site', 'sort', 'page'] });
	const backupData = tabRequest(tabs, 'app:backups', () => data.revision,
		(tab, params) => loadBackupTab(fetch, params, tab));
</script>

<svelte:head><title>Backups · meow</title></svelte:head>
<PageHeader title="Backups" subtitle="Scheduled site and database archives with optional S3 or SFTP copies" />

<SegTabs manual label="Backups" tabs={[{ value: 'jobs', label: 'Jobs' }, { value: 'runs', label: 'Runs' }, { value: 'targets', label: 'Targets' }]} bind:value={() => tabs.tab, tabs.select}>
	<PageRequest {...backupData.source} label={'Loading backup ' + tabs.tab}>
		{#snippet children(backup, request)}
			<BackupTab {backup} {request} refresh={backupData.retry} rules={data.rules!} params={tabs.params} ongo={tabs.update} />
		{/snippet}
	</PageRequest>
</SegTabs>
