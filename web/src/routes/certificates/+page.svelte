<script lang="ts">
	import { Table } from '#lib/components/ui/table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { defaults, superForm } from 'sveltekit-superforms';
	import { zod4, zod4Client } from 'sveltekit-superforms/adapters';
	import { goto, invalidateAll } from '$app/navigation';
	import { page } from '$app/state';
	import { Plus, RefreshCw, Search, Trash2, Upload } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import HelperUnavailable from '#lib/components/HelperUnavailable.svelte';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Textarea } from '#lib/components/ui/textarea/index.js';
	import { Progress } from '#lib/components/ui/progress/index.js';
	import Modal from '#lib/components/Modal.svelte';
	import Field from '#lib/components/Field.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import SortHeader from '#lib/components/SortHeader.svelte';
	import { daysText, deleteCert, issueCert, meterValue, renewCert, SOURCE_LABEL, STATUS_LABEL, uploadCert, type Cert } from '#lib/api/certs.js';
	import { CERT_STATUS_DOT } from '#lib/status.js';
	import { issueSchema, uploadSchema } from '#lib/schemas/certs.js';
	import { formError, requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.svelte.js';

	let { data } = $props();
	// svelte-ignore state_referenced_locally
	const siteRules = data.rules!.site;
	const issueSch = issueSchema(siteRules);
	const uploadSch = uploadSchema(siteRules);
	const params = $derived(page.url.searchParams);
	const sort = $derived(params.get('sort') ?? 'not_after');
	let q = $state(page.url.searchParams.get('q') ?? '');
	let issueOpen = $state(false);
	let uploadOpen = $state(false);
	let issueError = $state('');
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

	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';
	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const th = 'px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase';
	const td = 'px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5';

	const issue = superForm(defaults({ domain: '', email: '' }, zod4(issueSch)), {
		SPA: true,
		dataType: 'json',
		validators: zod4Client(issueSch),
		resetForm: false,
		async onUpdate({ form }) {
			issueError = '';
			if (!form.valid) return;
			try {
				await issueCert({ domain: form.data.domain, email: form.data.email });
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
		uploadOpen = true;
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
</script>

<svelte:head><title>Certificates · meow</title></svelte:head>

<PageHeader title="Certificates" subtitle="Let's Encrypt and uploaded TLS certificates">
	<Button variant="outline" onclick={openUpload} class="h-9 {btn}"><Upload />Upload</Button>
	<Button onclick={openIssue} class="h-9 {btn}"><Plus />Issue</Button>
</PageHeader>

{#if data.error}
	<HelperUnavailable />
{:else}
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
		<NativeSelect id="status" class="{sel} w-36" value={params.get('status') ?? ''} onchange={(e) => go({ status: e.currentTarget.value || null })}>
			<option value="">All</option>
			<option value="valid">Valid</option>
			<option value="expiring">Expiring</option>
			<option value="expired">Expired</option>
		</NativeSelect>
	</div>
	<div class="grid gap-1.5">
		<label for="source" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Source</label>
		<NativeSelect id="source" class="{sel} w-40" value={params.get('source') ?? ''} onchange={(e) => go({ source: e.currentTarget.value || null })}>
			<option value="">All</option>
			<option value="acme">Let's Encrypt</option>
			<option value="custom">Uploaded</option>
		</NativeSelect>
	</div>
	<Button type="submit" variant="outline" class="h-9 {btn}"><Search />Search</Button>
</form>

{#if data.certs.length === 0}
	<div class="border bg-card p-8 text-center">
		{#if data.meta.total > 0 || params.get('q') || params.get('status') || params.get('source')}
			<p class="text-sm">{data.meta.total > 0 ? 'No certificates on this page.' : 'No certificates match.'}</p>
			{#if data.meta.total > 0}<Button variant="outline" class="mt-4" onclick={() => go({ page: null })}>First page</Button>{/if}
		{:else}
			<p class="text-sm">No certificates yet.</p>
			<Button onclick={openIssue} class="mt-4 h-9 {btn}"><Plus />Issue certificate</Button>
		{/if}
	</div>
{:else}
	<div class="border bg-card">
		<Table class="w-full text-sm max-md:block">
			<thead class="border-b max-md:sr-only">
				<tr>
					<SortHeader field="domain" label="Domain" {sort} ontoggle={toggleSort} />
					<SortHeader field="status" label="Status" {sort} ontoggle={toggleSort} />
					<SortHeader field="not_after" label="Days left" {sort} ontoggle={toggleSort} />
					<SortHeader field="source" label="Source" {sort} ontoggle={toggleSort} />
					<th scope="col" class={th}>Issued</th>
					<th scope="col" class={th}>Expires</th>
					<th scope="col" class={th}><span class="sr-only">Actions</span></th>
				</tr>
			</thead>
			<tbody class="max-md:block">
				{#each data.certs as c (c.domain)}
					<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:p-3">
						<td class="{td} font-medium">{c.domain}</td>
						<td class={td}>
							<span class="inline-flex items-center gap-1.5 text-xs">
								<span class="size-1.5 {CERT_STATUS_DOT[c.status]}" aria-hidden="true"></span>
								{c.status === 'expiring' ? 'Expiring <14d' : STATUS_LABEL[c.status]}
							</span>
						</td>
						<td class={td}>
							<div class="flex items-center gap-2 md:w-40">
								<Progress
									value={meterValue(c.days_left)}
									aria-label="Days left for {c.domain}"
									class="h-1 flex-1 rounded-none {c.status === 'expired' ? '[&_[data-slot=progress-indicator]]:bg-destructive' : c.status === 'valid' ? '[&_[data-slot=progress-indicator]]:bg-ok' : ''}"
								/>
								<span class="w-12 text-right text-xs tabular-nums">{daysText(c)}</span>
							</div>
						</td>
						<td class={td}><Chip>{SOURCE_LABEL[c.source]}</Chip></td>
						<td class="{td} text-muted-foreground"><span class="md:hidden">Issued </span><time datetime={c.not_before}>{fmt(c.not_before)}</time></td>
						<td class="{td} text-muted-foreground"><span class="md:hidden">Expires </span><time datetime={c.not_after}>{fmt(c.not_after)}</time></td>
						<td class="px-3 py-2 text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
							<span class="inline-flex gap-1">
								{#if c.source === 'acme'}
									<Button variant="outline" size="icon-sm" aria-label="Renew {c.domain}" onclick={() => { actionError = ''; toRenew = c; }}><RefreshCw /></Button>
								{/if}
								<Button variant="outline" size="icon-sm" aria-label="Delete certificate for {c.domain}" onclick={() => { confirm = ''; actionError = ''; toDelete = c; }}><Trash2 /></Button>
							</span>
						</td>
					</tr>
				{/each}
			</tbody>
		</Table>
	</div>
	<nav aria-label="Pagination" class="flex items-center justify-between gap-3 pt-3 text-xs text-muted-foreground">
		<span>{data.meta.total} {data.meta.total === 1 ? 'certificate' : 'certificates'} · page {data.meta.page} of {Math.max(data.meta.total_pages, 1)}</span>
		<span class="flex gap-2">
			<Button variant="outline" size="sm" disabled={data.meta.page <= 1} onclick={() => go({ page: String(data.meta.page - 1) })}>Previous</Button>
			<Button variant="outline" size="sm" disabled={data.meta.page >= data.meta.total_pages} onclick={() => go({ page: String(data.meta.page + 1) })}>Next</Button>
		</span>
	</nav>
{/if}
{/if}

<Modal bind:open={issueOpen} title="Issue Let's Encrypt certificate">
	<form method="POST" use:iEnhance novalidate class="grid gap-4">
		<Field id="issue-domain" label="Domain" error={$iErrors.domain} hint="Active sites only. DNS must point here and port 80 must be reachable.">
			<NativeSelect id="issue-domain" class={sel} bind:value={$iForm.domain} aria-invalid={$iErrors.domain ? 'true' : undefined} aria-describedby="issue-domain-hint{$iErrors.domain ? ' issue-domain-err' : ''}">
				<option value="">Select a site</option>
				{#each data.domains as d}<option value={d}>{d}</option>{/each}
			</NativeSelect>
		</Field>
		<Field id="issue-email" label="Contact email" error={$iErrors.email} hint="Used by Let's Encrypt for expiry notices.">
			<Input id="issue-email" type="email" bind:value={$iForm.email} autocomplete="email" spellcheck="false" aria-invalid={$iErrors.email ? 'true' : undefined} aria-describedby="issue-email-hint{$iErrors.email ? ' issue-email-err' : ''}" />
		</Field>
		{#if issueError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{issueError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (issueOpen = false)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$iSubmitting} class={btn}><Plus />{$iSubmitting ? 'Issuing…' : 'Issue certificate'}</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={uploadOpen} title="Upload certificate">
	<form method="POST" use:uEnhance novalidate class="grid gap-4">
		<Field id="up-domain" label="Domain" error={$uErrors.domain}>
			<NativeSelect id="up-domain" class={sel} bind:value={$uForm.domain} aria-invalid={$uErrors.domain ? 'true' : undefined} aria-describedby={$uErrors.domain ? 'up-domain-err' : undefined}>
				<option value="">Select a site</option>
				{#each data.domains as d}<option value={d}>{d}</option>{/each}
			</NativeSelect>
		</Field>
		<Field id="up-cert" label="Certificate chain (PEM)" error={$uErrors.cert} hint="Leaf first, then intermediates.">
			<Textarea id="up-cert" bind:value={$uForm.cert} rows={6} spellcheck="false" autocomplete="off" class="font-mono text-xs" aria-invalid={$uErrors.cert ? 'true' : undefined} aria-describedby="up-cert-hint{$uErrors.cert ? ' up-cert-err' : ''}" />
		</Field>
		<Field id="up-key" label="Private key (PEM)" error={$uErrors.key} hint="Unencrypted RSA 2048-8192 or ECDSA P-256/P-384.">
			<Textarea id="up-key" bind:value={$uForm.key} rows={6} spellcheck="false" autocomplete="off" class="font-mono text-xs" aria-invalid={$uErrors.key ? 'true' : undefined} aria-describedby="up-key-hint{$uErrors.key ? ' up-key-err' : ''}" />
		</Field>
		{#if uploadError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{uploadError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (uploadOpen = false)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={$uSubmitting} class={btn}><Upload />Upload</Button>
		</div>
	</form>
</Modal>

<Modal bind:open={() => toRenew !== null, (v) => { if (!v) toRenew = null; }} title="Renew certificate">
	<div class="grid gap-4">
		<p class="text-sm">Request a new Let's Encrypt certificate for <strong>{toRenew?.domain}</strong>. This can take up to a few minutes.</p>
		{#if actionError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{actionError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (toRenew = null)} class={btn}>Cancel</Button>
			<Button disabled={busy} onclick={renew} class={btn}><RefreshCw />{busy ? 'Renewing…' : 'Renew'}</Button>
		</div>
	</div>
</Modal>

<Modal bind:open={() => toDelete !== null, (v) => { if (!v) toDelete = null; }} title="Delete certificate">
	<form class="grid gap-4" onsubmit={(e) => { e.preventDefault(); if (confirm === toDelete?.domain) remove(); }}>
		<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">
			This permanently deletes the certificate and private key for <strong>{toDelete?.domain}</strong>. It is refused while the site uses it.
		</p>
		<Field id="cert-confirm" label="Type the domain to confirm">
			<Input id="cert-confirm" bind:value={confirm} autocomplete="off" spellcheck="false" placeholder={toDelete?.domain} />
		</Field>
		{#if actionError}<p role="alert" class="border border-destructive px-3 py-2 text-xs text-destructive">{actionError}</p>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (toDelete = null)} class={btn}>Cancel</Button>
			<Button type="submit" disabled={busy || confirm !== toDelete?.domain} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><Trash2 />Delete certificate</Button>
		</div>
	</form>
</Modal>
