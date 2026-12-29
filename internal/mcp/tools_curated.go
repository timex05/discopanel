package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/discohaus/discopanel/internal/rbac"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/proto/discopanel/v1/discopanelv1connect"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultLogTail   = 100
	maxLogTail       = 2000
	defaultReadLines = 500
	maxReadTextBytes = 256 << 10
)

func boolPtr(v bool) *bool { return &v }

func readAnnotations(title string, openWorld bool) *sdkmcp.ToolAnnotations {
	return &sdkmcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(openWorld),
	}
}

func writeAnnotations(title string, idempotent, openWorld bool) *sdkmcp.ToolAnnotations {
	return &sdkmcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  idempotent,
		OpenWorldHint:   boolPtr(openWorld),
	}
}

func destructiveAnnotations(title string, idempotent bool) *sdkmcp.ToolAnnotations {
	return &sdkmcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(true),
		IdempotentHint:  idempotent,
		OpenWorldHint:   boolPtr(false),
	}
}

func registerCuratedTools(server *sdkmcp.Server, catalog *Catalog, invoker Invoker, enforcer *rbac.Enforcer, user *v1.User, caps CapabilitySet) {
	readOnly := !caps.Write && !caps.Execute
	allow := func(proc string, tier SafetyTier) bool {
		op, ok := catalog.Resolve(proc)
		if !ok {
			return false
		}
		if !caps.Allows(op.Capability) {
			return false
		}
		if readOnly && tier != TierRead {
			return false
		}
		return catalog.CanCallProcedure(enforcer, user, proc)
	}

	// --- Servers ---

	if allow(discopanelv1connect.ServerServiceListServersProcedure, TierRead) {
		type input struct {
			FullStats bool `json:"full_stats,omitempty" jsonschema:"Refresh live container status and resource stats for each server"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "list_servers",
			Description: "List all Minecraft servers visible to the authenticated user, optionally including live CPU/memory/player stats.",
			Annotations: readAnnotations("List Servers", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceListServersProcedure, map[string]any{
				"fullStats": in.FullStats,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ServerServiceGetServerProcedure, TierRead) {
		type input struct {
			ID string `json:"id" jsonschema:"Server ID"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "get_server",
			Description: "Get full details for a single Minecraft server by ID.",
			Annotations: readAnnotations("Get Server", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceGetServerProcedure, map[string]any{"id": in.ID})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ServerServiceCreateServerProcedure, TierWrite) {
		type input struct {
			Name             string   `json:"name" jsonschema:"Display name for the new server"`
			Description      string   `json:"description,omitempty" jsonschema:"Optional server description"`
			ModLoader        string   `json:"mod_loader" jsonschema:"Mod loader enum name (e.g. MOD_LOADER_VANILLA, MOD_LOADER_PAPER, MOD_LOADER_FABRIC, MOD_LOADER_NEOFORGE, MOD_LOADER_FORGE)"`
			MCVersion        string   `json:"mc_version" jsonschema:"Minecraft version (e.g. 1.21.4)"`
			Port             int32    `json:"port,omitempty" jsonschema:"Server port (omit or 0 to auto-assign when proxied)"`
			MaxPlayers       int32    `json:"max_players,omitempty" jsonschema:"Maximum concurrent players"`
			Memory           int32    `json:"memory,omitempty" jsonschema:"Container memory limit in MB"`
			DockerImage      string   `json:"docker_image,omitempty" jsonschema:"Optional runtime image tag"`
			AutoStart        bool     `json:"auto_start,omitempty" jsonschema:"Start server automatically when DiscoPanel starts"`
			StartImmediately bool     `json:"start_immediately,omitempty" jsonschema:"Start container right after creation"`
			ModpackID        string   `json:"modpack_id,omitempty" jsonschema:"Optional indexed modpack ID"`
			ModpackVersionID string   `json:"modpack_version_id,omitempty" jsonschema:"Optional modpack version ID"`
			ProxyHostnames   []string `json:"proxy_hostnames,omitempty" jsonschema:"Optional Minecraft proxy hostnames"`
			ProxyListenerID  string   `json:"proxy_listener_id,omitempty" jsonschema:"Optional proxy listener ID"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "create_server",
			Description: "Create a new Minecraft server instance.",
			Annotations: writeAnnotations("Create Server", false, false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			req := map[string]any{
				"name":             in.Name,
				"description":      in.Description,
				"modLoader":        in.ModLoader,
				"mcVersion":        in.MCVersion,
				"port":             in.Port,
				"maxPlayers":       in.MaxPlayers,
				"memory":           in.Memory,
				"dockerImage":      in.DockerImage,
				"autoStart":        in.AutoStart,
				"startImmediately": in.StartImmediately,
				"modpackId":        in.ModpackID,
				"modpackVersionId": in.ModpackVersionID,
				"proxyHostnames":   in.ProxyHostnames,
				"proxyListenerId":  in.ProxyListenerID,
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceCreateServerProcedure, req)
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ServerServiceUpdateServerProcedure, TierWrite) {
		type input struct {
			ID          string `json:"id" jsonschema:"Server ID to update"`
			Name        string `json:"name,omitempty" jsonschema:"New server name"`
			Description string `json:"description,omitempty" jsonschema:"New server description"`
			Port        *int32 `json:"port,omitempty" jsonschema:"Updated server port"`
			MaxPlayers  int32  `json:"max_players,omitempty" jsonschema:"Updated max players"`
			Memory      int32  `json:"memory,omitempty" jsonschema:"Updated container memory limit in MB"`
			ModLoader   string `json:"mod_loader,omitempty" jsonschema:"Updated mod loader enum name"`
			MCVersion   string `json:"mc_version,omitempty" jsonschema:"Updated Minecraft version"`
			DockerImage string `json:"docker_image,omitempty" jsonschema:"Updated runtime Docker image tag"`
			AutoStart   *bool  `json:"auto_start,omitempty" jsonschema:"Updated auto-start setting"`
			Detached    *bool  `json:"detached,omitempty" jsonschema:"Updated detached lifecycle setting"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "update_server",
			Description: "Update configuration fields of an existing Minecraft server.",
			Annotations: writeAnnotations("Update Server", true, false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			req := map[string]any{"id": in.ID}
			if in.Name != "" {
				req["name"] = in.Name
			}
			if in.Description != "" {
				req["description"] = in.Description
			}
			if in.Port != nil {
				req["port"] = *in.Port
			}
			if in.MaxPlayers != 0 {
				req["maxPlayers"] = in.MaxPlayers
			}
			if in.Memory != 0 {
				req["memory"] = in.Memory
			}
			if in.ModLoader != "" {
				req["modLoader"] = in.ModLoader
			}
			if in.MCVersion != "" {
				req["mcVersion"] = in.MCVersion
			}
			if in.DockerImage != "" {
				req["dockerImage"] = in.DockerImage
			}
			if in.AutoStart != nil {
				req["autoStart"] = *in.AutoStart
			}
			if in.Detached != nil {
				req["detached"] = *in.Detached
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceUpdateServerProcedure, req)
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ServerServiceDeleteServerProcedure, TierDestructive) {
		type input struct {
			ID string `json:"id" jsonschema:"Server ID to permanently delete along with its container and data"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "delete_server",
			Description: "Permanently delete a Minecraft server, its container, and its data directory.",
			Annotations: destructiveAnnotations("Delete Server", true),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceDeleteServerProcedure, map[string]any{"id": in.ID})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ServerServiceStartServerProcedure, TierWrite) {
		type input struct {
			ID string `json:"id" jsonschema:"Server ID to start"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "start_server",
			Description: "Start a stopped Minecraft server container.",
			Annotations: writeAnnotations("Start Server", true, false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceStartServerProcedure, map[string]any{"id": in.ID})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ServerServiceStopServerProcedure, TierWrite) {
		type input struct {
			ID string `json:"id" jsonschema:"Server ID to stop"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "stop_server",
			Description: "Gracefully stop a running Minecraft server container.",
			Annotations: writeAnnotations("Stop Server", true, false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceStopServerProcedure, map[string]any{"id": in.ID})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ServerServiceRestartServerProcedure, TierWrite) {
		type input struct {
			ID string `json:"id" jsonschema:"Server ID to restart"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "restart_server",
			Description: "Restart a Minecraft server container.",
			Annotations: writeAnnotations("Restart Server", false, false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceRestartServerProcedure, map[string]any{"id": in.ID})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ServerServiceRecreateServerProcedure, TierDestructive) {
		type input struct {
			ID string `json:"id" jsonschema:"Server ID whose container should be destroyed and recreated"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "recreate_server",
			Description: "Destroy and recreate a server's Docker container from scratch while preserving its mounted data volume.",
			Annotations: destructiveAnnotations("Recreate Server", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceRecreateServerProcedure, map[string]any{"id": in.ID})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ServerServiceGetServerLogsProcedure, TierRead) {
		type input struct {
			ID   string `json:"id" jsonschema:"Server ID"`
			Tail int32  `json:"tail,omitempty" jsonschema:"Number of recent log lines to return (default 100, max 2000)"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "get_server_logs",
			Description: "Fetch recent console and container log lines for a Minecraft server.",
			Annotations: readAnnotations("Get Server Logs", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			tail := clampTail(in.Tail)
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceGetServerLogsProcedure, map[string]any{
				"id":   in.ID,
				"tail": tail,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ServerServiceSendCommandProcedure, TierWrite) {
		type input struct {
			ID      string `json:"id" jsonschema:"Server ID"`
			Command string `json:"command" jsonschema:"Minecraft console command to execute (without leading slash unless required)"`
			Silent  *bool  `json:"silent,omitempty" jsonschema:"Suppress command echo in console log when true"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "send_command",
			Description: "Execute a console command on a running Minecraft server via RCON or the runtime agent.",
			Annotations: writeAnnotations("Send Server Command", false, false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			req := map[string]any{"id": in.ID, "command": in.Command}
			if in.Silent != nil {
				req["silent"] = *in.Silent
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceSendCommandProcedure, req)
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ServerServiceSendChatProcedure, TierWrite) {
		type input struct {
			ID      string `json:"id" jsonschema:"Server ID"`
			Sender  string `json:"sender" jsonschema:"Display name shown before the chat message"`
			Message string `json:"message" jsonschema:"Chat message text to broadcast in game"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "send_chat",
			Description: "Broadcast a chat message in game on a running Minecraft server.",
			Annotations: writeAnnotations("Send In-Game Chat", false, false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceSendChatProcedure, map[string]any{
				"id":      in.ID,
				"sender":  in.Sender,
				"message": in.Message,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ServerServiceGetServerPerformanceReportProcedure, TierRead) {
		type input struct {
			ID string `json:"id" jsonschema:"Server ID"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "get_server_performance",
			Description: "Get autopilot performance findings, crash diagnostics, and agent connection state for a server.",
			Annotations: readAnnotations("Get Server Performance Report", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceGetServerPerformanceReportProcedure, map[string]any{"id": in.ID})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ServerServiceListBackupsProcedure, TierRead) {
		type input struct {
			ID string `json:"id" jsonschema:"Server ID"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "list_backups",
			Description: "List archived world backups for a Minecraft server, newest first.",
			Annotations: readAnnotations("List Server Backups", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceListBackupsProcedure, map[string]any{"id": in.ID})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ServerServiceRestoreBackupProcedure, TierDestructive) {
		type input struct {
			ID       string `json:"id" jsonschema:"Server ID (must be stopped before restoring)"`
			FileName string `json:"file_name" jsonschema:"Backup archive file name from list_backups"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "restore_backup",
			Description: "Restore a world backup archive onto a stopped Minecraft server, replacing the current world data.",
			Annotations: destructiveAnnotations("Restore World Backup", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceRestoreBackupProcedure, map[string]any{
				"id":       in.ID,
				"fileName": in.FileName,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	// --- Files ---

	if allow(discopanelv1connect.FileServiceListFilesProcedure, TierRead) {
		type input struct {
			ServerID string `json:"server_id" jsonschema:"Server ID"`
			Path     string `json:"path,omitempty" jsonschema:"Relative path inside the server data directory (default root)"`
			Tree     bool   `json:"tree,omitempty" jsonschema:"Return recursive directory tree when true"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "list_files",
			Description: "List files and directories inside a Minecraft server's data directory.",
			Annotations: readAnnotations("List Server Files", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.FileServiceListFilesProcedure, map[string]any{
				"serverId": in.ServerID,
				"path":     in.Path,
				"tree":     in.Tree,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.FileServiceGetFileProcedure, TierRead) {
		type input struct {
			ServerID   string `json:"server_id" jsonschema:"Server ID"`
			Path       string `json:"path" jsonschema:"Relative file path inside the server data directory"`
			OffsetLine int    `json:"offset_line,omitempty" jsonschema:"1-based starting line number (default 1)"`
			MaxLines   int    `json:"max_lines,omitempty" jsonschema:"Maximum number of lines to return (default 500)"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "read_file",
			Description: "Read a UTF-8 text file from a server's data directory with line slicing and binary file detection.",
			Annotations: readAnnotations("Read Server File", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.FileServiceGetFileProcedure, map[string]any{
				"serverId": in.ServerID,
				"path":     in.Path,
			})
			if err != nil {
				return nil, nil, err
			}
			var resp struct {
				Content  string `json:"content"`
				MimeType string `json:"mimeType"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				return nil, nil, fmt.Errorf("failed to decode GetFile response: %w", err)
			}
			decoded, err := base64.StdEncoding.DecodeString(resp.Content)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to decode file bytes: %w", err)
			}
			if isBinaryContent(decoded) {
				return jsonToolResult(map[string]any{
					"path":      in.Path,
					"mime_type": resp.MimeType,
					"size":      len(decoded),
					"binary":    true,
					"message":   "File contains binary data and cannot be displayed as UTF-8 text.",
				})
			}

			lines := strings.Split(string(decoded), "\n")
			start := in.OffsetLine
			if start < 1 {
				start = 1
			}
			maxLines := in.MaxLines
			if maxLines <= 0 {
				maxLines = defaultReadLines
			}
			startIdx := start - 1
			if startIdx > len(lines) {
				startIdx = len(lines)
			}
			endIdx := startIdx + maxLines
			if endIdx > len(lines) {
				endIdx = len(lines)
			}

			chunk := strings.Join(lines[startIdx:endIdx], "\n")
			truncated := endIdx < len(lines)
			if len(chunk) > maxReadTextBytes {
				chunk = chunk[:maxReadTextBytes]
				truncated = true
			}

			return jsonToolResult(map[string]any{
				"path":        in.Path,
				"mime_type":   resp.MimeType,
				"size":        len(decoded),
				"binary":      false,
				"total_lines": len(lines),
				"start_line":  startIdx + 1,
				"end_line":    endIdx,
				"truncated":   truncated,
				"content":     chunk,
			})
		})
	}

	if allow(discopanelv1connect.FileServiceUpdateFileProcedure, TierWrite) {
		type input struct {
			ServerID string `json:"server_id" jsonschema:"Server ID"`
			Path     string `json:"path" jsonschema:"Relative file path inside the server data directory"`
			Content  string `json:"content" jsonschema:"Full UTF-8 text content to write to the file"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "write_file",
			Description: "Create or overwrite a UTF-8 text file inside a server's data directory.",
			Annotations: writeAnnotations("Write Server File", true, false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.FileServiceUpdateFileProcedure, map[string]any{
				"serverId": in.ServerID,
				"path":     in.Path,
				"content":  base64.StdEncoding.EncodeToString([]byte(in.Content)),
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.FileServiceDeleteFileProcedure, TierDestructive) {
		type input struct {
			ServerID string   `json:"server_id" jsonschema:"Server ID"`
			Path     string   `json:"path,omitempty" jsonschema:"Single relative file or directory path to delete"`
			Paths    []string `json:"paths,omitempty" jsonschema:"Multiple relative paths to delete in one call"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "delete_file",
			Description: "Permanently delete one or more files or directories inside a server's data directory.",
			Annotations: destructiveAnnotations("Delete Server File", true),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.FileServiceDeleteFileProcedure, map[string]any{
				"serverId": in.ServerID,
				"path":     in.Path,
				"paths":    in.Paths,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.FileServiceRenameFileProcedure, TierWrite) {
		type input struct {
			ServerID string `json:"server_id" jsonschema:"Server ID"`
			Path     string `json:"path" jsonschema:"Current relative path of the file or directory"`
			NewName  string `json:"new_name" jsonschema:"New file or directory name (within the same parent directory)"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "rename_file",
			Description: "Rename a file or directory inside a server's data directory.",
			Annotations: writeAnnotations("Rename Server File", false, false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.FileServiceRenameFileProcedure, map[string]any{
				"serverId": in.ServerID,
				"path":     in.Path,
				"newName":  in.NewName,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.FileServiceCreateFolderProcedure, TierWrite) {
		type input struct {
			ServerID string `json:"server_id" jsonschema:"Server ID"`
			Path     string `json:"path" jsonschema:"Relative directory path to create"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "create_folder",
			Description: "Create a new directory inside a server's data directory.",
			Annotations: writeAnnotations("Create Server Folder", true, false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.FileServiceCreateFolderProcedure, map[string]any{
				"serverId": in.ServerID,
				"path":     in.Path,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	// --- Properties ---

	if allow(discopanelv1connect.PropertiesServiceGetServerPropertiesProcedure, TierRead) {
		type input struct {
			ServerID string `json:"server_id" jsonschema:"Server ID"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "get_server_properties",
			Description: "Fetch categorized server.properties and JVM/runtime configuration for a server.",
			Annotations: readAnnotations("Get Server Properties", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.PropertiesServiceGetServerPropertiesProcedure, map[string]any{
				"serverId": in.ServerID,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.PropertiesServiceUpdateServerPropertiesProcedure, TierWrite) {
		type input struct {
			ServerID string            `json:"server_id" jsonschema:"Server ID"`
			Updates  map[string]string `json:"updates" jsonschema:"Map of property keys (from get_server_properties) to string values"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "update_server_properties",
			Description: "Update server.properties and JVM/runtime settings for a server.",
			Annotations: writeAnnotations("Update Server Properties", true, false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.PropertiesServiceUpdateServerPropertiesProcedure, map[string]any{
				"serverId": in.ServerID,
				"updates":  in.Updates,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	// --- Mods & Modpacks ---

	if allow(discopanelv1connect.ModServiceListModsProcedure, TierRead) {
		type input struct {
			ServerID string `json:"server_id" jsonschema:"Server ID"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "list_mods",
			Description: "List installed mods or plugins for a Minecraft server.",
			Annotations: readAnnotations("List Server Mods", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ModServiceListModsProcedure, map[string]any{
				"serverId": in.ServerID,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ModServiceInstallModProcedure, TierWrite) {
		type input struct {
			ServerID     string `json:"server_id" jsonschema:"Server ID"`
			ModID        string `json:"mod_id" jsonschema:"Declared mod ID to install through configured indexers"`
			VersionRange string `json:"version_range,omitempty" jsonschema:"Optional loader version range constraint"`
			Dialect      string `json:"dialect,omitempty" jsonschema:"Optional metadata dialect for the version range"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "install_mod",
			Description: "Download and install a mod or plugin by mod ID onto a server through configured indexers.",
			Annotations: writeAnnotations("Install Server Mod", false, true),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ModServiceInstallModProcedure, map[string]any{
				"serverId":     in.ServerID,
				"modId":        in.ModID,
				"versionRange": in.VersionRange,
				"dialect":      in.Dialect,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ModServiceDeleteModProcedure, TierDestructive) {
		type input struct {
			ServerID string `json:"server_id" jsonschema:"Server ID"`
			ModID    string `json:"mod_id" jsonschema:"Installed mod record ID to delete"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "delete_mod",
			Description: "Delete an installed mod jar and record from a server.",
			Annotations: destructiveAnnotations("Delete Server Mod", true),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ModServiceDeleteModProcedure, map[string]any{
				"serverId": in.ServerID,
				"modId":    in.ModID,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ModpackServiceSearchModpacksProcedure, TierRead) {
		type input struct {
			Query       string `json:"query,omitempty" jsonschema:"Search text"`
			GameVersion string `json:"game_version,omitempty" jsonschema:"Filter by Minecraft version (e.g. 1.21.1)"`
			ModLoader   string `json:"mod_loader,omitempty" jsonschema:"Filter by mod loader (e.g. fabric, neoforge, forge)"`
			Indexer     string `json:"indexer,omitempty" jsonschema:"Filter by indexer (e.g. modrinth, curseforge)"`
			Page        int32  `json:"page,omitempty" jsonschema:"Page number (1-based)"`
			PageSize    int32  `json:"page_size,omitempty" jsonschema:"Results per page"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "search_modpacks",
			Description: "Search indexed Minecraft modpacks across configured sources (Modrinth, CurseForge, uploaded packs).",
			Annotations: readAnnotations("Search Modpacks", true),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ModpackServiceSearchModpacksProcedure, map[string]any{
				"query":       in.Query,
				"gameVersion": in.GameVersion,
				"modLoader":   in.ModLoader,
				"indexer":     in.Indexer,
				"page":        in.Page,
				"pageSize":    in.PageSize,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	// --- Tasks & Modules ---

	if allow(discopanelv1connect.TaskServiceListTasksProcedure, TierRead) {
		type input struct {
			ServerID string `json:"server_id" jsonschema:"Server ID"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "list_tasks",
			Description: "List scheduled tasks (backups, commands, scripts, webhooks) for a server.",
			Annotations: readAnnotations("List Scheduled Tasks", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.TaskServiceListTasksProcedure, map[string]any{
				"serverId": in.ServerID,
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.TaskServiceTriggerTaskProcedure, TierWrite) {
		type input struct {
			ID string `json:"id" jsonschema:"Scheduled task ID to run immediately"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "trigger_task",
			Description: "Manually trigger an immediate execution of a scheduled task.",
			Annotations: writeAnnotations("Trigger Scheduled Task", false, false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			if readOnly {
				return nil, nil, fmt.Errorf("MCP server is in read-only mode")
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.TaskServiceTriggerTaskProcedure, map[string]any{"id": in.ID})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ModuleServiceListModulesProcedure, TierRead) {
		type input struct {
			ServerID   string `json:"server_id,omitempty" jsonschema:"Optional parent server ID filter"`
			TemplateID string `json:"template_id,omitempty" jsonschema:"Optional module template ID filter"`
			FullStats  bool   `json:"full_stats,omitempty" jsonschema:"Include live Docker status and stats"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "list_modules",
			Description: "List DiscoModules attached to servers or running globally.",
			Annotations: readAnnotations("List Modules", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			req := map[string]any{}
			if in.ServerID != "" {
				req["serverId"] = in.ServerID
			}
			if in.TemplateID != "" {
				req["templateId"] = in.TemplateID
			}
			if in.FullStats {
				req["fullStats"] = true
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ModuleServiceListModulesProcedure, req)
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ModuleServiceGetModuleLogsProcedure, TierRead) {
		type input struct {
			ID   string `json:"id" jsonschema:"Module ID"`
			Tail int32  `json:"tail,omitempty" jsonschema:"Number of recent log lines to return (default 100, max 2000)"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "get_module_logs",
			Description: "Fetch recent container log lines for a DiscoModule.",
			Annotations: readAnnotations("Get Module Logs", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ModuleServiceGetModuleLogsProcedure, map[string]any{
				"id":   in.ID,
				"tail": clampTail(in.Tail),
			})
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	// --- Diagnostics & Proxy ---

	if allow(discopanelv1connect.SupportServiceGetDiagnosticsProcedure, TierRead) {
		type input struct{}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "get_diagnostics",
			Description: "Get the latest DiscoPanel system diagnostics report (Docker, storage, auth, network, proxy, upstream checks).",
			Annotations: readAnnotations("Get Diagnostics Report", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, _ input) (*sdkmcp.CallToolResult, any, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.SupportServiceGetDiagnosticsProcedure, nil)
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}

	if allow(discopanelv1connect.ProxyServiceGetProxyStatusProcedure, TierRead) {
		type input struct{}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "get_proxy_status",
			Description: "Get DiscoPanel Minecraft proxy status, listeners, and active routing summary.",
			Annotations: readAnnotations("Get Proxy Status", false),
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, _ input) (*sdkmcp.CallToolResult, any, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ProxyServiceGetProxyStatusProcedure, nil)
			if err != nil {
				return nil, nil, err
			}
			return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
		})
	}
}

func clampTail(tail int32) int32 {
	if tail <= 0 {
		return defaultLogTail
	}
	if tail > maxLogTail {
		return maxLogTail
	}
	return tail
}

func isBinaryContent(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	sample := b
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	return !utf8.Valid(b)
}
