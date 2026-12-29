import { browser } from '$app/environment';
import { create } from '@bufbuild/protobuf';
import { rpcClient, rpcErrorMessage, silentCallOptions } from '$lib/api/rpc-client';
import { serversStore } from '$lib/stores/servers';
import { runPageRefreshers } from '$lib/stores/refresh';
import { aiContext } from '$lib/stores/ai-context.svelte';
import {
	AIChatEventType,
	AIPageContextSchema,
	AIToolApprovalDecisionSchema,
	DeleteAIConversationRequestSchema,
	GetAIConversationRequestSchema,
	ResolveAIToolApprovalsRequestSchema,
	SendAIMessageRequestSchema,
	type AIConversationMessage,
	type AIConversationSummary,
	type GetAIStatusResponse,
	type PendingAIToolApproval
} from '$lib/proto/discopanel/v1/ai_pb';

export interface AIToolExecution {
	callId: string;
	approvalId?: string;
	name: string;
	title: string;
	arguments: string;
	capability?: string;
	status: 'running' | 'awaiting_approval' | 'completed' | 'error' | 'cancelled';
	result?: string;
	isError?: boolean;
	destructive?: boolean;
	durationMs?: number;
}

export interface UIChatEntry {
	id: string;
	role: 'user' | 'assistant';
	content: string;
	thinking?: string;
	thinkingMs?: number;
	thinkingActive?: boolean;
	activity?: string;
	tools: AIToolExecution[];
	error?: string;
	createdAt: number;
}

export interface AIConversationItem {
	id: string;
	title: string;
	updatedAt: number;
	pendingApprovalCount: number;
}

const LEGACY_STORAGE_PREFIX = 'discopanel_ai_v1_';
const UI_PREFS_KEY = 'discopanel_ai_ui_v1';
const STREAM_FLUSH_MS = 50;

function uid(): string {
	if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
		return crypto.randomUUID();
	}
	return `${Date.now()}-${Math.random().toString(36).slice(2, 10)}`;
}

function formatArgs(rawJson: string | undefined): string {
	if (!rawJson) return '{}';
	try {
		return JSON.stringify(JSON.parse(rawJson), null, 2);
	} catch {
		return rawJson;
	}
}

function tsToMs(ts: { seconds?: bigint; nanos?: number } | undefined): number {
	if (!ts || ts.seconds === undefined) return Date.now();
	return Number(ts.seconds) * 1000 + Math.floor((ts.nanos ?? 0) / 1_000_000);
}

function buildProtoPageContext() {
	const ctx = aiContext.payload;
	return create(AIPageContextSchema, {
		pathname: ctx.pathname || '',
		activeTab: ctx.active_tab ?? '',
		serverId: ctx.server?.id ?? '',
		activePath: ctx.server?.active_path ?? ''
	});
}

function clearLegacyLocalStorage() {
	if (!browser) return;
	try {
		const toRemove: string[] = [];
		for (let i = 0; i < localStorage.length; i++) {
			const key = localStorage.key(i);
			if (key && key.startsWith(LEGACY_STORAGE_PREFIX)) {
				toRemove.push(key);
			}
		}
		for (const key of toRemove) {
			localStorage.removeItem(key);
		}
	} catch {
		// Ignore storage access errors
	}
}

function buildEntriesFromServer(
	messages: AIConversationMessage[],
	pendingApprovals: PendingAIToolApproval[]
): UIChatEntry[] {
	const entries: UIChatEntry[] = [];
	const pendingByCallId: Record<string, PendingAIToolApproval> = {};
	for (const p of pendingApprovals) {
		pendingByCallId[p.callId] = p;
	}

	let currentAssistant: UIChatEntry | null = null;
	const toolByCallId: Record<string, AIToolExecution> = {};

	for (const m of messages) {
		if (m.role === 'user') {
			currentAssistant = null;
			entries.push({
				id: m.id || uid(),
				role: 'user',
				content: m.content,
				tools: [],
				createdAt: tsToMs(m.createdAt)
			});
			continue;
		}

		if (m.role === 'assistant') {
			if (!currentAssistant) {
				currentAssistant = {
					id: m.id || uid(),
					role: 'assistant',
					content: '',
					tools: [],
					createdAt: tsToMs(m.createdAt)
				};
				entries.push(currentAssistant);
			}
			if (m.thinking) {
				currentAssistant.thinking = currentAssistant.thinking
					? `${currentAssistant.thinking}\n\n${m.thinking}`
					: m.thinking;
			}
			if (m.thinkingMs) {
				currentAssistant.thinkingMs = (currentAssistant.thinkingMs ?? 0) + Number(m.thinkingMs);
			}
			if (m.content) {
				currentAssistant.content = currentAssistant.content
					? `${currentAssistant.content}\n\n${m.content}`
					: m.content;
			}
			if (m.error) {
				currentAssistant.error = m.error;
			}
			for (const tc of m.toolCalls) {
				const pending = pendingByCallId[tc.id];
				const exec: AIToolExecution = {
					callId: tc.id,
					approvalId: pending?.approvalId,
					name: tc.name,
					title: pending?.title || tc.name,
					arguments: formatArgs(tc.argumentsJson),
					capability: pending?.capability,
					destructive: pending?.destructive,
					status: pending ? 'awaiting_approval' : 'completed'
				};
				currentAssistant.tools.push(exec);
				toolByCallId[tc.id] = exec;
			}
			continue;
		}

		if (m.role === 'tool') {
			const existing = toolByCallId[m.toolCallId];
			const declined =
				m.isError &&
				(m.content.includes('declined by the user') || m.content.includes('cancelled'));
			if (existing) {
				existing.title = m.toolTitle || existing.title;
				existing.status = declined ? 'cancelled' : m.isError ? 'error' : 'completed';
				existing.result = m.content;
				existing.isError = m.isError;
				existing.durationMs = Number(m.durationMs) || undefined;
			} else if (currentAssistant) {
				currentAssistant.tools.push({
					callId: m.toolCallId || uid(),
					name: m.toolName || 'tool',
					title: m.toolTitle || m.toolName || 'Tool',
					arguments: '{}',
					status: declined ? 'cancelled' : m.isError ? 'error' : 'completed',
					result: m.content,
					isError: m.isError,
					durationMs: Number(m.durationMs) || undefined
				});
			}
		}
	}

	return entries;
}

function toSummaryItem(s: AIConversationSummary): AIConversationItem {
	return {
		id: s.id,
		title: s.title || 'New chat',
		updatedAt: tsToMs(s.updatedAt),
		pendingApprovalCount: s.pendingApprovalCount
	};
}

function createAIChatStore() {
	let open = $state(false);
	let width = $state(420);
	let status = $state<GetAIStatusResponse | null>(null);
	let statusLoaded = $state(false);

	let loadedUserKey: string | null = null;
	let conversations = $state<AIConversationItem[]>([]);
	let activeId = $state<string | null>(null);
	let entries = $state<UIChatEntry[]>([]);
	let loadingConversation = $state(false);
	let streaming = $state(false);
	let streamStartedAt = $state<number | null>(null);
	let abortController: AbortController | null = null;

	// Clean up any legacy browser-side chat transcripts and load lightweight UI prefs.
	if (browser) {
		clearLegacyLocalStorage();
		try {
			const raw = localStorage.getItem(UI_PREFS_KEY);
			if (raw) {
				const prefs = JSON.parse(raw) as { open?: boolean; width?: number };
				if (typeof prefs.open === 'boolean') open = prefs.open;
				if (typeof prefs.width === 'number' && prefs.width >= 340 && prefs.width <= 680) {
					width = prefs.width;
				}
			}
		} catch {
			// Ignore corrupted preferences
		}
	}

	function saveUIPrefs() {
		if (!browser) return;
		try {
			localStorage.setItem(UI_PREFS_KEY, JSON.stringify({ open, width }));
		} catch {
			// Ignore quota errors
		}
	}

	async function refreshConversationList() {
		try {
			const res = await rpcClient.ai.listConversations({}, silentCallOptions);
			conversations = res.conversations.map(toSummaryItem);
		} catch {
			// Keep existing list on transient failures
		}
	}

	async function loadConversation(id: string) {
		loadingConversation = true;
		try {
			const res = await rpcClient.ai.getConversation(
				create(GetAIConversationRequestSchema, { conversationId: id }),
				silentCallOptions
			);
			activeId = id;
			entries = buildEntriesFromServer(res.messages, res.pendingApprovals);
		} catch {
			entries = [];
		} finally {
			loadingConversation = false;
		}
	}

	async function consumeStream(
		stream: AsyncIterable<{
			type: AIChatEventType;
			conversationId: string;
			title: string;
			text: string;
			callId: string;
			name: string;
			toolTitle: string;
			argumentsJson: string;
			result: string;
			isError: boolean;
			mutated: boolean;
			destructive: boolean;
			capability: string;
			durationMs: bigint;
			pendingApprovals: PendingAIToolApproval[];
			status: string;
			message: string;
		}>,
		assistantEntry: UIChatEntry
	) {
		let anyMutated = false;
		let pendingText = '';
		let pendingThinking = '';
		let flushTimer: ReturnType<typeof setTimeout> | null = null;
		let thinkingSegmentStart: number | null = null;

		const flushDeltas = () => {
			if (flushTimer !== null) {
				clearTimeout(flushTimer);
				flushTimer = null;
			}
			if (pendingThinking) {
				assistantEntry.thinking = (assistantEntry.thinking ?? '') + pendingThinking;
				pendingThinking = '';
			}
			if (pendingText) {
				assistantEntry.content += pendingText;
				pendingText = '';
			}
		};

		const scheduleFlush = () => {
			if (flushTimer !== null) return;
			flushTimer = setTimeout(flushDeltas, STREAM_FLUSH_MS);
		};

		const finishThinking = () => {
			flushDeltas();
			if (thinkingSegmentStart !== null) {
				assistantEntry.thinkingMs =
					(assistantEntry.thinkingMs ?? 0) + (Date.now() - thinkingSegmentStart);
				thinkingSegmentStart = null;
			}
			assistantEntry.thinkingActive = false;
		};

		try {
			for await (const ev of stream) {
				switch (ev.type) {
					case AIChatEventType.AI_CHAT_EVENT_TYPE_KEEPALIVE:
						break;
					case AIChatEventType.AI_CHAT_EVENT_TYPE_CONVERSATION: {
						if (ev.conversationId) {
							activeId = ev.conversationId;
							const exists = conversations.some((c) => c.id === ev.conversationId);
							if (!exists) {
								conversations = [
									{
										id: ev.conversationId,
										title: ev.title || 'New chat',
										updatedAt: Date.now(),
										pendingApprovalCount: 0
									},
									...conversations
								];
							}
						}
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_STATUS: {
						assistantEntry.activity = ev.message || 'Thinking…';
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_THINKING_DELTA: {
						if (thinkingSegmentStart === null) {
							thinkingSegmentStart = Date.now();
						}
						assistantEntry.thinkingActive = true;
						assistantEntry.activity = 'Thinking…';
						pendingThinking += ev.text;
						scheduleFlush();
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_TEXT_DELTA: {
						if (thinkingSegmentStart !== null) {
							finishThinking();
						}
						assistantEntry.activity = 'Writing response…';
						pendingText += ev.text;
						scheduleFlush();
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_APPROVAL_REQUIRED: {
						finishThinking();
						assistantEntry.activity = undefined;
						for (const p of ev.pendingApprovals) {
							const existing = assistantEntry.tools.find((t) => t.callId === p.callId);
							if (existing) {
								existing.approvalId = p.approvalId;
								existing.status = 'awaiting_approval';
								existing.destructive = p.destructive;
								existing.capability = p.capability;
							} else {
								assistantEntry.tools.push({
									callId: p.callId,
									approvalId: p.approvalId,
									name: p.name || 'tool',
									title: p.title || p.name || 'Action',
									arguments: formatArgs(p.argumentsJson),
									capability: p.capability,
									status: 'awaiting_approval',
									destructive: p.destructive
								});
							}
						}
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_TOOL_START: {
						finishThinking();
						const title = ev.toolTitle || ev.name || 'Tool';
						assistantEntry.activity = `Running ${title}…`;
						const callId = ev.callId || uid();
						const existing = assistantEntry.tools.find((t) => t.callId === callId);
						if (existing) {
							existing.status = 'running';
						} else {
							assistantEntry.tools.push({
								callId,
								name: ev.name || 'tool',
								title,
								arguments: formatArgs(ev.argumentsJson),
								capability: ev.capability,
								status: 'running',
								destructive: ev.destructive
							});
						}
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_TOOL_RESULT: {
						flushDeltas();
						const callId = ev.callId;
						const existing = assistantEntry.tools.find((t) => t.callId === callId);
						const declined =
							ev.isError &&
							(ev.result.includes('declined by the user') || ev.result.includes('cancelled'));
						const durationMs = Number(ev.durationMs);
						if (existing) {
							existing.status = declined ? 'cancelled' : ev.isError ? 'error' : 'completed';
							existing.result = ev.result;
							existing.isError = ev.isError;
							existing.durationMs = durationMs || undefined;
						} else {
							assistantEntry.tools.push({
								callId,
								name: ev.name || 'tool',
								title: ev.toolTitle || ev.name || 'Tool',
								arguments: '{}',
								capability: ev.capability,
								status: declined ? 'cancelled' : ev.isError ? 'error' : 'completed',
								result: ev.result,
								isError: ev.isError,
								destructive: ev.destructive,
								durationMs: durationMs || undefined
							});
						}
						if (ev.mutated) {
							anyMutated = true;
						}
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_ERROR: {
						flushDeltas();
						assistantEntry.error = ev.message || 'An unexpected AI error occurred.';
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_DONE: {
						flushDeltas();
						if (ev.status === 'max_steps' && ev.message) {
							assistantEntry.error = ev.message;
						}
						break;
					}
				}
			}

			finishThinking();
			assistantEntry.activity = undefined;

			if (anyMutated) {
				Promise.allSettled([serversStore.fetchServers(true, true), runPageRefreshers()]);
			}
			await refreshConversationList();
		} catch (err) {
			finishThinking();
			assistantEntry.activity = undefined;
			const isAbort =
				(err instanceof DOMException && err.name === 'AbortError') ||
				abortController?.signal.aborted === true;
			if (isAbort) {
				for (const t of assistantEntry.tools) {
					if (t.status === 'running') {
						t.status = 'cancelled';
						t.result = 'Stopped by user.';
					}
				}
			} else {
				assistantEntry.error = rpcErrorMessage(err, 'Stream connection failed.');
			}
			await refreshConversationList();
		} finally {
			flushDeltas();
			finishThinking();
			assistantEntry.activity = undefined;
			streaming = false;
			streamStartedAt = null;
			abortController = null;
		}
	}

	return {
		get open() {
			return open;
		},
		get width() {
			return width;
		},
		get status() {
			return status;
		},
		get statusLoaded() {
			return statusLoaded;
		},
		get available(): boolean {
			return Boolean(status?.enabled && status?.canUse);
		},
		get configured(): boolean {
			return Boolean(status?.configured);
		},
		get conversations() {
			return conversations;
		},
		get activeId() {
			return activeId;
		},
		get entries() {
			return entries;
		},
		get loadingConversation() {
			return loadingConversation;
		},
		get streaming() {
			return streaming;
		},
		get streamStartedAt() {
			return streamStartedAt;
		},
		get pendingApprovals(): AIToolExecution[] {
			const pending: AIToolExecution[] = [];
			for (const entry of entries) {
				for (const t of entry.tools) {
					if (t.status === 'awaiting_approval' && t.approvalId) {
						pending.push(t);
					}
				}
			}
			return pending;
		},
		get hasPendingApproval(): boolean {
			return this.pendingApprovals.length > 0;
		},
		setOpen(next: boolean) {
			open = next;
			saveUIPrefs();
		},
		toggle() {
			open = !open;
			saveUIPrefs();
		},
		setWidth(next: number) {
			width = Math.max(340, Math.min(680, Math.round(next)));
			saveUIPrefs();
		},
		async syncUser(userId: string | null | undefined) {
			const nextKey = userId ? `user_${userId}` : 'guest';
			if (nextKey === loadedUserKey) return;
			loadedUserKey = nextKey;
			this.stop();
			conversations = [];
			activeId = null;
			entries = [];
			if (!userId) return;
			await refreshConversationList();
			if (conversations.length > 0) {
				await loadConversation(conversations[0].id);
			}
		},
		async refreshStatus() {
			try {
				status = await rpcClient.ai.getAIStatus({}, silentCallOptions);
			} catch {
				status = null;
			} finally {
				statusLoaded = true;
			}
		},
		newChat() {
			if (streaming) this.stop();
			activeId = null;
			entries = [];
		},
		async selectConversation(id: string) {
			if (streaming) this.stop();
			if (id === activeId) return;
			await loadConversation(id);
		},
		async deleteConversation(id: string) {
			if (streaming && activeId === id) this.stop();
			try {
				await rpcClient.ai.deleteConversation(
					create(DeleteAIConversationRequestSchema, { conversationId: id }),
					silentCallOptions
				);
			} catch {
				// Ignore if already deleted
			}
			conversations = conversations.filter((c) => c.id !== id);
			if (activeId === id) {
				if (conversations.length > 0) {
					await loadConversation(conversations[0].id);
				} else {
					activeId = null;
					entries = [];
				}
			}
		},
		async clearAll() {
			if (streaming) this.stop();
			try {
				await rpcClient.ai.clearConversations({}, silentCallOptions);
			} catch {
				// Ignore errors
			}
			conversations = [];
			activeId = null;
			entries = [];
		},
		stop() {
			if (abortController) {
				abortController.abort();
				abortController = null;
			}
		},
		async sendMessage(text: string) {
			const trimmed = text.trim();
			if (!trimmed || streaming) return;

			streaming = true;
			streamStartedAt = Date.now();
			abortController = new AbortController();

			entries.push({
				id: uid(),
				role: 'user',
				content: trimmed,
				tools: [],
				createdAt: Date.now()
			});
			entries.push({
				id: uid(),
				role: 'assistant',
				content: '',
				activity: 'Connecting…',
				tools: [],
				createdAt: Date.now()
			});
			const reactiveAssistant = entries[entries.length - 1];

			const req = create(SendAIMessageRequestSchema, {
				conversationId: activeId ?? '',
				message: trimmed,
				context: buildProtoPageContext()
			});

			const stream = rpcClient.ai.sendMessage(req, {
				signal: abortController.signal,
				headers: silentCallOptions.headers
			});

			await consumeStream(stream, reactiveAssistant);
		},
		async respondToApprovals(decisions: Array<{ approvalId: string; approved: boolean }>) {
			if (streaming || !activeId || decisions.length === 0) return;

			let targetEntry: UIChatEntry | undefined;
			const decisionMap = new Map(decisions.map((d) => [d.approvalId, d.approved]));
			for (let i = entries.length - 1; i >= 0; i--) {
				const e = entries[i];
				for (const t of e.tools) {
					if (t.approvalId && decisionMap.has(t.approvalId) && t.status === 'awaiting_approval') {
						targetEntry = e;
						t.status = decisionMap.get(t.approvalId) ? 'running' : 'cancelled';
					}
				}
			}
			if (!targetEntry) return;

			streaming = true;
			streamStartedAt = Date.now();
			targetEntry.activity = decisions.some((d) => d.approved)
				? 'Running approved actions…'
				: 'Updating assistant…';
			abortController = new AbortController();

			const req = create(ResolveAIToolApprovalsRequestSchema, {
				conversationId: activeId,
				decisions: decisions.map((d) =>
					create(AIToolApprovalDecisionSchema, {
						approvalId: d.approvalId,
						approved: d.approved
					})
				),
				context: buildProtoPageContext()
			});

			const stream = rpcClient.ai.resolveToolApprovals(req, {
				signal: abortController.signal,
				headers: silentCallOptions.headers
			});

			await consumeStream(stream, targetEntry);
		},
		async respondToApproval(approvalId: string, approved: boolean) {
			await this.respondToApprovals([{ approvalId, approved }]);
		},
		async respondToAllPendingApprovals(approved: boolean) {
			const pending = this.pendingApprovals;
			if (pending.length === 0) return;
			await this.respondToApprovals(pending.map((t) => ({ approvalId: t.approvalId!, approved })));
		}
	};
}

export const aiChat = createAIChatStore();
