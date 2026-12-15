import { onMount } from 'svelte';
import { navigating } from '$app/state';
import { checkRelease, getReleaseNotes, getReleaseStatus, getSelfUpdateStatus, startSelfUpdate } from '#lib/api/system.js';
import { requestError } from '#lib/errors.js';
import {
	createReleaseScheduler,
	createSelfUpdateController,
	releaseHeadline,
	type ReleaseSchedulerState,
	type SelfUpdateState
} from '#lib/release-status.js';
import { toast } from '#lib/toast.js';

/** Reactive Svelte 5 adapter for release status polling, relative-time ticks, and guarded self-update modal state. */
export function createReleaseStatusController() {
	let open = $state(false);
	$effect(() => {
		if (navigating.to) open = false;
	});

	let schedulerState = $state<ReleaseSchedulerState>({
		release: undefined,
		loading: true,
		checking: false,
		failed: false,
		receivedAt: Date.now()
	});

	const scheduler = createReleaseScheduler({
		getReleaseStatus,
		checkRelease,
		isHidden: () => document.hidden,
		onChange: (next) => {
			schedulerState = next;
		}
	});

	let updateState = $state<SelfUpdateState>({
		open: false,
		notesLoading: false,
		notesData: null,
		updating: false,
		phase: 'confirm',
		unit: '',
		error: ''
	});

	const selfUpdate = createSelfUpdateController({
		getReleaseNotes,
		startSelfUpdate,
		getSelfUpdateStatus,
		formatError: requestError,
		onUpdated: (version) => {
			toast.success(`Updated meow to ${version}`);
			window.location.reload();
		},
		onChange: (next) => {
			updateState = next;
		}
	});

	let now = $state(Date.now());
	$effect(() => {
		if (!open) return;
		now = Date.now();
		const t = setInterval(() => (now = Date.now()), 30_000);
		return () => clearInterval(t);
	});

	onMount(() => {
		void scheduler.start();
		const onVisibility = () => scheduler.schedule();
		document.addEventListener('visibilitychange', onVisibility);
		return () => {
			scheduler.stop();
			document.removeEventListener('visibilitychange', onVisibility);
		};
	});

	const headline = $derived(releaseHeadline(schedulerState.release, schedulerState.failed));

	return {
		get open() { return open; },
		set open(v: boolean) { open = v; },
		get release() { return schedulerState.release; },
		get loading() { return schedulerState.loading; },
		get checking() { return schedulerState.checking; },
		get failed() { return schedulerState.failed; },
		get receivedAt() { return schedulerState.receivedAt; },
		get now() { return now; },
		get headline() { return headline; },
		check: (mode: 'if_due' | 'force') => scheduler.check(mode),

		get updateOpen() { return updateState.open; },
		get notesLoading() { return updateState.notesLoading; },
		get notesData() { return updateState.notesData; },
		get updating() { return updateState.updating; },
		get updatePhase() { return updateState.phase; },
		get updateUnit() { return updateState.unit; },
		get updateError() { return updateState.error; },
		openUpdateModal: () => {
			open = false;
			void selfUpdate.openModal(schedulerState.release);
		},
		setUpdateOpen: (v: boolean) => selfUpdate.setOpen(v),
		confirmUpdate: () => selfUpdate.confirm()
	};
}
