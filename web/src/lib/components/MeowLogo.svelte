<script lang="ts">
	let { class: className = 'size-4' }: { class?: string } = $props();
</script>

<svg viewBox="0 0 32 32" fill="none" class={className} aria-hidden="true">
	<path
		fill-rule="evenodd"
		clip-rule="evenodd"
		d="M4 5L11 10.5H21L28 5V16.5H4V5ZM9.5 12.25H13V14.5H9.5V12.25ZM19 12.25H22.5V14.5H19V12.25Z"
		fill="currentColor"
	/>
	<rect x="4" y="19" width="24" height="3.75" fill="currentColor" fill-opacity="0.82" />
	<rect x="4" y="24.75" width="24" height="3.75" fill="currentColor" fill-opacity="0.56" />
</svg>
