package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/discohaus/discopanel/internal/rbac"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type listOperationsInput struct {
	Service string `json:"service,omitempty" jsonschema:"Optional service filter (e.g. UserService, RoleService, ProxyService, AuthService, TaskService)"`
	Query   string `json:"query,omitempty" jsonschema:"Optional case-insensitive substring filter matching operation name, summary, or permission"`
	Tier    string `json:"tier,omitempty" jsonschema:"Optional safety tier filter: read, write, or destructive"`
}

type describeOperationInput struct {
	Operation string `json:"operation" jsonschema:"Operation ID (e.g. UserService.ListUsers) or procedure path (/discopanel.v1.UserService/ListUsers)"`
}

type callOperationInput struct {
	Operation string         `json:"operation" jsonschema:"Operation ID (e.g. UserService.ListUsers) or procedure path (/discopanel.v1.UserService/ListUsers)"`
	Params    map[string]any `json:"params,omitempty" jsonschema:"JSON request payload matching the operation's request schema (omit or pass {} for empty requests)"`
}

type operationSummary struct {
	Operation  string     `json:"operation"`
	Procedure  string     `json:"procedure"`
	Service    string     `json:"service"`
	Summary    string     `json:"summary"`
	Tier       SafetyTier `json:"tier"`
	Capability Capability `json:"capability"`
	CallTool   string     `json:"call_tool"`
	Permission string     `json:"permission"`
}

func registerAPITools(server *sdkmcp.Server, catalog *Catalog, invoker Invoker, enforcer *rbac.Enforcer, user *v1.User, caps CapabilitySet) {
	readOnly := !caps.Write && !caps.Execute
	sdkmcp.AddTool(server, &sdkmcp.Tool{
		Name:        "api_list_operations",
		Description: "List available DiscoPanel v1 API operations across all services (servers, files, properties, mods, modpacks, tasks, modules, proxy, users, roles, auth, invites, support, uploads), filtered by your permissions and optional service/query/tier filters.",
		Annotations: readAnnotations("List DiscoPanel API Operations", false),
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in listOperationsInput) (*sdkmcp.CallToolResult, any, error) {
		caller, ok := callerFromContext(ctx)
		if !ok {
			return nil, nil, fmt.Errorf("missing authenticated caller")
		}
		serviceFilter := strings.ToLower(strings.TrimSpace(in.Service))
		queryFilter := strings.ToLower(strings.TrimSpace(in.Query))
		tierFilter := SafetyTier(strings.ToLower(strings.TrimSpace(in.Tier)))

		var results []operationSummary
		for _, op := range catalog.Operations() {
			if !caps.Allows(op.Capability) {
				continue
			}
			if !catalog.CanCall(enforcer, caller.User, op) {
				continue
			}
			if tierFilter != "" && op.Tier != tierFilter {
				continue
			}
			if serviceFilter != "" {
				svcLower := strings.ToLower(op.Service)
				svcShort := strings.TrimSuffix(svcLower, "service")
				if svcLower != serviceFilter && svcShort != serviceFilter && !strings.Contains(svcLower, serviceFilter) {
					continue
				}
			}
			permStr := PermSummary(op.Perm)
			if queryFilter != "" {
				haystack := strings.ToLower(op.ID + " " + op.Summary + " " + permStr)
				if !strings.Contains(haystack, queryFilter) {
					continue
				}
			}
			results = append(results, operationSummary{
				Operation:  op.ID,
				Procedure:  op.Procedure,
				Service:    op.Service,
				Summary:    op.Summary,
				Tier:       op.Tier,
				Capability: op.Capability,
				CallTool:   callToolForTier(op.Tier),
				Permission: permStr,
			})
		}

		return jsonToolResult(map[string]any{
			"read_only_mode": readOnly,
			"count":          len(results),
			"operations":     results,
		})
	})

	sdkmcp.AddTool(server, &sdkmcp.Tool{
		Name:        "api_describe_operation",
		Description: "Return the request and response JSON schemas, safety tier, and permission requirement for any DiscoPanel v1 API operation.",
		Annotations: readAnnotations("Describe DiscoPanel API Operation", false),
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in describeOperationInput) (*sdkmcp.CallToolResult, any, error) {
		caller, ok := callerFromContext(ctx)
		if !ok {
			return nil, nil, fmt.Errorf("missing authenticated caller")
		}
		op, ok := catalog.Resolve(in.Operation)
		if !ok {
			return nil, nil, fmt.Errorf("unknown operation %q; use api_list_operations to discover valid operations", in.Operation)
		}
		if !caps.Allows(op.Capability) {
			if !caps.Write && !caps.Execute {
				return nil, nil, fmt.Errorf("operation %s is unavailable in read-only mode", op.ID)
			}
			return nil, nil, fmt.Errorf("operation %s requires %s capability which is unavailable for your role or mode", op.ID, op.Capability)
		}
		if !catalog.CanCall(enforcer, caller.User, op) {
			return nil, nil, fmt.Errorf("insufficient permissions for operation %s (%s)", op.ID, PermSummary(op.Perm))
		}

		return jsonToolResult(map[string]any{
			"operation":       op.ID,
			"procedure":       op.Procedure,
			"summary":         op.Summary,
			"tier":            op.Tier,
			"capability":      op.Capability,
			"call_tool":       callToolForTier(op.Tier),
			"permission":      PermSummary(op.Perm),
			"request_schema":  MessageSchema(op.Input),
			"response_schema": MessageSchema(op.Output),
		})
	})

	if catalog.HasPermittedTier(enforcer, user, TierRead, caps) {
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "api_call_read",
			Description: "Invoke any read-only DiscoPanel v1 API operation (discover with api_list_operations and inspect parameters with api_describe_operation).",
			Annotations: readAnnotations("Call Read-Only DiscoPanel API", true),
		}, makeTieredAPICaller(catalog, invoker, TierRead, caps))
	}

	if catalog.HasPermittedTier(enforcer, user, TierWrite, caps) {
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "api_call_write",
			Description: "Invoke a mutating (non-destructive) DiscoPanel v1 API operation such as create, update, start, stop, restart, or command.",
			Annotations: writeAnnotations("Call Mutating DiscoPanel API", false, true),
		}, makeTieredAPICaller(catalog, invoker, TierWrite, caps))
	}

	if catalog.HasPermittedTier(enforcer, user, TierDestructive, caps) {
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "api_call_destructive",
			Description: "Invoke a destructive DiscoPanel v1 API operation such as delete, recreate, restore backup, or clear logs.",
			Annotations: destructiveAnnotations("Call Destructive DiscoPanel API", false),
		}, makeTieredAPICaller(catalog, invoker, TierDestructive, caps))
	}
}

func makeTieredAPICaller(catalog *Catalog, invoker Invoker, tier SafetyTier, caps CapabilitySet) sdkmcp.ToolHandlerFor[callOperationInput, any] {
	return func(ctx context.Context, _ *sdkmcp.CallToolRequest, in callOperationInput) (*sdkmcp.CallToolResult, any, error) {
		op, ok := catalog.Resolve(in.Operation)
		if !ok {
			return nil, nil, fmt.Errorf("unknown operation %q; use api_list_operations to discover valid operations", in.Operation)
		}
		if !caps.Allows(op.Capability) {
			if !caps.Write && !caps.Execute {
				return nil, nil, fmt.Errorf("operation %s is unavailable in read-only mode", op.ID)
			}
			return nil, nil, fmt.Errorf("operation %s requires %s capability which is unavailable for your role or mode", op.ID, op.Capability)
		}
		if op.Tier != tier {
			return nil, nil, fmt.Errorf("operation %s has safety tier %q; call it with %s instead", op.ID, op.Tier, callToolForTier(op.Tier))
		}

		raw, err := callJSON(ctx, invoker, op.Procedure, in.Params)
		if err != nil {
			return nil, nil, err
		}
		return rawJSONToolResult(raw, maxAPIToolOutputBytes), nil, nil
	}
}

func callToolForTier(tier SafetyTier) string {
	switch tier {
	case TierRead:
		return "api_call_read"
	case TierWrite:
		return "api_call_write"
	case TierDestructive:
		return "api_call_destructive"
	default:
		return ""
	}
}

func jsonToolResult(v any) (*sdkmcp.CallToolResult, any, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	return &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{
			&sdkmcp.TextContent{Text: string(b)},
		},
	}, nil, nil
}

func rawJSONToolResult(raw []byte, maxBytes int) *sdkmcp.CallToolResult {
	text := string(raw)
	if len(raw) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(raw[cut]) {
			cut--
		}
		text = string(raw[:cut]) + fmt.Sprintf("\n... [truncated: response was %d bytes, limit %d bytes]", len(raw), maxBytes)
	}
	return &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{
			&sdkmcp.TextContent{Text: text},
		},
	}
}
