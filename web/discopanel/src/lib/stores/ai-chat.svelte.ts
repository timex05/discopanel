import { browser } from '$app/environment';
import { create } from '@bufbuild/protobuf';
import { rpcClient, rpcErrorMessage, silentCallOptions } from '$lib/api/rpc-client';
import { serversStore } from '$lib/stores/servers';
import { runPageRefreshers } from '$lib/stores/refresh';
import { aiContext } from '$lib/stores/ai-context.svelte';
import {
	AIChatEventType,
	AIChatMessageSchema,
	AIChatRequestSchema,
	AIPageContextSchema,
	AIResumeDecisionSchema,
	AIServerContextSchema,
	AIToolCallSchema,
	type GetAIStatusResponse
} from '$lib/proto/discopanel/v1/ai_pb';

export interface AIToolCallWire {
	id: string;
	name: string;
	arguments: unknown;
	extra_content?: unknown;
}

export interface AIToolExecution {
	callId: string;
	name: string;
	title: string;
	arguments: string;
	status: 'running' | 'awaiting_approval' | 'completed' | 'error' | 'cancelled';
	result?: string;
	isError?: boolean;
	destructive?: boolean;
	durationMs?: number;
}

export interface AIMessagePart {
	role: 'user' | 'assistant' | 'tool';
	content: string;
	thinking?: string;
	tool_calls?: AIToolCallWire[];
	tool_call_id?: string;
	tool_name?: string;
	is_error?: boolean;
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

export interface AIConversation {
	id: string;
	title: string;
	updatedAt: number;
	entries: UIChatEntry[];
	wireMessages: AIMessagePart[];
}

interface PersistedUserState {
	activeId: string | null;
	conversations: AIConversation[];
}

const MAX_CONVERSATIONS = 25;
const STORAGE_PREFIX = 'discopanel_ai_v1_';
const UI_PREFS_KEY = 'discopanel_ai_ui_v1';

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

function toJsonString(value: unknown, fallback = ''): string {
	if (value == null) return fallback;
	if (typeof value === 'string') return value || fallback;
	try {
		return JSON.stringify(value);
	} catch {
		return fallback;
	}
}

function parseJsonOrRaw(raw: string): unknown {
	if (!raw) return undefined;
	try {
		return JSON.parse(raw);
	} catch {
		return raw;
	}
}

function makeTitle(text: string): string {
	const cleaned = text.replace(/\s+/g, ' ').trim();
	if (!cleaned) return 'New chat';
	return cleaned.length > 48 ? `${cleaned.slice(0, 48)}…` : cleaned;
}

function buildProtoChatRequest(
	wireMessages: AIMessagePart[],
	resumeDecision?: { call_id: string; approved: boolean }
) {
	const ctx = aiContext.payload;
	const protoCtx = create(AIPageContextSchema, {
		pathname: ctx.pathname,
		section: ctx.section,
		activeTab: ctx.active_tab ?? '',
		server: ctx.server
			? create(AIServerContextSchema, {
					id: ctx.server.id,
					name: ctx.server.name,
					status: ctx.server.status,
					mcVersion: ctx.server.mc_version,
					modLoader: ctx.server.mod_loader,
					players: ctx.server.players ?? '',
					memoryMb: ctx.server.memory_mb ?? 0,
					port: ctx.server.port ?? 0,
					activePath: ctx.server.active_path ?? ''
				})
			: undefined
	});

	const protoMsgs = wireMessages.map((m) =>
		create(AIChatMessageSchema, {
			role: m.role,
			content: m.content,
			thinking: m.thinking ?? '',
			toolCallId: m.tool_call_id ?? '',
			toolName: m.tool_name ?? '',
			isError: m.is_error ?? false,
			toolCalls: (m.tool_calls ?? []).map((tc) =>
				create(AIToolCallSchema, {
					id: tc.id,
					name: tc.name,
					argumentsJson: toJsonString(tc.arguments, '{}'),
					extraContentJson: toJsonString(tc.extra_content, '')
				})
			)
		})
	);

	return create(AIChatRequestSchema, {
		messages: protoMsgs,
		context: protoCtx,
		resumeDecision: resumeDecision
			? create(AIResumeDecisionSchema, {
					callId: resumeDecision.call_id,
					approved: resumeDecision.approved
				})
			: undefined
	});
}

function createAIChatStore() {
	let open = $state(false);
	let width = $state(420);
	let status = $state<GetAIStatusResponse | null>(null);
	let statusLoaded = $state(false);

	let currentUserKey = 'guest';
	let loadedUserKey: string | null = null;
	let conversations = $state<AIConversation[]>([]);
	let activeId = $state<string | null>(null);
	let streaming = $state(false);
	let streamStartedAt = $state<number | null>(null);
	let abortController: AbortController | null = null;

	// Load persisted UI preferences (sidebar open/width)
	if (browser) {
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

	function saveUserConversations() {
		if (!browser) return;
		try {
			const trimmed = conversations.slice(0, MAX_CONVERSATIONS);
			const payload: PersistedUserState = {
				activeId,
				conversations: trimmed
			};
			localStorage.setItem(STORAGE_PREFIX + currentUserKey, JSON.stringify(payload));
		} catch {
			// Ignore quota errors
		}
	}

	function loadUserConversations(userKey: string) {
		currentUserKey = userKey || 'guest';
		if (!browser) return;
		try {
			const raw = localStorage.getItem(STORAGE_PREFIX + currentUserKey);
			if (!raw) {
				conversations = [];
				activeId = null;
				return;
			}
			const parsed = JSON.parse(raw) as PersistedUserState;
			const loaded = Array.isArray(parsed.conversations) ? parsed.conversations : [];
			// Reset any in-flight states left behind by a hard page refresh
			for (const conv of loaded) {
				for (const entry of conv.entries) {
					entry.activity = undefined;
					entry.thinkingActive = false;
					for (const t of entry.tools) {
						if (t.status === 'running') {
							t.status = 'error';
							t.result = t.result || 'Interrupted before completion.';
						}
					}
				}
			}
			conversations = loaded;
			activeId =
				parsed.activeId && loaded.some((c) => c.id === parsed.activeId)
					? parsed.activeId
					: (loaded[0]?.id ?? null);
		} catch {
			conversations = [];
			activeId = null;
		}
	}

	function ensureActiveConversation(): AIConversation {
		const existing = conversations.find((c) => c.id === activeId);
		if (existing) return existing;
		const fresh: AIConversation = {
			id: uid(),
			title: 'New chat',
			updatedAt: Date.now(),
			entries: [],
			wireMessages: []
		};
		conversations = [fresh, ...conversations].slice(0, MAX_CONVERSATIONS);
		activeId = fresh.id;
		saveUserConversations();
		return fresh;
	}

	function touchConversation(conv: AIConversation) {
		conv.updatedAt = Date.now();
		conversations = [conv, ...conversations.filter((c) => c.id !== conv.id)].slice(
			0,
			MAX_CONVERSATIONS
		);
		saveUserConversations();
	}

	async function runStream(
		conv: AIConversation,
		assistantEntry: UIChatEntry,
		resumeDecision?: { call_id: string; approved: boolean }
	) {
		if (streaming) return;
		streaming = true;
		streamStartedAt = Date.now();
		assistantEntry.activity = resumeDecision
			? resumeDecision.approved
				? 'Running approved action…'
				: 'Updating assistant…'
			: 'Connecting…';
		abortController = new AbortController();

		let anyMutated = false;
		let segText = '';
		let segThinking = '';
		let thinkingSegmentStart: number | null = null;

		const finishThinking = () => {
			if (thinkingSegmentStart !== null) {
				assistantEntry.thinkingMs =
					(assistantEntry.thinkingMs ?? 0) + (Date.now() - thinkingSegmentStart);
				thinkingSegmentStart = null;
			}
			assistantEntry.thinkingActive = false;
		};

		const flushSegmentToWire = (toolCalls?: AIToolCallWire[]) => {
			if (!segText && !segThinking && (!toolCalls || toolCalls.length === 0)) return;
			conv.wireMessages.push({
				role: 'assistant',
				content: segText,
				thinking: segThinking || undefined,
				tool_calls: toolCalls && toolCalls.length > 0 ? toolCalls : undefined
			});
			segText = '';
			segThinking = '';
		};

		try {
			const req = buildProtoChatRequest(conv.wireMessages, resumeDecision);
			const stream = rpcClient.ai.chat(req, {
				signal: abortController.signal,
				headers: silentCallOptions.headers
			});

			for await (const ev of stream) {
				switch (ev.type) {
					case AIChatEventType.AI_CHAT_EVENT_TYPE_KEEPALIVE:
						break;
					case AIChatEventType.AI_CHAT_EVENT_TYPE_STATUS: {
						assistantEntry.activity = ev.message || 'Thinking…';
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_THINKING_DELTA: {
						const t = ev.text;
						if (thinkingSegmentStart === null) {
							thinkingSegmentStart = Date.now();
						}
						assistantEntry.thinkingActive = true;
						assistantEntry.activity = 'Thinking…';
						segThinking += t;
						assistantEntry.thinking = (assistantEntry.thinking ?? '') + t;
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_TEXT_DELTA: {
						finishThinking();
						assistantEntry.activity = 'Writing response…';
						const t = ev.text;
						segText += t;
						assistantEntry.content += t;
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_ASSISTANT_TURN: {
						finishThinking();
						const wireCalls: AIToolCallWire[] = ev.toolCalls.map((tc) => ({
							id: tc.id,
							name: tc.name,
							arguments: parseJsonOrRaw(tc.argumentsJson) ?? {},
							extra_content: parseJsonOrRaw(tc.extraContentJson)
						}));
						flushSegmentToWire(wireCalls);
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_APPROVAL_REQUIRED: {
						finishThinking();
						assistantEntry.activity = undefined;
						const callId = ev.callId || uid();
						const existing = assistantEntry.tools.find((t) => t.callId === callId);
						if (existing) {
							existing.status = 'awaiting_approval';
							existing.destructive = true;
						} else {
							assistantEntry.tools.push({
								callId,
								name: ev.name || 'tool',
								title: ev.title || ev.name || 'Destructive action',
								arguments: formatArgs(ev.argumentsJson),
								status: 'awaiting_approval',
								destructive: true
							});
						}
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_TOOL_START: {
						finishThinking();
						const title = ev.title || ev.name || 'Tool';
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
								status: 'running',
								destructive: ev.destructive
							});
						}
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_TOOL_RESULT: {
						const callId = ev.callId;
						const existing = assistantEntry.tools.find((t) => t.callId === callId);
						const cancelled =
							ev.isError && ev.result === 'Tool execution was cancelled by the user.';
						const durationMs = Number(ev.durationMs);
						if (existing) {
							existing.status = cancelled ? 'cancelled' : ev.isError ? 'error' : 'completed';
							existing.result = ev.result;
							existing.isError = ev.isError;
							existing.durationMs = durationMs;
						} else {
							assistantEntry.tools.push({
								callId,
								name: ev.name || 'tool',
								title: ev.title || ev.name || 'Tool',
								arguments: '{}',
								status: cancelled ? 'cancelled' : ev.isError ? 'error' : 'completed',
								result: ev.result,
								isError: ev.isError,
								destructive: ev.destructive,
								durationMs
							});
						}

						conv.wireMessages.push({
							role: 'tool',
							tool_call_id: callId,
							tool_name: ev.name,
							content: ev.result,
							is_error: ev.isError
						});

						if (ev.mutated) {
							anyMutated = true;
						}
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_ERROR: {
						assistantEntry.error = ev.message || 'An unexpected AI error occurred.';
						break;
					}
					case AIChatEventType.AI_CHAT_EVENT_TYPE_DONE: {
						if (ev.status !== 'awaiting_approval') {
							flushSegmentToWire();
						}
						if (ev.status === 'max_steps' && ev.message) {
							assistantEntry.error = ev.message;
						}
						break;
					}
				}
			}

			finishThinking();
			assistantEntry.activity = undefined;
			flushSegmentToWire();
			touchConversation(conv);

			if (anyMutated) {
				Promise.allSettled([serversStore.fetchServers(true, true), runPageRefreshers()]);
			}
		} catch (err) {
			finishThinking();
			assistantEntry.activity = undefined;
			const isAbort =
				(err instanceof DOMException && err.name === 'AbortError') ||
				abortController?.signal.aborted === true;
			if (isAbort) {
				flushSegmentToWire();
				for (const t of assistantEntry.tools) {
					if (t.status === 'running') {
						t.status = 'cancelled';
						t.result = 'Stopped by user.';
					}
				}
				touchConversation(conv);
			} else {
				assistantEntry.error = rpcErrorMessage(err, 'Stream connection failed.');
				touchConversation(conv);
			}
		} finally {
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
		get activeConversation(): AIConversation | null {
			return conversations.find((c) => c.id === activeId) ?? null;
		},
		get streaming() {
			return streaming;
		},
		get streamStartedAt() {
			return streamStartedAt;
		},
		get hasPendingApproval(): boolean {
			const conv = conversations.find((c) => c.id === activeId);
			if (!conv) return false;
			return conv.entries.some((e) => e.tools.some((t) => t.status === 'awaiting_approval'));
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
		syncUser(userId: string | null | undefined) {
			const nextKey = userId ? `user_${userId}` : 'guest';
			if (nextKey === loadedUserKey) return;
			loadedUserKey = nextKey;
			this.stop();
			loadUserConversations(nextKey);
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
			const fresh: AIConversation = {
				id: uid(),
				title: 'New chat',
				updatedAt: Date.now(),
				entries: [],
				wireMessages: []
			};
			conversations = [fresh, ...conversations].slice(0, MAX_CONVERSATIONS);
			activeId = fresh.id;
			saveUserConversations();
		},
		selectConversation(id: string) {
			if (streaming) this.stop();
			if (conversations.some((c) => c.id === id)) {
				activeId = id;
				saveUserConversations();
			}
		},
		deleteConversation(id: string) {
			if (streaming && activeId === id) this.stop();
			conversations = conversations.filter((c) => c.id !== id);
			if (activeId === id) {
				activeId = conversations[0]?.id ?? null;
			}
			saveUserConversations();
		},
		clearAll() {
			if (streaming) this.stop();
			conversations = [];
			activeId = null;
			saveUserConversations();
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

			const conv = ensureActiveConversation();
			if (conv.entries.length === 0) {
				conv.title = makeTitle(trimmed);
			}

			conv.entries.push({
				id: uid(),
				role: 'user',
				content: trimmed,
				tools: [],
				createdAt: Date.now()
			});
			conv.wireMessages.push({
				role: 'user',
				content: trimmed
			});

			const assistantEntry: UIChatEntry = {
				id: uid(),
				role: 'assistant',
				content: '',
				tools: [],
				createdAt: Date.now()
			};
			conv.entries.push(assistantEntry);
			touchConversation(conv);

			const reactiveConv = conversations.find((c) => c.id === conv.id)!;
			const reactiveAssistant = reactiveConv.entries[reactiveConv.entries.length - 1];
			await runStream(reactiveConv, reactiveAssistant);
		},
		async respondToApproval(callId: string, approved: boolean) {
			if (streaming) return;
			const conv = conversations.find((c) => c.id === activeId);
			if (!conv) return;

			let targetEntry: UIChatEntry | undefined;
			for (let i = conv.entries.length - 1; i >= 0; i--) {
				const e = conv.entries[i];
				const tool = e.tools.find((t) => t.callId === callId && t.status === 'awaiting_approval');
				if (tool) {
					targetEntry = e;
					tool.status = approved ? 'running' : 'cancelled';
					break;
				}
			}
			if (!targetEntry) return;

			await runStream(conv, targetEntry, { call_id: callId, approved });
		}
	};
}

export const aiChat = createAIChatStore();
