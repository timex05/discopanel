<script lang="ts">
	import type { SparklinePoint } from '$lib/proto/discopanel/v1/server_pb';

	let { points = [] }: { points?: SparklinePoint[] } = $props();

	const line = $derived.by(() => {
		const valid = points.filter(
			(point) => Number.isFinite(point.offsetMs) && Number.isFinite(point.tps)
		);
		if (valid.length < 2 || !valid.some((point) => point.tps > 0)) return '';
		const first = valid[0].offsetMs;
		const span = valid[valid.length - 1].offsetMs - first;
		if (span <= 0) return '';
		return valid
			.map(({ offsetMs, tps }) => {
				const x = ((offsetMs - first) / span) * 96;
				const y = 27 - (Math.min(20, Math.max(0, tps)) / 20) * 26;
				return `${x.toFixed(2)},${y.toFixed(2)}`;
			})
			.join(' ');
	});
</script>

{#if line}
	<svg class="h-7 w-24" viewBox="0 0 96 28" role="img">
		<title>TPS, last hour</title>
		<polyline
			points={line}
			fill="none"
			stroke="var(--metric-tps)"
			stroke-width="1.5"
			stroke-linejoin="round"
		/>
	</svg>
{/if}
