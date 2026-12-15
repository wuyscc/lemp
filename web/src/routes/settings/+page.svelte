<script lang="ts">
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import PageRequest from '#lib/components/PageRequest.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import RemoteAccessCard from './RemoteAccessCard.svelte';
	import DatabaseLogging from './DatabaseLogging.svelte';
	import SettingsForm from './SettingsForm.svelte';
	import { can } from '#lib/access.js';
	import SSHSettings from './SSHSettings.svelte';
	import NginxEditor from './nginx/NginxEditor.svelte';

	let { data } = $props();
	const tabs = [
		{ value: 'general', label: 'Server' },
		{ value: 'database', label: 'Database' },
		{ value: 'nginx', label: 'Nginx' },
		{ value: 'ssh', label: 'SSH' }
	];
	const current = $derived(tabs.find((tab) => tab.value === page.url.searchParams.get('tab'))?.value ?? 'general');

	function select(tab: string) {
		if (tab === current) return;
		const url = new URL(page.url.href);
		if (tab === 'general') url.searchParams.delete('tab');
		else url.searchParams.set('tab', tab);
		void goto(url, { reset: false });
	}
</script>

<PageHeader title="Settings" subtitle="Server-wide settings." />
<SegTabs manual label="Settings" {tabs} bind:value={() => current, select}>
	<PageRequest request={data.request} identity={current} label="Loading settings" kind={current === 'nginx' ? 'editor' : 'form'}>
		{#snippet children(result)}
			{#if result.tab === 'general'}
				<SettingsForm timezone={result.timezone} acmeEmail={result.acmeEmail} siteRules={data.rules?.site} user={data.user} />
			{:else if result.tab === 'nginx'}
				<NginxEditor data={result} />
			{:else if result.tab === 'ssh'}
				<SSHSettings initial={result.ssh} editable={can(data.user, 'admin')} />
			{:else}
				<section class="grid max-w-5xl gap-3" aria-labelledby="database-settings">
					<h2 id="database-settings" class="text-sm font-semibold">Database server</h2>
					{#if result.database.error}
						<Alert.Root variant="destructive">Could not load database settings. {result.database.error}</Alert.Root>
					{:else if result.database.info?.engine}
						<RemoteAccessCard access={result.database.info.remote_access ?? null} accounts={result.database.accounts} user={data.user} />
						<DatabaseLogging initial={result.database.logging} user={data.user} />
					{:else}
						<p class="text-xs text-muted-foreground">No database server is installed.</p>
					{/if}
				</section>
			{/if}
		{/snippet}
	</PageRequest>
</SegTabs>
