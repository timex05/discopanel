<script lang="ts">
	import { messages } from '$lib/i18n';
	import { Handle, Position, type NodeProps } from '@xyflow/svelte';
	import { Router } from '@lucide/svelte';
	import type { RouterNodeData } from '../topology-data';

	let { data }: NodeProps = $props();
	let d = $derived(data as RouterNodeData);
</script>

<div
	class="w-56 rounded-lg border bg-card px-3 py-2.5 transition-colors {d.active
		? 'border-primary ring-1 ring-primary/40'
		: 'border-border'}"
>
	<div class="flex items-center gap-2">
		<Router class="size-4 shrink-0 text-primary" />
		<p class="min-w-0 flex-1 truncate text-xs font-medium">{messages.router}</p>
	</div>
	<div class="mt-1 flex items-center gap-2 pl-6">
		<span class="text-[11px] text-muted-foreground">{messages.gateway}</span>
		<span class="truncate font-mono text-[11px] text-muted-foreground">
			{d.gatewayIp || messages.unknownLowercase}
		</span>
	</div>
</div>
<Handle type="target" position={Position.Left} />
<Handle type="source" position={Position.Right} />
