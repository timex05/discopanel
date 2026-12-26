<script lang="ts">
	import { messages } from '$lib/i18n';
	import InspectorHeader from './inspector-header.svelte';
	import { Globe } from '@lucide/svelte';

	let {
		publicIp,
		onBack
	}: {
		publicIp: string;
		onBack: () => void;
	} = $props();
</script>

<div class="flex h-full min-h-0 flex-col">
	<InspectorHeader
		title={messages.internet}
		subtitle={messages.everyoneOutsideYourNetwork}
		{onBack}
	>
		{#snippet icon()}
			<Globe class="size-4 shrink-0 text-primary" />
		{/snippet}
	</InspectorHeader>

	<div class="min-h-0 flex-1 space-y-2 overflow-y-auto p-4 text-sm">
		<div class="flex items-center justify-between gap-3">
			<span class="text-muted-foreground">{messages.publicAddressHeading}</span>
			<span class="font-mono text-xs">{publicIp || messages.notDetected}</span>
		</div>
		<p class="pt-2 text-xs text-muted-foreground">
			{messages.playersOutsideYourNetworkReachYouThroughThis}
		</p>
	</div>
</div>
