import { browser } from '$app/environment';
import { rpcClient, silentCallOptions } from '$lib/api/rpc-client';
import { authStore } from '$lib/stores/auth';
import { serversStore } from '$lib/stores/servers';
import { runPageRefreshers } from '$lib/stores/refresh';
import { aiContext } from '$lib/stores/ai-context.svelte';
import type { GetAIStatusResponse } from '$lib/proto/discopanel/v1/ai_pb';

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

interface StreamEvent {
	type: string;
	text?: string;
	call_id?: string;
	name?: string;
	title?: string;
	arguments?: unknown;
	result?: string;
	is_error?: boolean;
	mutated?: boolean;
	destructive?: boolean;
	duration_ms?: number;
	tool_calls?: AIToolCallWire[];
	step?: number;
	status?: string;
	message?: string;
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

function formatArgs(args: unknown): string {
	if (args == null) return '{}';
	if (typeof args === 'string') return args;
	try {
		return JSON.stringify(args, null, 2);
	} catch {
		return String(args);
	}
}

function normalizeArgsObject(args: unknown): unknown {
	if (typeof args === 'string') {
		try {
			return JSON.parse(args);
		} catch {
			return {};
		}
	}
	return args ?? {};
}

function makeTitle(text: string): string {
	const cleaned = text.replace(/\s+/g, ' ').trim();
	if (!cleaned) return 'New chat';
	return cleaned.length > 48 ? `${cleaned.slice(0, 48)}…` : cleaned;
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
			// Reset any in-flight tool states left behind by a hard page refresh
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
			const headers: Record<string, string> = {
				'Content-Type': 'application/json',
				Accept: 'text/event-stream'
			};
			const token = authStore.getToken();
			if (token) {
				headers['Authorization'] = `Bearer ${token}`;
			}

			const response = await fetch('/api/v1/ai/chat', {
				method: 'POST',
				headers,
				signal: abortController.signal,
				body: JSON.stringify({
					messages: conv.wireMessages,
					context: aiContext.payload,
					resume_decision: resumeDecision
				})
			});

			if (!response.ok) {
				let errMsg = `Request failed (${response.status})`;
				try {
					const body = (await response.json()) as { error?: string };
					if (body?.error) errMsg = body.error;
				} catch {
					// Keep default error message
				}
				assistantEntry.error = errMsg;
				touchConversation(conv);
				return;
			}

			if (!response.body) {
				assistantEntry.error = 'Streaming response body unavailable.';
				touchConversation(conv);
				return;
			}

			const reader = response.body.getReader();
			const decoder = new TextDecoder();
			let buffer = '';

			while (true) {
				const { done, value } = await reader.read();
				if (done) break;

				buffer += decoder.decode(value, { stream: true });
				const chunks = buffer.split('\n\n');
				buffer = chunks.pop() ?? '';

				for (const chunk of chunks) {
					const lines = chunk.split('\n');
					for (const rawLine of lines) {
						const line = rawLine.trim();
						if (!line.startsWith('data:')) continue;
						const data = line.slice(5).trim();
						if (!data) continue;

						let ev: StreamEvent;
						try {
							ev = JSON.parse(data) as StreamEvent;
						} catch {
							continue;
						}

						switch (ev.type) {
							case 'status': {
								assistantEntry.activity = ev.message || 'Thinking…';
								break;
							}
							case 'thinking_delta': {
								const t = ev.text ?? '';
								if (thinkingSegmentStart === null) {
									thinkingSegmentStart = Date.now();
								}
								assistantEntry.thinkingActive = true;
								assistantEntry.activity = 'Thinking…';
								segThinking += t;
								assistantEntry.thinking = (assistantEntry.thinking ?? '') + t;
								break;
							}
							case 'text_delta': {
								finishThinking();
								assistantEntry.activity = 'Writing response…';
								const t = ev.text ?? '';
								segText += t;
								assistantEntry.content += t;
								break;
							}
							case 'assistant_turn': {
								finishThinking();
								flushSegmentToWire(ev.tool_calls);
								break;
							}
							case 'approval_required': {
								finishThinking();
								assistantEntry.activity = undefined;
								const callId = ev.call_id ?? uid();
								const existing = assistantEntry.tools.find((t) => t.callId === callId);
								if (existing) {
									existing.status = 'awaiting_approval';
									existing.destructive = true;
								} else {
									assistantEntry.tools.push({
										callId,
										name: ev.name ?? 'tool',
										title: ev.title || ev.name || 'Destructive action',
										arguments: formatArgs(ev.arguments),
										status: 'awaiting_approval',
										destructive: true
									});
								}
								break;
							}
							case 'tool_start': {
								finishThinking();
								const title = ev.title || ev.name || 'Tool';
								assistantEntry.activity = `Running ${title}…`;
								const callId = ev.call_id ?? uid();
								const existing = assistantEntry.tools.find((t) => t.callId === callId);
								if (existing) {
									existing.status = 'running';
								} else {
									assistantEntry.tools.push({
										callId,
										name: ev.name ?? 'tool',
										title,
										arguments: formatArgs(ev.arguments),
										status: 'running',
										destructive: ev.destructive
									});
								}
								break;
							}
							case 'tool_result': {
								const callId = ev.call_id ?? '';
								const existing = assistantEntry.tools.find((t) => t.callId === callId);
								const cancelled =
									ev.is_error && ev.result === 'Tool execution was cancelled by the user.';
								if (existing) {
									existing.status = cancelled ? 'cancelled' : ev.is_error ? 'error' : 'completed';
									existing.result = ev.result ?? '';
									existing.isError = ev.is_error;
									existing.durationMs = ev.duration_ms;
								} else {
									assistantEntry.tools.push({
										callId,
										name: ev.name ?? 'tool',
										title: ev.title || ev.name || 'Tool',
										arguments: '{}',
										status: cancelled ? 'cancelled' : ev.is_error ? 'error' : 'completed',
										result: ev.result ?? '',
										isError: ev.is_error,
										destructive: ev.destructive,
										durationMs: ev.duration_ms
									});
								}

								conv.wireMessages.push({
									role: 'tool',
									tool_call_id: callId,
									tool_name: ev.name,
									content: ev.result ?? '',
									is_error: ev.is_error
								});

								if (ev.mutated) {
									anyMutated = true;
								}
								break;
							}
							case 'error': {
								assistantEntry.error = ev.message || 'An unexpected AI error occurred.';
								break;
							}
							case 'done': {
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
				}
			}

			// Flush any trailing assistant text if the stream closed cleanly without a final done event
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
			if (err instanceof DOMException && err.name === 'AbortError') {
				flushSegmentToWire();
				for (const t of assistantEntry.tools) {
					if (t.status === 'running') {
						t.status = 'cancelled';
						t.result = 'Stopped by user.';
					}
				}
				touchConversation(conv);
			} else {
				assistantEntry.error = err instanceof Error ? err.message : 'Stream connection failed.';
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

			// Re-fetch reactive proxy reference inside Svelte 5 state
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

			// Ensure wireMessages contains valid normalized tool_calls before resuming
			for (const wm of conv.wireMessages) {
				if (wm.tool_calls) {
					wm.tool_calls = wm.tool_calls.map((tc) => ({
						...tc,
						arguments: normalizeArgsObject(tc.arguments)
					}));
				}
			}

			await runStream(conv, targetEntry, { call_id: callId, approved });
		}
	};
}

export const aiChat = createAIChatStore();
