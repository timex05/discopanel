<script lang="ts">
	import { onMount } from 'svelte';
	import { create } from '@bufbuild/protobuf';
	import { registerRefresh } from '$lib/stores/refresh';
	import { canUpdateSettings } from '$lib/stores/auth';
	import { aiChat } from '$lib/stores/ai-chat.svelte';
	import { notify } from '$lib/stores/activity.svelte';
	import { rpcClient, rpcErrorMessage } from '$lib/api/rpc-client';
	import SettingRow from '$lib/components/app/setting-row.svelte';
	import DiscoAILogo from '$lib/components/app/disco-ai-logo.svelte';
	import { Badge } from '$lib/components/ui/badge';
	import { Button } from '$lib/components/ui/button';
	import { Input } from '$lib/components/ui/input';
	import { Switch } from '$lib/components/ui/switch';
	import { Textarea } from '$lib/components/ui/textarea';
	import { Skeleton } from '$lib/components/ui/skeleton';
	import * as Select from '$lib/components/ui/select';
	import {
		UpdateAIConfigRequestSchema,
		TestAIConnectionRequestSchema,
		ListAIModelsRequestSchema,
		type GetAIConfigResponse,
		type AIModelInfo
	} from '$lib/proto/discopanel/v1/ai_pb';
	import {
		Loader2,
		Check,
		X,
		Save,
		RotateCcw,
		RefreshCw,
		PlugZap,
		Shield,
		Lock,
		Trash2
	} from '@lucide/svelte';

	const PROVIDER_LABELS: Record<string, string> = {
		openai: 'OpenAI-compatible API',
		anthropic: 'Anthropic Messages API',
		gemini: 'Google Gemini API',
		ollama: 'Ollama Native API'
	};

	const DEFAULT_BASE_URLS: Record<string, string> = {
		openai: 'https://api.openai.com/v1',
		anthropic: 'https://api.anthropic.com',
		gemini: 'https://generativelanguage.googleapis.com/v1beta/openai',
		ollama: 'http://localhost:11434'
	};

	const PRESETS = [
		{
			label: 'OpenAI',
			provider: 'openai',
			baseUrl: 'https://api.openai.com/v1',
			model: 'gpt-4o-mini'
		},
		{
			label: 'Anthropic',
			provider: 'anthropic',
			baseUrl: 'https://api.anthropic.com',
			model: 'claude-sonnet-4-20250514'
		},
		{
			label: 'Google Gemini',
			provider: 'gemini',
			baseUrl: 'https://generativelanguage.googleapis.com/v1beta/openai',
			model: 'models/gemini-2.5-flash'
		},
		{
			label: 'Ollama',
			provider: 'ollama',
			baseUrl: 'http://localhost:11434',
			model: 'qwen2.5:14b'
		},
		{
			label: 'OpenRouter',
			provider: 'openai',
			baseUrl: 'https://openrouter.ai/api/v1',
			model: 'anthropic/claude-sonnet-4'
		},
		{
			label: 'DeepSeek',
			provider: 'openai',
			baseUrl: 'https://api.deepseek.com/v1',
			model: 'deepseek-chat'
		},
		{
			label: 'Groq',
			provider: 'openai',
			baseUrl: 'https://api.groq.com/openai/v1',
			model: 'llama-3.3-70b-versatile'
		},
		{
			label: 'Mistral',
			provider: 'openai',
			baseUrl: 'https://api.mistral.ai/v1',
			model: 'mistral-large-latest'
		},
		{
			label: 'Together',
			provider: 'openai',
			baseUrl: 'https://api.together.xyz/v1',
			model: 'meta-llama/Llama-3.3-70B-Instruct-Turbo'
		},
		{
			label: 'xAI',
			provider: 'openai',
			baseUrl: 'https://api.x.ai/v1',
			model: 'grok-3-mini'
		},
		{
			label: 'LiteLLM',
			provider: 'openai',
			baseUrl: 'http://localhost:4000/v1',
			model: 'gpt-4o-mini'
		},
		{
			label: 'vLLM',
			provider: 'openai',
			baseUrl: 'http://localhost:8000/v1',
			model: 'Qwen/Qwen2.5-14B-Instruct'
		},
		{
			label: 'LM Studio',
			provider: 'openai',
			baseUrl: 'http://localhost:1234/v1',
			model: 'local-model'
		}
	] as const;

	let loading = $state(true);
	let saving = $state(false);
	let testing = $state(false);
	let fetchingModels = $state(false);

	let config = $state<GetAIConfigResponse | null>(null);
	let enabled = $state(false);
	let provider = $state('openai');
	let baseUrl = $state('https://api.openai.com/v1');
	let apiKeyInput = $state('');
	let clearApiKey = $state(false);
	let model = $state('gpt-4o-mini');
	let systemPrompt = $state('');
	let maxSteps = $state(12);
	let maxTokens = $state(8192);
	let readOnly = $state(false);

	let availableModels = $state<AIModelInfo[]>([]);
	let testResult = $state<{ ok: boolean; message: string; latencyMs: number } | null>(null);

	let canEdit = $derived($canUpdateSettings);
	let keyManagedByEnv = $derived(Boolean(config?.apiKeyManagedByEnv));

	let hasChanges = $derived(
		config != null &&
			(enabled !== config.enabled ||
				provider !== config.provider ||
				baseUrl.trim() !== config.baseUrl ||
				(!keyManagedByEnv && (apiKeyInput.trim() !== '' || clearApiKey)) ||
				model.trim() !== config.model ||
				systemPrompt.trim() !== config.systemPrompt ||
				Number(maxSteps) !== config.maxSteps ||
				Number(maxTokens) !== config.maxTokens ||
				readOnly !== config.readOnly)
	);

	function applyConfig(res: GetAIConfigResponse) {
		config = res;
		enabled = res.enabled;
		provider = res.provider || 'openai';
		baseUrl = res.baseUrl || DEFAULT_BASE_URLS[provider] || 'https://api.openai.com/v1';
		apiKeyInput = '';
		clearApiKey = false;
		model = res.model || '';
		systemPrompt = res.systemPrompt || '';
		maxSteps = res.maxSteps || 12;
		maxTokens = res.maxTokens || 8192;
		readOnly = res.readOnly;
	}

	async function loadConfig() {
		loading = true;
		try {
			const res = await rpcClient.ai.getAIConfig({});
			applyConfig(res);
		} catch (error) {
			console.error('Failed to load DiscoAI config:', error);
		} finally {
			loading = false;
		}
	}

	function discardChanges() {
		if (config) applyConfig(config);
		testResult = null;
	}

	function applyPreset(preset: (typeof PRESETS)[number]) {
		provider = preset.provider;
		baseUrl = preset.baseUrl;
		model = preset.model;
		testResult = null;
	}

	async function saveSettings() {
		if (!config) return;
		saving = true;
		try {
			const req = create(UpdateAIConfigRequestSchema, {
				enabled,
				provider,
				baseUrl: baseUrl.trim(),
				model: model.trim(),
				systemPrompt: systemPrompt.trim(),
				maxSteps: Math.max(1, Math.min(25, Math.round(Number(maxSteps) || 12))),
				maxTokens: Math.max(256, Math.min(131072, Math.round(Number(maxTokens) || 8192))),
				readOnly
			});
			if (!keyManagedByEnv) {
				if (clearApiKey) {
					req.clearApiKey = true;
				} else if (apiKeyInput.trim()) {
					req.apiKey = apiKeyInput.trim();
				}
			}

			const res = await rpcClient.ai.updateAIConfig(req);
			if (res.config) {
				applyConfig(res.config);
			}
			await aiChat.refreshStatus();
			notify.success('DiscoAI settings saved');
		} catch (error) {
			notify.error(rpcErrorMessage(error, 'Failed to save DiscoAI settings'));
		} finally {
			saving = false;
		}
	}

	async function testConnection() {
		testing = true;
		testResult = null;
		try {
			const req = create(TestAIConnectionRequestSchema, {
				provider,
				baseUrl: baseUrl.trim(),
				model: model.trim()
			});
			if (!keyManagedByEnv) {
				if (clearApiKey) {
					req.clearApiKey = true;
				} else if (apiKeyInput.trim()) {
					req.apiKey = apiKeyInput.trim();
				}
			}
			const res = await rpcClient.ai.testAIConnection(req);
			testResult = {
				ok: res.ok,
				message: res.message,
				latencyMs: Number(res.latencyMs)
			};
			if (res.ok) {
				notify.success(res.message);
			} else {
				notify.error(res.message);
			}
		} catch (error) {
			const message = rpcErrorMessage(error, 'Connection test failed');
			testResult = { ok: false, message, latencyMs: 0 };
			notify.error(message);
		} finally {
			testing = false;
		}
	}

	async function fetchModels() {
		fetchingModels = true;
		try {
			const req = create(ListAIModelsRequestSchema, {
				provider,
				baseUrl: baseUrl.trim()
			});
			if (!keyManagedByEnv) {
				if (clearApiKey) {
					req.clearApiKey = true;
				} else if (apiKeyInput.trim()) {
					req.apiKey = apiKeyInput.trim();
				}
			}
			const res = await rpcClient.ai.listAIModels(req);
			availableModels = res.models;
			if (res.models.length === 0) {
				notify.info('Provider returned no models');
			} else {
				notify.success(`Loaded ${res.models.length} models`);
			}
		} catch (error) {
			notify.error(rpcErrorMessage(error, 'Failed to fetch models'));
		} finally {
			fetchingModels = false;
		}
	}

	onMount(() => {
		loadConfig();
		return registerRefresh(loadConfig);
	});
</script>

{#snippet stateBadge(on: boolean, onLabel: string, offLabel: string)}
	<Badge variant={on ? 'default' : 'outline'}>
		{#if on}
			<Check class="size-3" />
			{onLabel}
		{:else}
			<X class="size-3" />
			{offLabel}
		{/if}
	</Badge>
{/snippet}

{#if loading}
	<div class="space-y-4">
		<Skeleton class="h-64 rounded-xl" />
		<Skeleton class="h-64 rounded-xl" />
	</div>
{:else if config}
	<div class="space-y-4">
		<!-- General / Access Section -->
		<section class="overflow-hidden rounded-xl border bg-card">
			<header
				class="flex flex-wrap items-center justify-between gap-2 border-b bg-muted/30 px-4 py-3"
			>
				<div class="min-w-0">
					<h3 class="flex items-center gap-2 text-sm font-semibold">
						<DiscoAILogo variant="chip" class="size-5" />
						DiscoAI assistant
					</h3>
					<p class="mt-0.5 text-xs text-muted-foreground">
						Context-aware right-hand sidebar assistant connected in-process to DiscoPanel's MCP
						tools
					</p>
				</div>
				{#if enabled}
					<Badge variant="outline" class="border-status-ok/25 bg-status-ok/10 text-status-ok">
						<Check class="size-3" />
						Enabled
					</Badge>
				{:else}
					<Badge variant="outline">Disabled</Badge>
				{/if}
			</header>

			<div class="divide-y">
				<SettingRow
					id="ai-enabled"
					controlId="ai-enabled-input"
					label="Enable DiscoAI"
					description="Show the DiscoAI sidebar toggle for roles granted AI Read access"
					modified={enabled !== config.enabled}
				>
					<div class="flex h-9 items-center sm:justify-end">
						{#if canEdit}
							<Switch
								id="ai-enabled-input"
								checked={enabled}
								onCheckedChange={(v) => (enabled = v)}
								disabled={saving}
							/>
						{:else}
							{@render stateBadge(enabled, 'Enabled', 'Disabled')}
						{/if}
					</div>
				</SettingRow>

				<SettingRow
					id="ai-readonly"
					controlId="ai-readonly-input"
					label="Global read-only mode"
					description="Disable AI Write and AI Execute across all roles, including admins"
					modified={readOnly !== config.readOnly}
				>
					<div class="flex h-9 items-center sm:justify-end">
						{#if canEdit}
							<Switch
								id="ai-readonly-input"
								checked={readOnly}
								onCheckedChange={(v) => (readOnly = v)}
								disabled={saving}
							/>
						{:else}
							{@render stateBadge(readOnly, 'Read-only', 'Read & Write')}
						{/if}
					</div>
				</SettingRow>
			</div>

			<div
				class="flex items-start gap-2.5 border-t bg-muted/15 px-4 py-3 text-xs text-muted-foreground"
			>
				<Shield class="mt-0.5 size-4 shrink-0 text-primary" />
				<p>
					Role access is controlled in <strong class="font-medium text-foreground"
						>Settings &gt; Roles</strong
					>
					via <strong class="font-medium text-foreground">DiscoAI: Read / Write / Execute</strong>,
					always intersected with the user's regular panel permissions. Every mutating tool pauses
					for explicit in-chat approval, and identity, token, role, and AI-config mutations are
					permanently blocked from LLM invocation.
				</p>
			</div>
		</section>

		<!-- Provider & Model Configuration -->
		<section class="overflow-hidden rounded-xl border bg-card">
			<header
				class="flex flex-wrap items-center justify-between gap-2 border-b bg-muted/30 px-4 py-3"
			>
				<div class="min-w-0">
					<h3 class="text-sm font-semibold">Provider &amp; model</h3>
					<p class="mt-0.5 text-xs text-muted-foreground">
						Global credentials and endpoint used for DiscoAI requests
					</p>
				</div>
				{#if canEdit}
					<div class="flex flex-wrap items-center gap-1">
						{#each PRESETS as preset (preset.label)}
							<Button
								size="sm"
								variant="outline"
								class="h-7 px-2 text-xs"
								onclick={() => applyPreset(preset)}
								disabled={saving}
							>
								{preset.label}
							</Button>
						{/each}
					</div>
				{/if}
			</header>

			<div class="divide-y">
				<SettingRow
					id="ai-provider"
					controlId="ai-provider-select"
					label="API protocol"
					description="Choose the wire protocol adapter (OpenAI-compatible covers OpenRouter, DeepSeek, Groq, Mistral, LiteLLM, vLLM, and LM Studio)"
					modified={provider !== config.provider}
				>
					{#if canEdit}
						<Select.Root
							type="single"
							value={provider}
							onValueChange={(v) => {
								if (!v) return;
								const prevDefault = DEFAULT_BASE_URLS[provider];
								provider = v;
								if (!baseUrl.trim() || baseUrl.trim() === prevDefault) {
									baseUrl = DEFAULT_BASE_URLS[v] ?? baseUrl;
								}
							}}
							disabled={saving}
						>
							<Select.Trigger id="ai-provider-select" class="h-9 w-full sm:w-64">
								{PROVIDER_LABELS[provider] ?? 'OpenAI-compatible API'}
							</Select.Trigger>
							<Select.Content>
								<Select.Item value="openai">OpenAI-compatible API</Select.Item>
								<Select.Item value="anthropic">Anthropic Messages API</Select.Item>
								<Select.Item value="gemini">Google Gemini API</Select.Item>
								<Select.Item value="ollama">Ollama Native API</Select.Item>
							</Select.Content>
						</Select.Root>
					{:else}
						<div class="flex h-9 items-center sm:justify-end">
							<Badge variant="secondary">
								{PROVIDER_LABELS[provider] ?? provider}
							</Badge>
						</div>
					{/if}
				</SettingRow>

				<SettingRow
					id="ai-base-url"
					controlId="ai-base-url-input"
					label="Endpoint base URL"
					description={config.allowPrivateEndpoints
						? 'API base URL (private LAN and loopback endpoints are enabled on this host)'
						: 'Public HTTPS/HTTP API base URL. To use local Ollama or LAN hosts, set DISCOPANEL_AI_ALLOW_PRIVATE_ENDPOINTS=true on the server.'}
					modified={baseUrl.trim() !== config.baseUrl}
				>
					{#if canEdit}
						<Input
							id="ai-base-url-input"
							type="url"
							class="h-9 font-mono text-xs"
							bind:value={baseUrl}
							placeholder={DEFAULT_BASE_URLS[provider] ?? 'https://api.openai.com/v1'}
							disabled={saving}
						/>
					{:else}
						<p class="font-mono text-xs break-all sm:text-right">{baseUrl}</p>
					{/if}
				</SettingRow>

				<SettingRow
					id="ai-api-key"
					controlId="ai-api-key-input"
					label="API key"
					description={keyManagedByEnv
						? 'Managed via server config/environment (DISCOPANEL_AI_API_KEY) and kept out of SQLite'
						: 'Stored server-side and never sent to browsers; optional for local Ollama'}
					modified={!keyManagedByEnv && (apiKeyInput.trim() !== '' || clearApiKey)}
				>
					{#if keyManagedByEnv}
						<div class="flex h-9 items-center gap-2 sm:justify-end">
							<Badge variant="secondary" class="gap-1 font-mono text-xs">
								<Lock class="size-3" />
								Env-managed ({config.apiKeyHint || '****'})
							</Badge>
						</div>
					{:else if canEdit}
						<div class="space-y-1.5">
							<div class="flex items-center gap-2">
								<Input
									id="ai-api-key-input"
									type="password"
									autocomplete="new-password"
									class="h-9 flex-1 font-mono text-xs"
									bind:value={apiKeyInput}
									oninput={() => {
										if (apiKeyInput) clearApiKey = false;
									}}
									placeholder={config.hasApiKey && !clearApiKey
										? `Saved (${config.apiKeyHint || '****'}) — enter new key to replace`
										: 'sk-...'}
									disabled={saving}
								/>
								{#if config.hasApiKey && !clearApiKey}
									<Button
										variant="outline"
										size="icon"
										class="size-9 shrink-0 text-muted-foreground hover:text-destructive"
										title="Clear saved API key"
										onclick={() => {
											clearApiKey = true;
											apiKeyInput = '';
										}}
										disabled={saving}
									>
										<Trash2 class="size-4" />
									</Button>
								{/if}
							</div>
							{#if clearApiKey}
								<p class="text-[11px] text-status-warn">
									API key will be cleared when you save changes.
								</p>
							{/if}
						</div>
					{:else}
						<div class="flex h-9 items-center sm:justify-end">
							<Badge variant="outline" class="font-mono text-xs">
								{config.hasApiKey ? config.apiKeyHint || 'Configured' : 'Not set'}
							</Badge>
						</div>
					{/if}
				</SettingRow>

				<SettingRow
					id="ai-model"
					controlId="ai-model-input"
					label="Model"
					description="Model identifier sent to the provider (or fetch the live list from your endpoint)"
					modified={model.trim() !== config.model}
				>
					{#if canEdit}
						<div class="space-y-2">
							<div class="flex items-center gap-2">
								<Input
									id="ai-model-input"
									type="text"
									class="h-9 flex-1 font-mono text-xs"
									bind:value={model}
									placeholder="gpt-4o-mini"
									disabled={saving}
								/>
								<Button
									variant="outline"
									size="sm"
									class="h-9 shrink-0 gap-1.5 text-xs"
									onclick={fetchModels}
									disabled={fetchingModels || saving}
								>
									{#if fetchingModels}
										<Loader2 class="size-3.5 animate-spin" />
									{:else}
										<RefreshCw class="size-3.5" />
									{/if}
									Fetch models
								</Button>
							</div>

							{#if availableModels.length > 0}
								<Select.Root
									type="single"
									value={model}
									onValueChange={(v) => {
										if (v) model = v;
									}}
								>
									<Select.Trigger class="h-8 w-full font-mono text-xs">
										Pick from {availableModels.length} fetched models…
									</Select.Trigger>
									<Select.Content class="max-h-64">
										{#each availableModels as m (m.id)}
											<Select.Item value={m.id} class="font-mono text-xs">
												{m.displayName && m.displayName !== m.id
													? `${m.displayName} (${m.id})`
													: m.id}
											</Select.Item>
										{/each}
									</Select.Content>
								</Select.Root>
							{/if}
						</div>
					{:else}
						<p class="font-mono text-xs sm:text-right">{model || '--'}</p>
					{/if}
				</SettingRow>

				<SettingRow
					id="ai-max-steps"
					controlId="ai-max-steps-input"
					label="Max tool iterations"
					description="Maximum MCP tool-calling rounds DiscoAI can take per message (1-25)"
					modified={Number(maxSteps) !== config.maxSteps}
				>
					{#if canEdit}
						<div class="flex items-center gap-2 sm:justify-end">
							<Input
								id="ai-max-steps-input"
								type="number"
								min="1"
								max="25"
								class="h-9 w-24"
								bind:value={maxSteps}
								disabled={saving}
							/>
							<span class="text-xs text-muted-foreground">steps</span>
						</div>
					{:else}
						<div class="flex h-9 items-center sm:justify-end">
							<Badge variant="outline">{maxSteps} steps</Badge>
						</div>
					{/if}
				</SettingRow>

				<SettingRow
					id="ai-max-tokens"
					controlId="ai-max-tokens-input"
					label="Max output tokens"
					description="Maximum output tokens per model response (256-131072, default 8192)"
					modified={Number(maxTokens) !== config.maxTokens}
				>
					{#if canEdit}
						<div class="flex items-center gap-2 sm:justify-end">
							<Input
								id="ai-max-tokens-input"
								type="number"
								min="256"
								max="131072"
								step="256"
								class="h-9 w-28"
								bind:value={maxTokens}
								disabled={saving}
							/>
							<span class="text-xs text-muted-foreground">tokens</span>
						</div>
					{:else}
						<div class="flex h-9 items-center sm:justify-end">
							<Badge variant="outline">{maxTokens} tokens</Badge>
						</div>
					{/if}
				</SettingRow>

				<SettingRow
					id="ai-system-prompt"
					controlId="ai-system-prompt-input"
					label="Custom instructions"
					description="Optional extra rules appended to DiscoAI's system prompt for all users"
					modified={systemPrompt.trim() !== config.systemPrompt}
				>
					{#if canEdit}
						<Textarea
							id="ai-system-prompt-input"
							rows={3}
							class="text-xs"
							bind:value={systemPrompt}
							placeholder="e.g. Always reply in German and remind players before restarting production servers."
							disabled={saving}
						/>
					{:else}
						<p class="text-xs whitespace-pre-wrap text-muted-foreground sm:text-right">
							{systemPrompt || 'None'}
						</p>
					{/if}
				</SettingRow>
			</div>

			{#if canEdit}
				<div
					class="flex flex-wrap items-center justify-between gap-2 border-t bg-muted/20 px-4 py-3"
				>
					<div class="flex flex-wrap items-center gap-2">
						<Button
							variant="outline"
							size="sm"
							onclick={testConnection}
							disabled={testing || saving}
						>
							{#if testing}
								<Loader2 class="size-4 animate-spin" />
							{:else}
								<PlugZap class="size-4" />
							{/if}
							Test connection
						</Button>
						{#if testResult}
							<span
								class="inline-flex items-center gap-1.5 text-xs {testResult.ok
									? 'text-status-ok'
									: 'text-status-danger'}"
							>
								{#if testResult.ok}
									<Check class="size-3.5" />
								{:else}
									<X class="size-3.5" />
								{/if}
								<span>{testResult.message}</span>
								{#if testResult.latencyMs > 0}
									<span class="tabular text-muted-foreground">({testResult.latencyMs}ms)</span>
								{/if}
							</span>
						{/if}
					</div>

					{#if hasChanges}
						<div class="flex items-center gap-2">
							<Button variant="outline" size="sm" onclick={discardChanges} disabled={saving}>
								<RotateCcw class="size-4" />
								Discard
							</Button>
							<Button size="sm" onclick={saveSettings} disabled={saving}>
								{#if saving}
									<Loader2 class="size-4 animate-spin" />
								{:else}
									<Save class="size-4" />
								{/if}
								Save changes
							</Button>
						</div>
					{/if}
				</div>
			{/if}
		</section>
	</div>
{/if}
