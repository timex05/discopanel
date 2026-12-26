<script lang="ts">
	import { messages } from '$lib/i18n';
	import { Input } from '$lib/components/ui/input';
	import { Label } from '$lib/components/ui/label';
	import { Checkbox } from '$lib/components/ui/checkbox';

	let {
		command = $bindable(''),
		delay = $bindable(0),
		restartAfterInit = $bindable(false)
	}: {
		command?: string;
		delay?: number;
		restartAfterInit?: boolean;
	} = $props();

	const uid = $props.id();
</script>

<div class="space-y-3 rounded-lg border bg-card p-4">
	<div class="space-y-1.5">
		<Label for="{uid}-command">{messages.command}</Label>
		<Input
			id="{uid}-command"
			bind:value={command}
			placeholder={messages.shCSedI}
			class="font-mono"
		/>
		<p class="text-xs text-muted-foreground">
			{messages.shellCommandToExecInsideTheContainerAfter}
		</p>
	</div>
	<div class="grid gap-4 sm:grid-cols-2">
		<div class="space-y-1.5">
			<Label for="{uid}-delay">{messages.delaySeconds}</Label>
			<Input id="{uid}-delay" type="number" bind:value={delay} min={0} />
			<p class="text-xs text-muted-foreground">{messages.secondsToWaitAfterStartBeforeRunning}</p>
		</div>
		<label class="flex cursor-pointer items-center gap-2 sm:pt-6">
			<Checkbox bind:checked={restartAfterInit} />
			<div>
				<span class="text-sm font-medium">{messages.restartAfterInit}</span>
				<p class="text-xs text-muted-foreground">
					{messages.restartTheContainerAfterTheCommandRuns}
				</p>
			</div>
		</label>
	</div>
</div>
