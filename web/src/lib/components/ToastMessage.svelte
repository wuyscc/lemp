<script lang="ts">
	let { role, message }: { role: 'alert' | 'status'; message: string } = $props();
</script>

<span {role}>{message}</span>
