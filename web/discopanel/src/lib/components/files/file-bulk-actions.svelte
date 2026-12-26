<script lang="ts">
	import { messages } from '$lib/i18n';
	import { Button } from '$lib/components/ui/button';
	import { Download, Trash2, FolderInput, Archive, Package, X } from '@lucide/svelte';

	interface Props {
		selectedCount: number;
		canExtract: boolean;
		onClear: () => void;
		onDelete: () => void;
		onDownload: () => void;
		onMove: () => void;
		onCompress: () => void;
		onExtract: () => void;
	}

	let {
		selectedCount,
		canExtract,
		onClear,
		onDelete,
		onDownload,
		onMove,
		onCompress,
		onExtract
	}: Props = $props();

	let active = $derived(selectedCount > 0);
</script>

<!-- Fixed height bar prevents layout shift -->
<div
	class="flex h-8 items-center justify-between border-b px-3 transition-colors {active
		? 'bg-primary/5'
		: 'bg-transparent'}"
>
	{#if active}
		<div class="flex items-center gap-2">
			<span class="tabular text-xs font-medium">{messages.selected(selectedCount)}</span>
			<Button size="sm" variant="ghost" class="h-6 px-2 text-xs" onclick={onClear}>
				<X class="size-3" />
				{messages.clear}
			</Button>
		</div>
		<div class="flex items-center gap-0.5">
			<Button
				size="icon"
				variant="ghost"
				class="size-7"
				onclick={onDownload}
				title={messages.downloadSelected}
			>
				<Download class="size-3.5" />
			</Button>
			<Button
				size="icon"
				variant="ghost"
				class="size-7"
				onclick={onMove}
				title={messages.moveSelected}
			>
				<FolderInput class="size-3.5" />
			</Button>
			<Button
				size="icon"
				variant="ghost"
				class="size-7"
				onclick={onCompress}
				title={messages.compressSelected}
			>
				<Archive class="size-3.5" />
			</Button>
			{#if canExtract}
				<Button
					size="icon"
					variant="ghost"
					class="size-7"
					onclick={onExtract}
					title={messages.extractArchive}
				>
					<Package class="size-3.5" />
				</Button>
			{/if}
			<Button
				size="icon"
				variant="ghost"
				class="size-7 text-destructive hover:text-destructive"
				onclick={onDelete}
				title={messages.deleteSelected}
			>
				<Trash2 class="size-3.5" />
			</Button>
		</div>
	{:else}
		<span class="text-[11px] text-muted-foreground"
			>{messages.ctrlClickToSelectRightClickForOptions}</span
		>
	{/if}
</div>
