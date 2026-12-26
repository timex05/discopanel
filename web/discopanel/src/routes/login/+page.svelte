<script lang="ts">
	import { messages } from '$lib/i18n';
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { create } from '@bufbuild/protobuf';
	import { authStore } from '$lib/stores/auth';
	import { rpcClient, rpcErrorMessage, silentCallOptions } from '$lib/api/rpc-client';
	import { ValidateInviteRequestSchema } from '$lib/proto/discopanel/v1/auth_pb';
	import { Button } from '$lib/components/ui/button';
	import { Input } from '$lib/components/ui/input';
	import { Label } from '$lib/components/ui/label';
	import { Card, CardContent } from '$lib/components/ui/card';
	import { Alert, AlertDescription } from '$lib/components/ui/alert';
	import { Tabs, TabsContent, TabsList, TabsTrigger } from '$lib/components/ui/tabs';
	import { DiscoLogo } from '$lib/components/app';
	import { notify } from '$lib/stores/activity.svelte';
	import { Loader2, AlertCircle, TicketCheck, KeyRound } from '@lucide/svelte';

	let mode = $state<'login' | 'register'>('login');
	let username = $state('');
	let email = $state('');
	let password = $state('');
	let confirmPassword = $state('');
	let loading = $state(false);
	let error = $state('');
	let authStatus = $state({
		enabled: false,
		open: false,
		firstUserSetup: false,
		allowRegistration: false
	});
	let oidcEnabled = $state(false);
	let localAuthEnabled = $state(true);

	let showRecovery = $state(false);
	let recoveryKey = $state('');

	// Blocks the form while an SSO callback validates
	let validatingSso = $state(false);

	let inviteCode = $state('');
	let inviteValid = $state(false);
	let inviteRequiresPin = $state(false);
	let inviteDescription = $state('');
	let invitePin = $state('');

	const ssoErrorMessages: Record<string, string> = {
		provider_unavailable: messages.theIdentityProviderCouldNotBeReachedTry,
		access_denied: messages.yourAccountClaimsAreTooRestrictiveAndMissing,
		no_mapped_roles: messages.noneOfYourGroupsMapToADiscoPanel,
		membership_check_failed: messages.theMembershipCheckAgainstTheIdentityProviderFailed
	};

	onMount(() => {
		// Handle OIDC callback token from the URL fragment
		const urlParams = new URLSearchParams(window.location.search);
		const token = new URLSearchParams(window.location.hash.slice(1)).get('token');
		if (token) {
			validatingSso = true;
			authStore.setToken(token);
			window.history.replaceState({}, '', resolve('/login'));
			authStore
				.validateSession()
				.then(async (valid) => {
					if (valid) {
						goto(resolve('/'));
						return;
					}
					error = messages.sessionValidationFailedPleaseTryAgain;
					await loadAuthStatus(null);
					validatingSso = false;
				})
				.catch(async () => {
					error = messages.sessionValidationFailedPleaseTryAgain;
					await loadAuthStatus(null);
					validatingSso = false;
				});
			return;
		}

		const invite = urlParams.get('invite');

		const ssoError = urlParams.get('error');
		if (ssoError) {
			error = ssoErrorMessages[ssoError] ?? messages.signInWithSSOFailed(ssoError);
			window.history.replaceState({}, '', resolve('/login'));
		}

		if ($authStore.isAuthenticated) {
			goto(resolve('/'));
			return;
		}

		loadAuthStatus(invite);
	});

	async function loadAuthStatus(invite: string | null) {
		try {
			const status = await authStore.checkAuthStatus();
			authStatus = status;
			oidcEnabled = $authStore.oidcEnabled;
			localAuthEnabled = $authStore.localAuthEnabled;

			if (!status.enabled && !status.firstUserSetup) {
				if (status.open) {
					goto(resolve('/'));
					return;
				}
				error = messages.theServerReportsNoSignInMethodYet;
				return;
			}

			if (status.firstUserSetup) {
				mode = 'register';
				return;
			}

			if (invite) {
				try {
					const resp = await rpcClient.auth.validateInvite(
						create(ValidateInviteRequestSchema, { code: invite }),
						silentCallOptions
					);
					if (resp.valid) {
						inviteCode = invite;
						inviteValid = true;
						inviteRequiresPin = resp.requiresPin;
						inviteDescription = resp.description;
						mode = 'register';
					}
				} catch {
					// Invalid invite falls back to normal login
				}
				window.history.replaceState({}, '', resolve('/login'));
			}
		} catch (err) {
			console.error('Failed to load auth status:', err);
			error = messages.couldNotReachTheServerRefreshToTry(
				rpcErrorMessage(err, messages.unknownFailure)
			);
		}
	}

	async function handleLogin() {
		error = '';
		loading = true;

		try {
			await authStore.login(username, password);
			notify.success(messages.loggedInSuccessfully);
			setTimeout(() => {
				goto(resolve('/'));
			}, 100);
		} catch (err: unknown) {
			error = err instanceof Error ? err.message : messages.loginFailed;
			loading = false;
		}
	}

	async function handleRegister() {
		error = '';

		if (password !== confirmPassword) {
			error = messages.passwordsDoNotMatch;
			return;
		}

		if (password.length < 8) {
			error = messages.passwordMustBeAtLeast8Characters;
			return;
		}

		loading = true;

		try {
			await authStore.register(
				username,
				email,
				password,
				inviteValid ? inviteCode : undefined,
				inviteValid && inviteRequiresPin ? invitePin : undefined
			);
			notify.success(
				authStatus.firstUserSetup
					? messages.adminAccountCreatedSuccessfully
					: messages.accountCreatedSuccessfully
			);
			setTimeout(() => {
				goto(resolve('/'));
			}, 100);
		} catch (err: unknown) {
			error = err instanceof Error ? err.message : messages.registrationFailed;
			loading = false;
		}
	}

	async function handleOIDCLogin() {
		try {
			const response = await rpcClient.auth.getOIDCLoginURL({});
			if (response.loginUrl) {
				window.location.href = response.loginUrl;
			}
		} catch (err: unknown) {
			error = rpcErrorMessage(err, messages.failedToInitiateSSOLogin);
		}
	}

	async function handleRecovery() {
		error = '';
		loading = true;
		try {
			await authStore.useRecoveryKey(recoveryKey);
			notify.success(messages.panelResetToFirstUserSetup);
			window.location.reload();
		} catch (err: unknown) {
			error = err instanceof Error ? err.message : messages.invalidRecoveryKey;
			loading = false;
		}
	}

	function handleSubmit(e: Event) {
		e.preventDefault();

		if (mode === 'login') {
			handleLogin();
		} else {
			handleRegister();
		}
	}
</script>

<svelte:head>
	<title>{messages.signInDiscoPanel}</title>
</svelte:head>

{#snippet loginForm()}
	<div class="space-y-4">
		{#if localAuthEnabled}
			<form onsubmit={handleSubmit} class="space-y-4">
				<div class="space-y-2">
					<Label for="username">{messages.username}</Label>
					<Input
						id="username"
						type="text"
						bind:value={username}
						required
						disabled={loading}
						placeholder={messages.enterYourUsername}
					/>
				</div>
				<div class="space-y-2">
					<Label for="password">{messages.password}</Label>
					<Input
						id="password"
						type="password"
						bind:value={password}
						required
						disabled={loading}
						placeholder={messages.enterYourPassword}
					/>
				</div>
				<Button type="submit" class="glow-primary w-full" disabled={loading}>
					{#if loading}
						<Loader2 class="size-4 animate-spin" />
						{messages.signingIn}
					{:else}
						{messages.signIn}
					{/if}
				</Button>
			</form>
		{/if}

		{#if oidcEnabled}
			{#if localAuthEnabled}
				<div class="relative my-4">
					<div class="absolute inset-0 flex items-center">
						<span class="w-full border-t"></span>
					</div>
					<div class="relative flex justify-center text-xs uppercase">
						<span class="bg-card px-2 text-muted-foreground">{messages.or}</span>
					</div>
				</div>
			{/if}
			<Button
				type="button"
				variant={localAuthEnabled ? 'outline' : 'default'}
				class="w-full"
				onclick={handleOIDCLogin}
				disabled={loading}
			>
				{messages.signInWithSSO}
			</Button>
		{/if}
	</div>
{/snippet}

{#snippet registerForm()}
	<form onsubmit={handleSubmit} class="space-y-4">
		{#if inviteValid && inviteDescription}
			<Alert>
				<TicketCheck class="size-4" />
				<AlertDescription>{inviteDescription}</AlertDescription>
			</Alert>
		{/if}
		<div class="space-y-2">
			<Label for="reg-username">{messages.username}</Label>
			<Input
				id="reg-username"
				type="text"
				bind:value={username}
				required
				disabled={loading}
				placeholder={messages.chooseAUsername}
			/>
		</div>
		<div class="space-y-2">
			<Label for="reg-email">{messages.emailOptional}</Label>
			<Input
				id="reg-email"
				type="email"
				bind:value={email}
				disabled={loading}
				placeholder={messages.yourEmailCom}
			/>
		</div>
		<div class="space-y-2">
			<Label for="reg-password">{messages.password}</Label>
			<Input
				id="reg-password"
				type="password"
				bind:value={password}
				required
				disabled={loading}
				placeholder={messages.chooseAPassword}
			/>
		</div>
		<div class="space-y-2">
			<Label for="reg-confirm">{messages.confirmPassword}</Label>
			<Input
				id="reg-confirm"
				type="password"
				bind:value={confirmPassword}
				required
				disabled={loading}
				placeholder={messages.confirmYourPassword}
			/>
		</div>
		{#if inviteValid && inviteRequiresPin}
			<div class="space-y-2">
				<Label for="reg-pin">{messages.invitePIN}</Label>
				<Input
					id="reg-pin"
					type="password"
					bind:value={invitePin}
					required
					disabled={loading}
					placeholder={messages.enterInvitePIN}
				/>
			</div>
		{/if}
		<Button type="submit" class="glow-primary w-full" disabled={loading}>
			{#if loading}
				<Loader2 class="size-4 animate-spin" />
				{messages.creatingAccount}
			{:else}
				{messages.createAccount}
			{/if}
		</Button>
	</form>
{/snippet}

<div
	class="relative flex min-h-screen items-center justify-center overflow-hidden bg-background p-4"
>
	<div
		class="pointer-events-none absolute top-1/2 left-1/2 size-[42rem] -translate-x-1/2 -translate-y-1/2 rounded-full opacity-40 blur-3xl"
		style="background: radial-gradient(circle, color-mix(in oklch, var(--primary) 22%, transparent) 0%, transparent 65%)"
	></div>

	<div class="relative w-full max-w-md space-y-6">
		<div class="flex flex-col items-center gap-3">
			<div class="flex items-center gap-3">
				<DiscoLogo class="size-12" spotlight />
				<span class="font-mono text-3xl font-bold tracking-tight"
					>{messages.disco}<span class="text-[#55aa55]">{messages.panel}</span></span
				>
			</div>
			<p class="text-sm text-muted-foreground">
				{#if authStatus.firstUserSetup}
					{messages.welcomeCreateYourAdminAccountToGetStarted}
				{:else}
					{messages.signInToManageYourMinecraftServers}
				{/if}
			</p>
		</div>

		<Card>
			<CardContent>
				{#if error}
					<Alert variant="destructive" class="mb-4">
						<AlertCircle class="size-4" />
						<AlertDescription>{error}</AlertDescription>
					</Alert>
				{/if}

				{#if validatingSso}
					<div class="flex flex-col items-center gap-3 py-10 text-muted-foreground">
						<Loader2 class="size-6 animate-spin" />
						<p class="text-sm">{messages.completingSignIn}</p>
					</div>
				{:else if authStatus.firstUserSetup}
					<form onsubmit={handleSubmit} class="space-y-4">
						<div class="space-y-2">
							<Label for="admin-username">{messages.adminUsername}</Label>
							<Input
								id="admin-username"
								type="text"
								bind:value={username}
								required
								disabled={loading}
								placeholder={messages.chooseAdminUsername}
							/>
						</div>
						<div class="space-y-2">
							<Label for="admin-email">{messages.emailOptional}</Label>
							<Input
								id="admin-email"
								type="email"
								bind:value={email}
								disabled={loading}
								placeholder={messages.adminExampleCom}
							/>
						</div>
						<div class="space-y-2">
							<Label for="admin-password">{messages.password}</Label>
							<Input
								id="admin-password"
								type="password"
								bind:value={password}
								required
								disabled={loading}
								placeholder={messages.chooseAStrongPassword}
							/>
						</div>
						<div class="space-y-2">
							<Label for="admin-confirm">{messages.confirmPassword}</Label>
							<Input
								id="admin-confirm"
								type="password"
								bind:value={confirmPassword}
								required
								disabled={loading}
								placeholder={messages.confirmYourPassword}
							/>
						</div>
						<Alert>
							<AlertCircle class="size-4" />
							<AlertDescription>
								{#if oidcEnabled}
									{messages.aLocalAdminAccountIsRequiredForInitial}
								{:else}
									{messages.thisWillBeTheAdminAccountWithFull}
								{/if}
							</AlertDescription>
						</Alert>
						<Button type="submit" class="glow-primary w-full" disabled={loading}>
							{#if loading}
								<Loader2 class="size-4 animate-spin" />
								{messages.creatingAdminAccount}
							{:else}
								{messages.createAdminAccount}
							{/if}
						</Button>
					</form>
				{:else if (authStatus.allowRegistration || inviteValid) && localAuthEnabled}
					<Tabs bind:value={mode} class="w-full">
						<TabsList class="grid w-full grid-cols-2">
							<TabsTrigger value="login">{messages.logIn}</TabsTrigger>
							<TabsTrigger value="register">{messages.register}</TabsTrigger>
						</TabsList>

						<TabsContent value="login" class="pt-2">
							{@render loginForm()}
						</TabsContent>

						<TabsContent value="register" class="pt-2">
							{@render registerForm()}
						</TabsContent>
					</Tabs>
				{:else}
					{@render loginForm()}
				{/if}

				{#if showRecovery}
					<div class="mt-4 space-y-4">
						<Alert variant="destructive">
							<AlertCircle class="size-4" />
							<AlertDescription>
								{messages.thisWillDeleteAllUsersSessionsAndInvites}
							</AlertDescription>
						</Alert>
						<div class="space-y-2">
							<Label for="recovery-key">{messages.recoveryKey}</Label>
							<Input
								id="recovery-key"
								type="password"
								bind:value={recoveryKey}
								disabled={loading}
								placeholder={messages.pasteYourRecoveryKey}
							/>
						</div>
						<div class="flex gap-2">
							<Button
								variant="outline"
								class="flex-1"
								onclick={() => {
									showRecovery = false;
									error = '';
								}}
								disabled={loading}
							>
								{messages.cancel}
							</Button>
							<Button
								variant="destructive"
								class="flex-1"
								onclick={handleRecovery}
								disabled={loading || !recoveryKey}
							>
								{#if loading}
									<Loader2 class="size-4 animate-spin" />
									{messages.resetting}
								{:else}
									{messages.resetPanel}
								{/if}
							</Button>
						</div>
					</div>
				{:else if !authStatus.firstUserSetup}
					<div class="mt-4 text-center">
						<button
							type="button"
							class="inline-flex items-center gap-1 text-xs text-muted-foreground transition-colors hover:text-foreground"
							onclick={() => (showRecovery = true)}
						>
							<KeyRound class="size-3" />
							{messages.forgotAccessRecovery}
						</button>
					</div>
				{/if}

				{#if $authStore.anonymousAccessEnabled}
					<div class="relative my-4">
						<div class="absolute inset-0 flex items-center">
							<span class="w-full border-t"></span>
						</div>
						<div class="relative flex justify-center text-xs uppercase">
							<span class="bg-card px-2 text-muted-foreground">{messages.or}</span>
						</div>
					</div>
					<Button variant="ghost" class="w-full" onclick={() => goto(resolve('/'))}>
						{messages.continueAsGuest}
					</Button>
				{/if}
			</CardContent>
		</Card>
	</div>
</div>
