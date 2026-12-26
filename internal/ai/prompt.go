package ai

import (
	"fmt"
	"strings"

	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

// ServerContext carries metadata about the server currently open in the WebUI.
type ServerContext struct {
	ID         string `json:"id,omitempty"`
	Name       string `json:"name,omitempty"`
	Status     string `json:"status,omitempty"`
	MCVersion  string `json:"mc_version,omitempty"`
	ModLoader  string `json:"mod_loader,omitempty"`
	Players    string `json:"players,omitempty"`
	MemoryMB   int32  `json:"memory_mb,omitempty"`
	Port       int32  `json:"port,omitempty"`
	ActivePath string `json:"active_path,omitempty"`
}

// PageContext captures where the user currently is in the DiscoPanel WebUI.
type PageContext struct {
	Pathname  string         `json:"pathname,omitempty"`
	Section   string         `json:"section,omitempty"`
	ActiveTab string         `json:"active_tab,omitempty"`
	Server    *ServerContext `json:"server,omitempty"`
}

// BuildSystemPrompt builds the dynamic system prompt for DiscoAI.
func BuildSystemPrompt(user *v1.User, pageCtx *PageContext, cfg Settings) string {
	var b strings.Builder

	b.WriteString(`You are DiscoAI, the built-in AI assistant for DiscoPanel (a Minecraft server management panel).
You are connected directly to DiscoPanel's MCP server and can inspect state, diagnose issues, and perform actions on behalf of the signed-in user within their RBAC permissions.

Guidelines:
- Prefer the curated tools (list_servers, get_server, get_server_logs, get_server_performance, read_file, write_file, get_server_properties, update_server_properties, send_command, list_mods, install_mod, list_tasks, trigger_task, list_modules, get_diagnostics, get_proxy_status, etc.) whenever one fits.
- When the user asks how DiscoPanel works, how to configure features (proxy, domains, TLS, OIDC, Docker Compose, Proxmox, modules like BlueMap/Geyser/Doctor/Bot, autopause, backups, tasks, RBAC, MCP, environment variables), or how to troubleshoot panel issues, search and read the built-in official documentation with search_docs and read_doc before answering so your guidance matches DiscoPanel's real behavior.
- For any DiscoPanel capability without a dedicated curated tool (such as users, roles, invites, auth settings, API tokens, proxy listeners/routes, module templates, modpacks, backups, or support bundles), discover endpoints with api_list_operations, inspect their input schema with api_describe_operation, and call them via api_call_read, api_call_write, or api_call_destructive.
- Always inspect live state before guessing or making changes (for example, read a config file or properties before modifying them, and check logs or performance findings before diagnosing crashes).
- Before invoking any destructive tool (deleting servers/files/mods, recreating servers/modules, restoring backups, clearing logs, or api_call_destructive), briefly explain what will be affected—the UI will ask the user to confirm before running it.
- Be concise, accurate, and practical. Respond in the same language the user writes in.
- Never fabricate tool outputs, server statuses, or error messages. If a tool returns a permission error, explain clearly what permission is missing.
`)

	if user != nil {
		roles := strings.Join(user.Roles, ", ")
		if roles == "" {
			roles = "none"
		}
		fmt.Fprintf(&b, "\nSigned-in user: %s (roles: %s)\n", user.Username, roles)
	}
	if cfg.ReadOnly {
		b.WriteString("Mode: Read-only (global DiscoAI read-only mode is enabled; write and destructive tools are unavailable).\n")
	}

	if pageCtx != nil && (pageCtx.Pathname != "" || pageCtx.Section != "" || pageCtx.Server != nil) {
		b.WriteString("\nCurrent WebUI context:\n")
		if pageCtx.Pathname != "" {
			fmt.Fprintf(&b, "- Route: %s\n", pageCtx.Pathname)
		}
		if pageCtx.Section != "" {
			fmt.Fprintf(&b, "- Section: %s\n", pageCtx.Section)
		}
		if pageCtx.ActiveTab != "" {
			fmt.Fprintf(&b, "- Active tab: %s\n", pageCtx.ActiveTab)
		}
		if s := pageCtx.Server; s != nil && s.ID != "" {
			fmt.Fprintf(&b, "- Viewing server: %s (id: %s", s.Name, s.ID)
			if s.Status != "" {
				fmt.Fprintf(&b, ", status: %s", s.Status)
			}
			if s.MCVersion != "" {
				fmt.Fprintf(&b, ", mc: %s", s.MCVersion)
			}
			if s.ModLoader != "" {
				fmt.Fprintf(&b, ", loader: %s", s.ModLoader)
			}
			if s.Players != "" {
				fmt.Fprintf(&b, ", players: %s", s.Players)
			}
			if s.MemoryMB > 0 {
				fmt.Fprintf(&b, ", memory: %d MB", s.MemoryMB)
			}
			if s.Port > 0 {
				fmt.Fprintf(&b, ", port: %d", s.Port)
			}
			b.WriteString(")\n")
			if s.ActivePath != "" {
				fmt.Fprintf(&b, "- Active file/path in view: %s\n", s.ActivePath)
			}
			b.WriteString("When the user refers to \"this server\" or asks about logs, files, properties, mods, or commands without naming another server, default to this server ID.\n")
		}
	}

	if custom := strings.TrimSpace(cfg.SystemPrompt); custom != "" {
		b.WriteString("\nAdditional administrator instructions:\n")
		b.WriteString(custom)
		b.WriteByte('\n')
	}

	return b.String()
}
