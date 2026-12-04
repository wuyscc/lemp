<script lang="ts">
	import QRCode from 'qrcode';

	/** Renders value as a QR code in the browser; nothing is sent anywhere. */
	let { value }: { value: string } = $props();
	let src = $state('');

	$effect(() => {
		let live = true;
		QRCode.toDataURL(value, { margin: 2, width: 192, errorCorrectionLevel: 'M' }).then(
			(u) => live && (src = u),
			() => live && (src = '')
		);
		return () => (live = false);
	});
</script>

{#if src}
	<img {src} alt="QR code to add this account in an authenticator app" class="size-48 border bg-white" />
{:else}
	<div class="size-48 border" aria-hidden="true"></div>
{/if}
