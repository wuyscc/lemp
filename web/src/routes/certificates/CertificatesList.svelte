<script lang="ts">
	import EmptyState from '#lib/components/EmptyState.svelte';
	import SitePicker from '#lib/components/SitePicker.svelte';
	import { untrack } from 'svelte';
	import Pager from '#lib/components/Pager.svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { goto, invalidateAll } from '$app/navigation';
	import { page } from '$app/state';
	import { Paperclip, Plus, RefreshCw, Search, Trash2, Upload } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Textarea } from '#lib/components/ui/textarea/index.js';
	import { Progress } from '#lib/components/ui/progress/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import SortHeader from '#lib/components/SortHeader.svelte';
	import { wwwSkippedMessage } from '#lib/www.js';
	import { certAccept, readCertFile, type CertFileKind } from '#lib/cert-files.js';
	import { daysText, deleteCert, issueCert, listCerts, meterValue, renewCert, SOURCE_LABEL, STATUS_LABEL, uploadCert, type Cert } from '#lib/api/certs.js';
	import { CERT_STATUS_DOT } from '#lib/status.js';
	import { issueSchema, uploadSchema } from '#lib/schemas/certs.js';
	import { formError, requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.js';

	import type { PageData } from './$types';

	let { data }: { data: PageData & NonNullable<Awaited<PageData['request']>['value']> } = $props();
	// svelte-ignore state_referenced_locally
	const siteRules = data.rules!.site;
	const issueSch = issueSchema(siteRules);
	const uploadSch = uploadSchema(siteRules);
	const params = $derived(page.url.searchParams);
	const sort = $derived(params.get('sort') ?? 'not_after');
	let q = $derived(page.url.searchParams.get('q') ?? '');
	let issueOpen = $state(false);
	let uploadOpen = $state(false);
	let issueError = $state('');
	let skippedNotice = $state('');
	let uploadError = $state('');

	function go(changes: Record<string, string | null>) {
		const u = new URL(page.url.href);
		for (const [k, v] of Object.entries(changes)) {
			if (v) u.searchParams.set(k, v);
			else u.searchParams.delete(k);
		}
		if (!('page' in changes)) u.searchParams.delete('page');
		goto(u);
	}
	const toggleSort = (f: string) => go({ sort: sort === f ? `-${f}` : f === 'not_after' && sort === `-${f}` ? null : f });

	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const td = 'max-md:block max-md:px-0 max-md:py-0.5 max-md:wrap-anywhere';

	const issue = superForm(defaults({ domain: '', email: '' }, zod4(issueSch)), {
		SPA: true,
		invalidateAll: false,
		dataType: 'json',
		validators: zod4Client(issueSch),
		resetForm: false,
		async onUpdate({ form }) {
			issueError = '';
			skippedNotice = '';
			if (!form.valid) return;
			try {
				const issued = await issueCert({ domain: form.data.domain, email: form.data.email });
				skippedNotice = wwwSkippedMessage(form.data.domain, issued?.www_skipped);
			} catch (e) {
				issueError = formError(form, e);
				return;
			}
			issueOpen = false;
			await invalidateAll();
			toast.success(`Issued certificate for ${form.data.domain}`);
		}
	});
	const upload = superForm(defaults({ domain: '', cert: '', key: '' }, zod4(uploadSch)), {
		SPA: true,
		invalidateAll: false,
		dataType: 'json',
		validators: zod4Client(uploadSch),
		resetForm: false,
		async onUpdate({ form }) {
			uploadError = '';
			if (!form.valid) return;
			try {
				await uploadCert({ domain: form.data.domain, cert: form.data.cert, key: form.data.key });
			} catch (e) {
				uploadError = formError(form, e);
				return;
			}
			uploadOpen = false;
			await invalidateAll();
			toast.success(`Uploaded certificate for ${form.data.domain}`);
		}
	});
	const { form: iForm, errors: iErrors, enhance: iEnhance, submitting: iSubmitting, reset: iReset } = issue;
	const { form: uForm, errors: uErrors, enhance: uEnhance, submitting: uSubmitting, reset: uReset } = upload;
	function openIssue() {
		iReset();
		issueError = '';
		issueOpen = true;
	}
	function openUpload() {
		uReset();
		uploadError = '';
		fileError = { cert: '', key: '' };
		replaceExisting = false;
		uploadOpen = true;
	}

	// An existing certificate for the chosen domain: offer it before replacing it.
	let existing = $state<Cert | null>(null);
	let replaceExisting = $state(false);
	let lookup = 0;
	$effect(() => {
		const domain = $uForm.domain;
		const n = ++lookup;
		existing = null;
		replaceExisting = false;
		if (!uploadOpen || !domain) return;
		listCerts(`filter[domain]=${encodeURIComponent(domain)}&per_page=1`)
			.then((r) => { if (n === lookup) existing = r.data.find((c) => c.domain === domain) ?? null; })
			.catch(() => { if (n === lookup) existing = null; });
	});
	const existingSiteID = $derived(data.sites.items.find((s) => s.domain === existing?.domain)?.id);
	const blocked = $derived(!!existing && (existing.source === 'acme' || !replaceExisting));

	let fileError = $state<Record<CertFileKind, string>>({ cert: '', key: '' });
	async function attach(kind: CertFileKind, e: Event) {
		const input = e.currentTarget as HTMLInputElement;
		const file = input.files?.[0];
		input.value = '';
		if (!file) return;
		const r = await readCertFile(kind, file);
		fileError[kind] = r.error;
		if (!r.error) $uForm[kind] = r.text;
	}

	let toRenew = $state<Cert | null>(null);
	let toDelete = $state<Cert | null>(null);
	let confirm = $state('');
	let busy = $state(false);
	let actionError = $state('');
	async function act(run: () => Promise<void>, done: () => void, successMsg: string) {
		busy = true;
		actionError = '';
		try {
			await run();
		} catch (e) {
			actionError = requestError(e);
			toast.error(actionError);
			return;
		} finally {
			busy = false;
		}
		done();
		await invalidateAll();
		toast.success(successMsg);
	}
	const renew = () => toRenew && act(() => renewCert(toRenew!.domain), () => (toRenew = null), `Renewed certificate for ${toRenew.domain}`);
	const remove = () => toDelete && act(() => deleteCert(toDelete!.domain), () => (toDelete = null), `Deleted certificate for ${toDelete.domain}`);
	const fmt = (iso: string) => iso.slice(0, 10);
	$effect(() => {
		if (!page.url.searchParams.has('add')) return;
		untrack(() => {
			const url = new URL(page.url.href);
			url.searchParams.delete('add');
			void goto(url, { shallow: true, replace: true, state: page.state });
			openIssue();
		});
	});
</script>

<svelte:head><title>Certificates · meow</title></svelte:head>

<PageHeader title="Certificates" subtitle="Let's Encrypt and uploaded TLS certificates">
	<Button variant="outline" onclick={openUpload} class="h-9 {btn}"><Upload />Upload</Button>
	<Button onclick={openIssue} class="h-9 {btn}"><Plus />Issue</Button>
</PageHeader>

{#if skippedNotice}
	<Alert.Root variant="notice" layout="bar" role="status" class="mb-4 text-sm">
		<p>{skippedNotice}</p>
		<Button variant="outline" size="sm" onclick={() => (skippedNotice = '')}>Dismiss</Button>
	</Alert.Root>
{/if}

<form
	role="search"
	class="flex flex-wrap items-end gap-3 pb-4"
	onsubmit={(e) => {
		e.preventDefault();
		go({ q: q.trim() || null });
	}}
>
	<div class="grid min-w-48 flex-1 gap-1.5 sm:max-w-sm">
		<label for="q" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Search domains</label>
		<Input id="q" type="search" bind:value={q} placeholder="example.com" autocomplete="off" />
	</div>
	<div class="grid gap-1.5">
		<label for="status" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Status</label>
		<NativeSelect id="status" class="w-36" value={params.get('status') ?? ''} onchange={(e) => go({ status: e.currentTarget.value || null })}>
			<option value="">All</option>
			<option value="valid">Valid</option>
			<option value="expiring">Expiring</option>
			<option value="expired">Expired</option>
		</NativeSelect>
	</div>
	<div class="grid gap-1.5">
		<label for="source" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Source</label>
		<NativeSelect id="source" class="w-40" value={params.get('source') ?? ''} onchange={(e) => go({ source: e.currentTarget.value || null })}>
			<option value="">All</option>
			<option value="acme">Let's Encrypt</option>
			<option value="custom">Uploaded</option>
		</NativeSelect>
	</div>
	<Button type="submit" variant="outline" class="h-9 {btn}"><Search />Search</Button>
</form>

{#if data.certs.length === 0}
	{#if data.meta.total > 0}
		<EmptyState title="No certificates on this page" description="This page is past the last certificate.">
			{#snippet actions()}<Button variant="outline" onclick={() => go({ page: null })}>Back to first page</Button>{/snippet}
		</EmptyState>
	{:else if params.get('q') || params.get('status') || params.get('source')}
		<EmptyState title="No certificates match" description="No certificate matches these filters. Widen or clear them to see more." />
	{:else}
		<EmptyState title="No certificates yet" description="Issue a certificate to serve a site over HTTPS.">
			{#snippet actions()}<Button onclick={openIssue}><Plus />Issue certificate</Button>{/snippet}
		</EmptyState>
	{/if}
{:else}
	<div class="border bg-card">
		<Table.Root class="max-md:block">
			<Table.Header class="max-md:sr-only">
				<Table.Row>
					<SortHeader field="domain" label="Domain" {sort} ontoggle={toggleSort} />
					<SortHeader field="status" label="Status" {sort} ontoggle={toggleSort} />
					<SortHeader field="not_after" label="Days left" {sort} ontoggle={toggleSort} />
					<SortHeader field="source" label="Source" {sort} ontoggle={toggleSort} />
					<Table.Head>Issued</Table.Head>
					<Table.Head>Expires</Table.Head>
					<Table.Head><span class="sr-only">Actions</span></Table.Head>
				</Table.Row>
			</Table.Header>
			<Table.Body class="max-md:block">
				{#each data.certs as c (c.domain)}
					<Table.Row class="max-md:block max-md:p-3">
						<Table.Cell class="{td} font-medium">{c.domain}</Table.Cell>
						<Table.Cell class={td}>
							<span class="inline-flex items-center gap-1.5 text-xs">
								<span class="size-1.5 {CERT_STATUS_DOT[c.status]}" aria-hidden="true"></span>
								{c.status === 'expiring' ? 'Expiring <14d' : STATUS_LABEL[c.status]}
							</span>
						</Table.Cell>
						<Table.Cell class={td}>
							<div class="flex items-center gap-2 md:w-40">
								<Progress
									value={meterValue(c.days_left)}
									aria-label="Days left for {c.domain}"
									class="h-1 flex-1 rounded-none {c.status === 'expired' ? '[&_[data-slot=progress-indicator]]:bg-destructive' : c.status === 'valid' ? '[&_[data-slot=progress-indicator]]:bg-ok' : ''}"
								/>
								<span class="w-12 text-right text-xs tabular-nums">{daysText(c)}</span>
							</div>
						</Table.Cell>
						<Table.Cell class={td}><Chip>{SOURCE_LABEL[c.source]}</Chip></Table.Cell>
						<Table.Cell class="{td} text-muted-foreground"><span class="md:hidden">Issued </span><time datetime={c.not_before}>{fmt(c.not_before)}</time></Table.Cell>
						<Table.Cell class="{td} text-muted-foreground"><span class="md:hidden">Expires </span><time datetime={c.not_after}>{fmt(c.not_after)}</time></Table.Cell>
						<Table.Cell class="text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
							<span class="inline-flex gap-1">
								{#if c.source === 'acme'}
									<Button variant="outline" size="icon-sm" aria-label="Renew {c.domain}" onclick={() => { actionError = ''; toRenew = c; }}><RefreshCw /></Button>
								{/if}
								<Button variant="outline" size="icon-sm" aria-label="Delete certificate for {c.domain}" onclick={() => { confirm = ''; actionError = ''; toDelete = c; }}><Trash2 /></Button>
							</span>
						</Table.Cell>
					</Table.Row>
				{/each}
			</Table.Body>
		</Table.Root>
	</div>
	<Pager meta={data.meta} noun="certificate" ongo={go} />
{/if}

<Modal bind:open={issueOpen} title="Issue Let's Encrypt certificate">
	<form method="POST" use:iEnhance novalidate class="grid gap-4">
		<Field id="issue-domain" label="Domain" error={$iErrors.domain} hint="Active sites only. DNS must point here and port 80 must be reachable.">
			<SitePicker id="issue-domain" initial={data.sites} byDomain value={$iForm.domain} emptyLabel="Select a site" onpick={(v) => ($iForm.domain = v)} invalid={!!$iErrors.domain} describedby="issue-domain-hint{$iErrors.domain ? ' issue-domain-err' : ''}" />
		</Field>
		<Field id="issue-email" label="Contact email" error={$iErrors.email} hint="Used by Let's Encrypt for expiry notices.">
			<Input id="issue-email" type="email" bind:value={$iForm.email} autocomplete="email" spellcheck="false" aria-invalid={$iErrors.email ? 'true' : undefined} aria-describedby="issue-email-hint{$iErrors.email ? ' issue-email-err' : ''}" />
		</Field>
		{#if issueError}<Alert.Root variant="destructive">{issueError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (issueOpen = false)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$iSubmitting} class={btn}><Plus />{$iSubmitting ? 'Issuing…' : 'Issue certificate'}</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={uploadOpen} title="Upload certificate">
	<form method="POST" use:uEnhance novalidate class="grid gap-4">
		<Field id="up-domain" label="Domain" error={$uErrors.domain}>
			<SitePicker id="up-domain" initial={data.sites} byDomain value={$uForm.domain} emptyLabel="Select a site" onpick={(v) => ($uForm.domain = v)} invalid={!!$uErrors.domain} describedby={$uErrors.domain ? 'up-domain-err' : undefined} />
		</Field>
		{#if existing}
			<Alert.Root role="status" variant="notice" class="bg-card">
				<div class="grid gap-2 text-sm">
					<p>
						A {existing.source === 'acme' ? "Let's Encrypt" : 'custom'} certificate for <strong>{existing.domain}</strong> already exists
						({STATUS_LABEL[existing.status].toLowerCase()}, {daysText(existing)} left).
					</p>
					{#if existing.source === 'acme'}
						<p class="text-xs text-muted-foreground">A Let's Encrypt certificate cannot be replaced by an upload. Use it, or delete it first.</p>
					{/if}
					<div class="flex flex-wrap gap-2">
						<Button type="button" class={btn} onclick={() => { uploadOpen = false; goto(existingSiteID ? `/sites/${existingSiteID}?tab=network` : '/sites'); }}>Use existing certificate</Button>
						{#if existing.source === 'custom'}
							<Button type="button" variant={replaceExisting ? 'default' : 'outline'} class={btn} onclick={() => (replaceExisting = !replaceExisting)}>{replaceExisting ? 'Replacing' : 'Replace it'}</Button>
						{/if}
					</div>
				</div>
			</Alert.Root>
		{/if}
		<Field id="up-cert" label="Certificate chain (PEM)" error={$uErrors.cert || fileError.cert} hint="Leaf first, then intermediates.">
			<label class="mb-1 inline-flex w-fit cursor-pointer items-center gap-1.5 border px-2 py-1 text-xs hover:bg-accent">
				<Paperclip class="size-3.5" aria-hidden="true" />Attach file
				<input type="file" class="sr-only" accept={certAccept('cert')} onchange={(e) => attach('cert', e)} />
			</label>
			<Textarea id="up-cert" bind:value={$uForm.cert} rows={6} spellcheck="false" autocomplete="off" class="font-mono text-xs" aria-invalid={$uErrors.cert ? 'true' : undefined} aria-describedby="up-cert-hint{$uErrors.cert ? ' up-cert-err' : ''}" />
		</Field>
		<Field id="up-key" label="Private key (PEM)" error={$uErrors.key || fileError.key} hint="Unencrypted RSA 2048-8192 or ECDSA P-256/P-384. The key must match the certificate.">
			<label class="mb-1 inline-flex w-fit cursor-pointer items-center gap-1.5 border px-2 py-1 text-xs hover:bg-accent">
				<Paperclip class="size-3.5" aria-hidden="true" />Attach file
				<input type="file" class="sr-only" accept={certAccept('key')} onchange={(e) => attach('key', e)} />
			</label>
			<Textarea id="up-key" bind:value={$uForm.key} rows={6} spellcheck="false" autocomplete="off" class="font-mono text-xs" aria-invalid={$uErrors.key ? 'true' : undefined} aria-describedby="up-key-hint{$uErrors.key ? ' up-key-err' : ''}" />
		</Field>
		{#if uploadError}<Alert.Root variant="destructive">{uploadError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (uploadOpen = false)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$uSubmitting || blocked} class={btn}><Upload />Upload</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => toRenew !== null, (v) => { if (!v) toRenew = null; }} title="Renew certificate">
	<div class="grid gap-4">
		<p class="text-sm">Request a new Let's Encrypt certificate for <strong>{toRenew?.domain}</strong>. This can take up to a few minutes.</p>
		{#if actionError}<Alert.Root variant="destructive">{actionError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (toRenew = null)} class={btn}>Cancel</Button>
			<Button disabled={busy} onclick={renew} class={btn}><RefreshCw />{busy ? 'Renewing…' : 'Renew'}</Button>
		</div>
	</div>
</Modal>

<Modal bind:open={() => toDelete !== null, (v) => { if (!v) toDelete = null; }} title="Delete certificate">
	<form class="grid gap-4" onsubmit={(e) => { e.preventDefault(); if (confirm === toDelete?.domain) remove(); }}>
		<Alert.Root variant="destructive">
			<Alert.Description>This permanently deletes the certificate and private key for <strong>{toDelete?.domain}</strong>. It is refused while the site uses it.</Alert.Description>
		</Alert.Root>
		<Field id="cert-confirm" label="Type the domain to confirm">
			<Input id="cert-confirm" bind:value={confirm} autocomplete="off" spellcheck="false" placeholder={toDelete?.domain} />
		</Field>
		{#if actionError}<Alert.Root variant="destructive">{actionError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (toDelete = null)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={busy || confirm !== toDelete?.domain} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><Trash2 />Delete certificate</Button>
		</div>
	</form>
</Modal>
