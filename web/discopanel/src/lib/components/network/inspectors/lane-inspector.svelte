<script lang="ts">
	import { messages } from '$lib/i18n';
	import { resolve } from '$app/paths';
	import InspectorHeader from './inspector-header.svelte';
	import { ArrowUpRight, Split } from '@lucide/svelte';

	let {
		port,
		label,
		relay,
		routeCount,
		ownerName,
		serverId,
		onBack
	}: {
		port: number;
		label: string;
		relay: boolean;
		routeCount: number;
		ownerName: string;
		serverId: string;
		onBack: () => void;
	} = $props();
</script>

<div class="flex h-full min-h-0 flex-col">
	<InspectorHeader title={label} mono subtitle={messages.dispatchLaneOnPortWithPort(port)} {onBack}>
		{#snippet icon()}
			<Split class="size-4 shrink-0 text-primary" />
		{/snippet}
	</InspectorHeader>

	<div class="min-h-0 flex-1 space-y-2 overflow-y-auto p-4 text-sm">
		<div class="flex items-center justify-between gap-3">
			<span class="text-muted-foreground">{messages.portLabel}</span>
			<span class="font-mono text-xs">:{port}</span>
		</div>
		<div class="flex items-center justify-between gap-3">
			<span class="text-muted-foreground">{messages.protocol}</span>
			<span class="font-mono text-xs">{label}</span>
		</div>
		{#if relay}
			<div class="flex items-center justify-between gap-3">
				<span class="text-muted-foreground">{messages.forwardsTo}</span>
				{#if serverId}
					<a
						href={resolve(`/servers/${serverId}`)}
						class="inline-flex items-center gap-1 hover:underline"
					>
						{ownerName || messages.unknownLowercase}
						<ArrowUpRight class="size-3.5 text-muted-foreground" />
					</a>
				{:else}
					<span>{ownerName || messages.nothingBound}</span>
				{/if}
			</div>
			<p class="pt-2 text-xs text-muted-foreground">
				{messages.relaysRawTrafficWithoutReadingHostnames}
			</p>
		{:else}
			<div class="flex items-center justify-between gap-3">
				<span class="text-muted-foreground">{messages.services}</span>
				<span class="tabular text-xs">{routeCount}</span>
			</div>
			<p class="pt-2 text-xs text-muted-foreground">
				{messages.matchesHostnamesAfterProtocolDetection}
			</p>
		{/if}
	</div>
</div>
