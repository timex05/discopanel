<script lang="ts">
	import { messages } from '$lib/i18n';
	import { resolve } from '$app/paths';
	import { AddressSelect } from '$lib/components/app';
	import InspectorHeader from './inspector-header.svelte';
	import { ArrowUpRight, Cable } from '@lucide/svelte';

	let {
		port,
		transport,
		ownerName,
		ownerLabel,
		serverId,
		detail,
		addresses = [],
		onBack
	}: {
		port: number;
		transport: string;
		ownerName: string;
		ownerLabel: string;
		serverId: string;
		detail: string;
		addresses?: string[];
		onBack: () => void;
	} = $props();

	let addressLabel = $derived(ownerLabel === 'Server' ? messages.playerAddress : messages.address);
</script>

<div class="flex h-full min-h-0 flex-col">
	<InspectorHeader title=":{port}" mono subtitle={messages.directHostBind} {onBack}>
		{#snippet icon()}
			<Cable class="size-4 shrink-0 text-primary" />
		{/snippet}
	</InspectorHeader>

	<div class="min-h-0 flex-1 space-y-2 overflow-y-auto p-4 text-sm">
		{#if addresses.length > 0}
			<div class="pb-2">
				<span class="stat-label">{addressLabel}</span>
				<div class="mt-1.5">
					<AddressSelect {addresses} />
				</div>
			</div>
		{/if}
		<div class="flex items-center justify-between gap-3">
			<span class="text-muted-foreground">{messages.portLabel}</span>
			<span class="font-mono text-xs">:{port}/{transport}</span>
		</div>
		<div class="flex items-center justify-between gap-3">
			<span class="text-muted-foreground"
				>{ownerLabel === 'Server'
					? messages.serverLabel
					: ownerLabel === 'Module'
						? messages.module
						: messages.boundBy}</span
			>
			{#if serverId}
				<a
					href={resolve(`/servers/${serverId}`)}
					class="inline-flex items-center gap-1 hover:underline"
				>
					{ownerName || messages.unknownLowercase}
					<ArrowUpRight class="size-3.5 text-muted-foreground" />
				</a>
			{:else}
				<span>{ownerName || messages.unknownLowercase}</span>
			{/if}
		</div>
		{#if detail}
			<div class="flex items-center justify-between gap-3">
				<span class="text-muted-foreground">{messages.purpose}</span>
				<span class="text-xs">{detail}</span>
			</div>
		{/if}
		<p class="pt-2 text-xs text-muted-foreground">
			{messages.bypassesTheProxyAndBindsTheHostDirectly}
		</p>
	</div>
</div>
