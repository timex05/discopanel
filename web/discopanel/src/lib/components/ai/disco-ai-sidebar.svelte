<script lang="ts">
	import { tick } from 'svelte';
	import { aiChat, type AIToolExecution } from '$lib/stores/ai-chat.svelte';
	import { aiContext } from '$lib/stores/ai-context.svelte';
	import { renderMarkdown } from '$lib/components/ai/markdown';
	import { Button } from '$lib/components/ui/button';
	import { Badge } from '$lib/components/ui/badge';
	import { Textarea } from '$lib/components/ui/textarea';
	import {
		DropdownMenu,
		DropdownMenuContent,
		DropdownMenuItem,
		DropdownMenuLabel,
		DropdownMenuSeparator,
		DropdownMenuTrigger
	} from '$lib/components/ui/dropdown-menu';
	import {
		X,
		Plus,
		Send,
		Square,
		History,
		Trash2,
		ChevronDown,
		ChevronRight,
		Loader2,
		CheckCircle2,
		AlertCircle,
		ShieldAlert,
		Wrench,
		Brain,
		Lock,
		Copy,
		Check
	} from '@lucide/svelte';
	import { SvelteSet } from 'svelte/reactivity';
	import DiscoAILogo from '$lib/components/app/disco-ai-logo.svelte';

	let draft = $state('');
	let scrollContainer = $state<HTMLDivElement | null>(null);
	let textareaEl = $state<HTMLTextAreaElement | null>(null);
	let resizing = $state(false);
	let copiedEntryId = $state<string | null>(null);
	let nowMs = $state(Date.now());

	const expandedTools = new SvelteSet<string>();
	const expandedThinking = new SvelteSet<string>();
	const collapsedThinking = new SvelteSet<string>();

	let entries = $derived(aiChat.entries);
	let status = $derived(aiChat.status);
	let starterPrompts = $derived(aiContext.starterPrompts);
	let pendingApprovals = $derived(aiChat.pendingApprovals);
	let pendingApproval = $derived(aiChat.hasPendingApproval);

	// Live elapsed timer while DiscoAI is actively thinking or calling tools
	$effect(() => {
		if (!aiChat.streaming) return;
		nowMs = Date.now();
		const id = setInterval(() => {
			nowMs = Date.now();
		}, 200);
		return () => clearInterval(id);
	});

	let elapsedLabel = $derived.by(() => {
		const started = aiChat.streamStartedAt;
		if (!aiChat.streaming || !started) return '';
		const secs = Math.max(0, (nowMs - started) / 1000);
		return `${secs.toFixed(1)}s`;
	});

	function toggleTool(callId: string) {
		if (expandedTools.has(callId)) {
			expandedTools.delete(callId);
		} else {
			expandedTools.add(callId);
		}
	}

	function isThinkingExpanded(entryId: string, active: boolean | undefined): boolean {
		if (active) {
			return !collapsedThinking.has(entryId);
		}
		return expandedThinking.has(entryId);
	}

	function toggleThinking(entryId: string, active: boolean | undefined) {
		if (active) {
			if (collapsedThinking.has(entryId)) {
				collapsedThinking.delete(entryId);
			} else {
				collapsedThinking.add(entryId);
			}
			return;
		}
		if (expandedThinking.has(entryId)) {
			expandedThinking.delete(entryId);
		} else {
			expandedThinking.add(entryId);
		}
	}

	function formatDuration(ms: number | undefined): string {
		if (!ms || ms < 100) return '';
		if (ms < 1000) return `${ms}ms`;
		return `${(ms / 1000).toFixed(1)}s`;
	}

	function formatResultPreview(tool: AIToolExecution): string {
		if (tool.status === 'running') return 'Running…';
		if (tool.status === 'cancelled') return 'Cancelled';
		if (!tool.result) return '';
		if (tool.isError) {
			const line = tool.result.split('\n')[0].trim();
			return line.length > 48 ? `${line.slice(0, 48)}…` : line;
		}
		try {
			const parsed = JSON.parse(tool.result) as Record<string, unknown>;
			if (parsed && typeof parsed === 'object') {
				for (const [key, val] of Object.entries(parsed)) {
					if (Array.isArray(val)) {
						return `${val.length} ${key}`;
					}
				}
				if (typeof parsed.message === 'string' && parsed.message) {
					return parsed.message.length > 42 ? `${parsed.message.slice(0, 42)}…` : parsed.message;
				}
				if (typeof parsed.status === 'string' && parsed.status) {
					return parsed.status;
				}
			}
		} catch {
			// Fall back to empty preview
		}
		return '';
	}

	async function scrollToBottom() {
		await tick();
		if (scrollContainer) {
			scrollContainer.scrollTop = scrollContainer.scrollHeight;
		}
	}

	// Keep view pinned to bottom as messages and tool outputs stream in
	$effect(() => {
		const count = entries.length;
		const last = count > 0 ? entries[count - 1] : null;
		void last?.content;
		void last?.thinking;
		void last?.activity;
		void last?.tools.length;
		void last?.error;
		if (aiChat.open && count > 0) {
			scrollToBottom();
		}
	});

	async function submit() {
		const text = draft.trim();
		if (!text || aiChat.streaming || pendingApproval) return;
		draft = '';
		await aiChat.sendMessage(text);
	}

	async function usePrompt(prompt: string) {
		if (aiChat.streaming || pendingApproval) return;
		draft = '';
		await aiChat.sendMessage(prompt);
	}

	function handleKeydown(e: KeyboardEvent) {
		if (e.key === 'Enter' && !e.shiftKey) {
			e.preventDefault();
			submit();
		}
	}

	async function copyText(entryId: string, text: string) {
		try {
			await navigator.clipboard.writeText(text);
			copiedEntryId = entryId;
			setTimeout(() => {
				if (copiedEntryId === entryId) copiedEntryId = null;
			}, 1500);
		} catch {
			// Ignore clipboard failures
		}
	}

	function startResize(e: PointerEvent) {
		e.preventDefault();
		resizing = true;
		const startX = e.clientX;
		const startWidth = aiChat.width;

		const onMove = (ev: PointerEvent) => {
			const delta = startX - ev.clientX;
			aiChat.setWidth(startWidth + delta);
		};
		const onUp = () => {
			resizing = false;
			window.removeEventListener('pointermove', onMove);
			window.removeEventListener('pointerup', onUp);
		};
		window.addEventListener('pointermove', onMove);
		window.addEventListener('pointerup', onUp);
	}

	function formatToolSummary(tool: AIToolExecution): string {
		try {
			const parsed = JSON.parse(tool.arguments) as Record<string, unknown>;
			if (parsed && typeof parsed === 'object') {
				const interesting =
					parsed.operation ||
					parsed.slug ||
					parsed.command ||
					parsed.path ||
					parsed.query ||
					parsed.file_name ||
					parsed.name ||
					parsed.mod_id ||
					parsed.id ||
					parsed.server_id;
				if (typeof interesting === 'string' && interesting.trim()) {
					return interesting.length > 40 ? `${interesting.slice(0, 40)}…` : interesting;
				}
			}
		} catch {
			// Ignore invalid JSON preview
		}
		return '';
	}

	function prettyResult(raw: string | undefined): string {
		if (!raw) return '';
		try {
			return JSON.stringify(JSON.parse(raw), null, 2);
		} catch {
			return raw;
		}
	}
</script>

{#if aiChat.open && aiChat.available}
	<!-- Mobile backdrop -->
	<button
		type="button"
		aria-label="Close DiscoAI sidebar"
		class="fixed inset-0 z-40 bg-background/60 backdrop-blur-xs lg:hidden"
		onclick={() => aiChat.setOpen(false)}
	></button>

	<aside
		class="fixed inset-y-0 right-0 z-50 flex w-full max-w-[92vw] flex-col border-l bg-background shadow-xl lg:static lg:z-auto lg:h-full lg:max-w-none lg:shrink-0 lg:shadow-none"
		style:--ai-width="{aiChat.width}px"
		class:lg:w-(--ai-width)={true}
		class:select-none={resizing}
	>
		<!-- Desktop resize handle -->
		<div
			onpointerdown={startResize}
			title="Drag to resize DiscoAI"
			class="absolute inset-y-0 -left-1 z-20 hidden w-2 cursor-col-resize transition-colors hover:bg-primary/30 lg:block {resizing
				? 'bg-primary/40'
				: ''}"
		></div>

		<!-- Header -->
		<header class="flex h-13 shrink-0 items-center gap-2 border-b bg-muted/20 px-3">
			<div class="flex min-w-0 flex-1 items-center gap-2">
				<DiscoAILogo variant="chip" class="size-7" spotlight={aiChat.streaming} />
				<div class="min-w-0">
					<div class="flex items-center gap-1.5">
						<h2 class="truncate font-mono text-sm font-bold tracking-tight">
							disco<span class="text-[#e05fc0]">ai</span>
						</h2>
						{#if status?.readOnly || (!status?.canWrite && !status?.canExecute)}
							<Badge variant="outline" class="h-4.5 gap-0.5 px-1.5 text-[10px]">
								<Lock class="size-2.5" />
								Read-only
							</Badge>
						{/if}
					</div>
				</div>
			</div>

			<div class="flex shrink-0 items-center gap-0.5">
				<DropdownMenu>
					<DropdownMenuTrigger>
						{#snippet child({ props })}
							<Button
								{...props}
								variant="ghost"
								size="icon"
								class="size-7 text-muted-foreground"
								title="Chat history"
							>
								<History class="size-3.5" />
							</Button>
						{/snippet}
					</DropdownMenuTrigger>
					<DropdownMenuContent align="end" class="w-64">
						<DropdownMenuLabel class="flex items-center justify-between text-xs">
							<span>Conversations</span>
							{#if aiChat.conversations.length > 0}
								<button
									type="button"
									class="text-[11px] font-normal text-muted-foreground hover:text-destructive"
									onclick={() => aiChat.clearAll()}
								>
									Clear all
								</button>
							{/if}
						</DropdownMenuLabel>
						<DropdownMenuSeparator />
						{#if aiChat.conversations.length === 0}
							<div class="px-2 py-3 text-center text-xs text-muted-foreground">
								No saved chats yet
							</div>
						{:else}
							<div class="max-h-64 overflow-y-auto">
								{#each aiChat.conversations as conv (conv.id)}
									<DropdownMenuItem
										class="flex items-center justify-between gap-2 {conv.id === aiChat.activeId
											? 'bg-accent font-medium'
											: ''}"
										onclick={() => aiChat.selectConversation(conv.id)}
									>
										<span class="min-w-0 flex-1 truncate text-xs">{conv.title}</span>
										<button
											type="button"
											title="Delete chat"
											class="shrink-0 rounded p-0.5 text-muted-foreground hover:bg-destructive/10 hover:text-destructive"
											onclick={(e) => {
												e.stopPropagation();
												aiChat.deleteConversation(conv.id);
											}}
										>
											<Trash2 class="size-3" />
										</button>
									</DropdownMenuItem>
								{/each}
							</div>
						{/if}
					</DropdownMenuContent>
				</DropdownMenu>

				<Button
					variant="ghost"
					size="icon"
					class="size-7 text-muted-foreground"
					title="New chat"
					onclick={() => aiChat.newChat()}
				>
					<Plus class="size-4" />
				</Button>

				<Button
					variant="ghost"
					size="icon"
					class="size-7 text-muted-foreground"
					title="Close DiscoAI (Ctrl+I)"
					onclick={() => aiChat.setOpen(false)}
				>
					<X class="size-4" />
				</Button>
			</div>
		</header>

		<!-- Messages timeline -->
		<div bind:this={scrollContainer} class="min-h-0 flex-1 overflow-y-auto px-3.5 py-4">
			{#if !aiChat.configured}
				<div
					class="flex flex-col items-center justify-center rounded-xl border border-dashed bg-muted/20 p-6 text-center"
				>
					<AlertCircle class="mb-2 size-6 text-status-warn" />
					<p class="text-sm font-medium">DiscoAI needs configuration</p>
					<p class="mt-1 text-xs text-muted-foreground">
						An administrator must set a provider endpoint and model in Settings &gt; DiscoAI.
					</p>
				</div>
			{:else if entries.length === 0}
				<div class="flex h-full flex-col justify-between gap-6 py-2">
					<div class="space-y-2.5 pt-4">
						<h3 class="text-base font-semibold tracking-tight">How can I help?</h3>
						<p class="text-xs leading-relaxed text-muted-foreground">
							I can inspect logs, performance reports, files, server properties, mods, tasks,
							diagnostics, and the full DiscoPanel API within your role's permissions.
						</p>
					</div>

					<div class="space-y-2">
						<p class="text-[11px] font-medium text-muted-foreground">Suggestions</p>
						<div class="flex flex-col gap-1.5">
							{#each starterPrompts as sp (sp.label)}
								<button
									type="button"
									class="group flex items-center justify-between gap-2 rounded-lg border bg-card px-3 py-2 text-left text-xs transition-colors hover:border-primary/40 hover:bg-accent/50"
									onclick={() => usePrompt(sp.prompt)}
								>
									<span class="font-medium text-foreground">{sp.label}</span>
									<ChevronRight
										class="size-3.5 shrink-0 text-muted-foreground transition-transform group-hover:translate-x-0.5"
									/>
								</button>
							{/each}
						</div>
					</div>
				</div>
			{:else}
				<div class="space-y-4">
					{#each entries as entry (entry.id)}
						{#if entry.role === 'user'}
							<div class="flex justify-end">
								<div
									class="max-w-[88%] rounded-2xl rounded-br-sm bg-primary px-3.5 py-2 text-xs leading-relaxed whitespace-pre-wrap text-primary-foreground shadow-xs"
								>
									{entry.content}
								</div>
							</div>
						{:else}
							<div class="group space-y-2">
								<!-- Reasoning / thinking block -->
								{#if entry.thinking}
									{@const thinkingOpen = isThinkingExpanded(entry.id, entry.thinkingActive)}
									{@const thoughtDur = formatDuration(entry.thinkingMs)}
									<div
										class="overflow-hidden rounded-lg border transition-colors {entry.thinkingActive
											? 'border-primary/35 bg-primary/5'
											: 'bg-muted/30'}"
									>
										<button
											type="button"
											class="flex w-full items-center gap-1.5 px-2.5 py-1.5 text-left text-[11px] font-medium text-muted-foreground hover:text-foreground"
											onclick={() => toggleThinking(entry.id, entry.thinkingActive)}
										>
											<Brain
												class="size-3.5 shrink-0 text-primary {entry.thinkingActive
													? 'animate-pulse'
													: 'opacity-80'}"
											/>
											<span class="truncate">
												{#if entry.thinkingActive}
													Thinking…
												{:else if thoughtDur}
													Thought for {thoughtDur}
												{:else}
													Reasoning
												{/if}
											</span>
											{#if entry.thinkingActive && elapsedLabel}
												<span class="tabular ml-1 font-mono text-[10px] text-primary/80">
													{elapsedLabel}
												</span>
											{/if}
											{#if thinkingOpen}
												<ChevronDown class="ml-auto size-3 shrink-0" />
											{:else}
												<ChevronRight class="ml-auto size-3 shrink-0" />
											{/if}
										</button>
										{#if thinkingOpen}
											<div
												class="max-h-56 overflow-y-auto border-t px-2.5 py-2 text-[11px] leading-relaxed text-muted-foreground"
											>
												<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderMarkdown escapes all HTML first -->
												{@html renderMarkdown(entry.thinking)}
											</div>
										{/if}
									</div>
								{/if}

								<!-- Tool executions & server-tracked approval cards -->
								{#if entry.tools.length > 0}
									{@const entryPending = entry.tools.filter(
										(t) => t.status === 'awaiting_approval' && t.approvalId
									)}
									<div class="space-y-1.5">
										{#if entryPending.length > 1}
											<div
												class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-status-warn/40 bg-status-warn/10 px-2.5 py-2 text-xs"
											>
												<span class="font-medium text-foreground">
													{entryPending.length} pending actions require approval
												</span>
												<div class="flex items-center gap-1.5">
													<Button
														size="sm"
														variant="default"
														class="h-6 px-2 text-[11px]"
														disabled={aiChat.streaming}
														onclick={() => aiChat.respondToAllPendingApprovals(true)}
													>
														Approve all
													</Button>
													<Button
														size="sm"
														variant="outline"
														class="h-6 px-2 text-[11px]"
														disabled={aiChat.streaming}
														onclick={() => aiChat.respondToAllPendingApprovals(false)}
													>
														Decline all
													</Button>
												</div>
											</div>
										{/if}
										{#each entry.tools as tool (tool.callId)}
											{#if tool.status === 'awaiting_approval' && tool.approvalId}
												<div
													class="rounded-xl border border-status-warn/40 bg-status-warn/8 p-3 text-xs shadow-xs"
												>
													<div class="flex items-start gap-2">
														<ShieldAlert class="mt-0.5 size-4 shrink-0 text-status-warn" />
														<div class="min-w-0 flex-1">
															<div class="flex flex-wrap items-center gap-1.5">
																<span class="font-semibold text-foreground">
																	{tool.destructive
																		? 'Confirm destructive action'
																		: 'Approval required'}
																</span>
																{#if tool.capability}
																	<Badge variant="outline" class="h-4 px-1.5 text-[10px] uppercase">
																		AI {tool.capability}
																	</Badge>
																{/if}
															</div>
															<p class="mt-0.5 text-[11px] text-muted-foreground">
																<span class="font-medium text-foreground">{tool.title}</span>
																<code
																	class="ml-1 rounded bg-muted px-1 py-0.5 font-mono text-[10px]"
																	>{tool.name}</code
																>
															</p>
															<pre
																class="mt-2 max-h-36 overflow-auto rounded-md border bg-background/80 p-2 font-mono text-[11px] text-foreground">{tool.arguments}</pre>
															<div class="mt-2.5 flex items-center gap-2">
																<Button
																	size="sm"
																	variant={tool.destructive ? 'destructive' : 'default'}
																	class="h-7 px-2.5 text-xs"
																	disabled={aiChat.streaming}
																	onclick={() => aiChat.respondToApproval(tool.approvalId!, true)}
																>
																	Approve &amp; Run
																</Button>
																<Button
																	size="sm"
																	variant="outline"
																	class="h-7 px-2.5 text-xs"
																	disabled={aiChat.streaming}
																	onclick={() => aiChat.respondToApproval(tool.approvalId!, false)}
																>
																	Decline
																</Button>
															</div>
														</div>
													</div>
												</div>
											{:else}
												{@const summary = formatToolSummary(tool)}
												{@const resultPreview = formatResultPreview(tool)}
												{@const isExpanded = expandedTools.has(tool.callId)}
												<div
													class="overflow-hidden rounded-lg border text-xs transition-colors {tool.status ===
													'running'
														? 'border-primary/40 bg-primary/5'
														: 'bg-card/60'}"
												>
													<button
														type="button"
														class="flex w-full items-center gap-2 px-2.5 py-1.5 text-left transition-colors hover:bg-muted/40"
														onclick={() => toggleTool(tool.callId)}
													>
														{#if tool.status === 'running'}
															<Loader2 class="size-3.5 shrink-0 animate-spin text-primary" />
														{:else if tool.status === 'completed'}
															<CheckCircle2 class="size-3.5 shrink-0 text-status-ok" />
														{:else if tool.status === 'cancelled'}
															<X class="size-3.5 shrink-0 text-muted-foreground" />
														{:else}
															<AlertCircle class="size-3.5 shrink-0 text-status-danger" />
														{/if}
														<Wrench class="size-3 shrink-0 text-muted-foreground" />
														<span class="truncate font-medium text-foreground">{tool.title}</span>
														{#if summary}
															<span class="truncate font-mono text-[10px] text-muted-foreground">
																{summary}
															</span>
														{/if}
														<span class="ml-auto flex shrink-0 items-center gap-1.5">
															{#if resultPreview}
																<span
																	class="max-w-32 truncate text-[10px] {tool.status === 'running'
																		? 'font-medium text-primary'
																		: tool.isError
																			? 'text-status-danger'
																			: 'text-muted-foreground'}"
																>
																	{resultPreview}
																</span>
															{/if}
															{#if tool.durationMs != null && tool.status !== 'running'}
																<span class="tabular font-mono text-[10px] text-muted-foreground">
																	{tool.durationMs}ms
																</span>
															{/if}
															{#if isExpanded}
																<ChevronDown class="size-3 text-muted-foreground" />
															{:else}
																<ChevronRight class="size-3 text-muted-foreground" />
															{/if}
														</span>
													</button>
													{#if isExpanded}
														<div class="space-y-2 border-t bg-muted/20 p-2.5">
															<div>
																<div
																	class="mb-1 text-[10px] font-medium tracking-wide text-muted-foreground uppercase"
																>
																	Arguments ({tool.name})
																</div>
																<pre
																	class="max-h-36 overflow-auto rounded border bg-background p-2 font-mono text-[11px]">{tool.arguments}</pre>
															</div>
															{#if tool.result !== undefined}
																<div>
																	<div
																		class="mb-1 text-[10px] font-medium tracking-wide uppercase {tool.isError
																			? 'text-status-danger'
																			: 'text-muted-foreground'}"
																	>
																		{tool.isError ? 'Error' : 'Result'}
																	</div>
																	<pre
																		class="max-h-52 overflow-auto rounded border bg-background p-2 font-mono text-[11px] whitespace-pre-wrap">{prettyResult(
																			tool.result
																		)}</pre>
																</div>
															{/if}
														</div>
													{/if}
												</div>
											{/if}
										{/each}
									</div>
								{/if}

								<!-- Assistant markdown body -->
								{#if entry.content}
									<div class="relative text-xs leading-relaxed text-foreground">
										<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderMarkdown escapes all HTML first -->
										{@html renderMarkdown(entry.content)}
										{#if !aiChat.streaming}
											<div
												class="mt-1 flex justify-end opacity-0 transition-opacity group-hover:opacity-100"
											>
												<button
													type="button"
													class="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] text-muted-foreground hover:bg-muted hover:text-foreground"
													onclick={() => copyText(entry.id, entry.content)}
												>
													{#if copiedEntryId === entry.id}
														<Check class="size-3 text-status-ok" />
														Copied
													{:else}
														<Copy class="size-3" />
														Copy
													{/if}
												</button>
											</div>
										{/if}
									</div>
								{/if}

								{#if aiChat.streaming && entry === entries[entries.length - 1] && !entry.error}
									<div
										class="inline-flex items-center gap-2 rounded-full border border-primary/20 bg-primary/5 px-2.5 py-1 text-[11px] text-muted-foreground"
									>
										<Loader2 class="size-3 animate-spin text-primary" />
										<span class="font-medium text-foreground">
											{entry.activity || 'Working…'}
										</span>
										{#if elapsedLabel}
											<span class="tabular font-mono text-[10px] text-muted-foreground">
												{elapsedLabel}
											</span>
										{/if}
									</div>
								{/if}

								{#if entry.error}
									<div
										class="flex items-start gap-2 rounded-lg border border-destructive/30 bg-destructive/10 px-3 py-2 text-xs text-destructive"
									>
										<AlertCircle class="mt-0.5 size-3.5 shrink-0" />
										<span class="min-w-0 wrap-break-word">{entry.error}</span>
									</div>
								{/if}
							</div>
						{/if}
					{/each}
				</div>
			{/if}
		</div>

		<!-- Composer footer -->
		<footer class="shrink-0 border-t bg-muted/15 p-3">
			<div class="flex items-end gap-2">
				<Textarea
					bind:ref={textareaEl}
					bind:value={draft}
					rows={1}
					disabled={!aiChat.configured || pendingApproval}
					placeholder={pendingApproval
						? `Review ${pendingApprovals.length} pending action${pendingApprovals.length === 1 ? '' : 's'} above…`
						: 'Ask DiscoAI anything about your servers…'}
					onkeydown={handleKeydown}
					class="max-h-36 min-h-10 flex-1 resize-none bg-background py-2.5 text-xs leading-tight"
				/>
				{#if aiChat.streaming}
					<Button
						size="icon"
						variant="destructive"
						class="size-10 shrink-0"
						title="Stop generation"
						onclick={() => aiChat.stop()}
					>
						<Square class="size-4" />
					</Button>
				{:else}
					<Button
						size="icon"
						class="size-10 shrink-0"
						disabled={!draft.trim() || !aiChat.configured || pendingApproval}
						title="Send message (Enter)"
						onclick={submit}
					>
						<Send class="size-4" />
					</Button>
				{/if}
			</div>
			<p class="mt-1.5 text-[10px] text-muted-foreground">
				Enter to send · Shift+Enter for newline · Ctrl+I to toggle
			</p>
		</footer>
	</aside>
{/if}
