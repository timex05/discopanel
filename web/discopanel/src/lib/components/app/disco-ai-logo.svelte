<script lang="ts">
	import { cn } from '$lib/utils';

	let {
		class: className = '',
		variant = 'chip',
		spotlight = false
	}: {
		class?: string;
		variant?: 'chip' | 'mark';
		spotlight?: boolean;
	} = $props();
</script>

<img
	src={variant === 'mark' ? '/discoai-favicon.svg' : '/discoai-chip.svg'}
	alt=""
	aria-hidden="true"
	class={cn('shrink-0 select-none', spotlight && 'disco-ai-streaming', className)}
/>

<style>
	.disco-ai-streaming {
		animation: disco-ai-glow 2.4s ease-in-out infinite;
	}

	@keyframes disco-ai-glow {
		0%,
		100% {
			filter: drop-shadow(0 0 2px rgb(224 95 192 / 0.55));
		}
		50% {
			filter: drop-shadow(0 0 5px rgb(79 201 232 / 0.75));
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.disco-ai-streaming {
			animation: none;
			filter: none;
		}
	}
</style>
