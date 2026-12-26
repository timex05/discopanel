<script lang="ts">
	import { messages } from '$lib/i18n';
	import { AddressSelect } from '$lib/components/app';
	import InspectorHeader from './inspector-header.svelte';
	import { PanelsTopLeft } from '@lucide/svelte';
	import { panelHost } from '$lib/utils/host';
	import { webUrl } from '$lib/hostname';

	let {
		port,
		hosts,
		onBack
	}: {
		port: number;
		// Configured or detected hostnames serving the panel
		hosts: string[];
		onBack: () => void;
	} = $props();

	// Fall back to browser hostname when none detected
	let names = $derived(hosts.length > 0 ? hosts : [panelHost()]);

	let addresses = $derived(names.map((host) => webUrl(host, port)));
</script>

<div class="flex h-full min-h-0 flex-col">
	<InspectorHeader
		title={messages.discoPanel}
		subtitle={messages.webUIOnPortWithPort(port)}
		{onBack}
	>
		{#snippet icon()}
			<PanelsTopLeft class="size-4 shrink-0 text-primary" />
		{/snippet}
	</InspectorHeader>

	<div class="min-h-0 flex-1 space-y-4 overflow-y-auto p-4">
		<div>
			<span class="stat-label">{messages.answersOn}</span>
			<div class="mt-1.5">
				<AddressSelect {addresses} link label={messages.addressLowercase} />
			</div>
		</div>

		<div class="space-y-2 text-sm">
			<div class="flex items-center justify-between gap-3">
				<span class="text-muted-foreground">{messages.listener}</span>
				<span class="font-mono text-xs">{messages.tcp(port)}</span>
			</div>
			<div class="flex items-center justify-between gap-3">
				<span class="text-muted-foreground">{messages.serves}</span>
				<span class="text-xs">{messages.webUIAndAPI}</span>
			</div>
		</div>
	</div>
</div>
