<script lang="ts" module>
	import faviconSvg from '$identity/assets/discoai/favicon.svg?raw';

	let instance = 0;

	type Pixel = { x: number; y: number; width: number; height: number; fill: string };

	// Derive pixel cells from the identity submodule's generated discoai favicon SVG
	const pixels: Pixel[] = Array.from(
		faviconSvg.matchAll(
			/<rect x="(\d+)" y="(\d+)" width="(\d+)" height="(\d+)" fill="([^"]+)"\/>/g
		),
		([, x, y, width, height, fill]) => ({
			x: Number(x),
			y: Number(y),
			width: Number(width),
			height: Number(height),
			fill
		})
	);
</script>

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

	const uid = ++instance;
	const clipId = `disco-ai-chip-${uid}`;
</script>

{#if variant === 'mark'}
	<svg
		viewBox="0 0 8 8"
		fill="none"
		shape-rendering="crispEdges"
		class={cn('shrink-0', className)}
		aria-hidden="true"
	>
		{#each pixels as p (`${p.x}-${p.y}`)}
			<rect x={p.x} y={p.y} width={p.width} height={p.height} fill={p.fill} />
		{/each}
	</svg>
{:else}
	<svg viewBox="0 0 160 160" fill="none" class={cn('shrink-0', className)} aria-hidden="true">
		<defs>
			<clipPath id={clipId}>
				<rect x="20" y="20" width="120" height="120" rx="24" />
			</clipPath>
		</defs>
		<!-- Chip connector pins on each side -->
		<g class="pins">
			{#each [44, 68, 92, 116] as c (c)}
				<rect x={c - 6} y="6" width="12" height="20" rx="4" />
				<rect x={c - 6} y="134" width="12" height="20" rx="4" />
				<rect x="6" y={c - 6} width="20" height="12" rx="4" />
				<rect x="134" y={c - 6} width="20" height="12" rx="4" />
			{/each}
		</g>
		<!-- Dark chip body used in both themes -->
		<rect class="chip" x="20" y="20" width="120" height="120" rx="24" />
		<g shape-rendering="crispEdges">
			{#each pixels as p (`${p.x}-${p.y}`)}
				<rect
					x={40 + p.x * 10}
					y={40 + p.y * 10}
					width={p.width * 10}
					height={p.height * 10}
					fill={p.fill}
				/>
			{/each}
		</g>
		{#if spotlight}
			<g clip-path="url(#{clipId})">
				<circle class="light light-a" r="40" />
				<circle class="light light-b" r="33" />
			</g>
		{/if}
	</svg>
{/if}

<style>
	.pins {
		fill: #6f6c7c;
	}

	.chip {
		fill: #26242e;
	}

	:global(.dark) .chip {
		stroke: oklch(1 0 0 / 0.22);
		stroke-width: 5;
	}

	.light {
		mix-blend-mode: screen;
		opacity: 0.45;
		filter: blur(16px);
	}

	.light-a {
		fill: #e05fc0;
		animation: disco-ai-sweep-a 3.5s ease-in-out infinite;
	}

	.light-b {
		fill: #4fc9e8;
		animation: disco-ai-sweep-b 4.5s ease-in-out infinite;
	}

	@keyframes disco-ai-sweep-a {
		0%,
		100% {
			transform: translate(40px, 33px);
		}
		50% {
			transform: translate(120px, 113px);
		}
	}

	@keyframes disco-ai-sweep-b {
		0%,
		100% {
			transform: translate(120px, 47px);
		}
		50% {
			transform: translate(33px, 120px);
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.light {
			animation: none;
			opacity: 0.25;
		}
		.light-a {
			transform: translate(60px, 53px);
		}
		.light-b {
			transform: translate(107px, 100px);
		}
	}
</style>
