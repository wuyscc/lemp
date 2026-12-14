<script lang="ts" generics="T">
	import type { Snippet } from 'svelte';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Field from '#lib/components/Field.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import { runAction, type InvalidatePolicy } from '#lib/run-action.js';
	import { toast } from '#lib/toast.js';
	import { btn } from '#lib/table-classes.js';

	let {
		target = $bindable<T | null>(null),
		title,
		action,
		refresh,
		invalidate,
		errorPrefix,
		successMessage,
		confirmText,
		confirmLabel = 'Type to confirm',
		confirmId = 'confirm-action-input',
		confirmPlaceholder,
		label = 'Confirm',
		busyLabel,
		cancelLabel = 'Cancel',
		destructive = true,
		icon,
		children
	}: {
		target: T | null;
		title: string;
		action: (target: T) => Promise<unknown>;
		refresh?: () => Promise<unknown>;
		invalidate?: InvalidatePolicy;
		errorPrefix?: string;
		successMessage?: string | ((target: T) => string);
		confirmText?: string;
		confirmLabel?: string;
		confirmId?: string;
		confirmPlaceholder?: string;
		label?: string;
		busyLabel?: string;
		cancelLabel?: string;
		destructive?: boolean;
		icon?: Snippet;
		children: Snippet;
	} = $props();

	let busy = $state(false);
	let error = $state('');
	let confirm = $state('');

	$effect(() => {
		// Reset modal error and typed confirmation whenever the target changes.
		void target;
		error = '';
		confirm = '';
	});

	const needsConfirm = $derived(confirmText !== undefined && confirmText !== '');
	const canSubmit = $derived(!busy && (!needsConfirm || confirm === confirmText));

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (!target || busy || (needsConfirm && confirm !== confirmText)) return;
		const item = target;
		error = '';
		await runAction(() => action(item), {
			busy: (b) => (busy = b),
			invalidate,
			refresh,
			errorPrefix,
			onError: (m) => {
				error = m;
			},
			onSuccess: () => {
				const msg = typeof successMessage === 'function' ? successMessage(item) : successMessage;
				if (msg) toast.success(msg);
				target = null;
			}
		});
	}
</script>

<Modal bind:open={() => target !== null, (v) => { if (!v) target = null; }} {title} {busy}>
	<form class="grid gap-4" onsubmit={submit}>
		{@render children()}
		{#if needsConfirm}
			<Field id={confirmId} label={confirmLabel}>
				<Input
					id={confirmId}
					bind:value={confirm}
					disabled={busy}
					autocomplete="off"
					spellcheck="false"
					placeholder={confirmPlaceholder ?? confirmText}
				/>
			</Field>
		{/if}
		{#if error}<Alert.Root variant="destructive">{error}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button type="button" variant="outline" disabled={busy} onclick={() => (target = null)} class={btn}>
				{cancelLabel}
			</Button>
			<Button
				type="submit"
				disabled={!canSubmit}
				class={destructive ? `bg-destructive text-background hover:bg-destructive/80 ${btn}` : btn}
			>
				{#if icon}{@render icon()}{/if}
				{busy && busyLabel ? busyLabel : label}
			</Button>
		</div>
	</form>
</Modal>
