package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/discohaus/discopanel/internal/rbac"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/proto/discopanel/v1/discopanelv1connect"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

const resourceLogTail = 200

func registerResources(server *sdkmcp.Server, catalog *Catalog, invoker Invoker, enforcer *rbac.Enforcer, user *v1.User) {
	if catalog.CanCallProcedure(enforcer, user, discopanelv1connect.ServerServiceListServersProcedure) {
		server.AddResource(&sdkmcp.Resource{
			URI:         "discopanel://servers",
			Name:        "servers",
			Description: "All Minecraft servers visible to the authenticated user.",
			MIMEType:    "application/json",
		}, func(ctx context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceListServersProcedure, map[string]any{})
			if err != nil {
				return nil, mapResourceErr(req.Params.URI, err)
			}
			return jsonResourceResult(req.Params.URI, raw), nil
		})
	}

	if catalog.CanCallProcedure(enforcer, user, discopanelv1connect.SupportServiceGetDiagnosticsProcedure) {
		server.AddResource(&sdkmcp.Resource{
			URI:         "discopanel://diagnostics",
			Name:        "diagnostics",
			Description: "Latest DiscoPanel diagnostic report.",
			MIMEType:    "application/json",
		}, func(ctx context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
			raw, err := callJSON(ctx, invoker, discopanelv1connect.SupportServiceGetDiagnosticsProcedure, nil)
			if err != nil {
				return nil, mapResourceErr(req.Params.URI, err)
			}
			return jsonResourceResult(req.Params.URI, raw), nil
		})
	}

	if catalog.CanCallProcedure(enforcer, user, discopanelv1connect.ServerServiceGetServerProcedure) {
		server.AddResourceTemplate(&sdkmcp.ResourceTemplate{
			URITemplate: "discopanel://servers/{id}",
			Name:        "server",
			Description: "Detailed state for a single Minecraft server.",
			MIMEType:    "application/json",
		}, func(ctx context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
			id, sub, ok := parseServerResourceURI(req.Params.URI)
			if !ok || sub != "" {
				return nil, sdkmcp.ResourceNotFoundError(req.Params.URI)
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceGetServerProcedure, map[string]any{"id": id})
			if err != nil {
				return nil, mapResourceErr(req.Params.URI, err)
			}
			return jsonResourceResult(req.Params.URI, raw), nil
		})
	}

	if catalog.CanCallProcedure(enforcer, user, discopanelv1connect.ServerServiceGetServerLogsProcedure) {
		server.AddResourceTemplate(&sdkmcp.ResourceTemplate{
			URITemplate: "discopanel://servers/{id}/logs",
			Name:        "server-logs",
			Description: "Recent console log lines for a Minecraft server.",
			MIMEType:    "text/plain",
		}, func(ctx context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
			id, sub, ok := parseServerResourceURI(req.Params.URI)
			if !ok || sub != "logs" {
				return nil, sdkmcp.ResourceNotFoundError(req.Params.URI)
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.ServerServiceGetServerLogsProcedure, map[string]any{
				"id":   id,
				"tail": resourceLogTail,
			})
			if err != nil {
				return nil, mapResourceErr(req.Params.URI, err)
			}
			var resp struct {
				Logs []struct {
					Timestamp string `json:"timestamp"`
					Level     string `json:"level"`
					Message   string `json:"message"`
				} `json:"logs"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				return jsonResourceResult(req.Params.URI, raw), nil
			}
			var lines []string
			for _, entry := range resp.Logs {
				var parts []string
				if entry.Timestamp != "" {
					parts = append(parts, entry.Timestamp)
				}
				if entry.Level != "" {
					parts = append(parts, "["+entry.Level+"]")
				}
				parts = append(parts, entry.Message)
				lines = append(lines, strings.Join(parts, " "))
			}
			return &sdkmcp.ReadResourceResult{
				Contents: []*sdkmcp.ResourceContents{{
					URI:      req.Params.URI,
					MIMEType: "text/plain",
					Text:     strings.Join(lines, "\n"),
				}},
			}, nil
		})
	}

	if catalog.CanCallProcedure(enforcer, user, discopanelv1connect.PropertiesServiceGetServerPropertiesProcedure) {
		server.AddResourceTemplate(&sdkmcp.ResourceTemplate{
			URITemplate: "discopanel://servers/{id}/properties",
			Name:        "server-properties",
			Description: "Categorized server.properties and JVM configuration for a server.",
			MIMEType:    "application/json",
		}, func(ctx context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
			id, sub, ok := parseServerResourceURI(req.Params.URI)
			if !ok || sub != "properties" {
				return nil, sdkmcp.ResourceNotFoundError(req.Params.URI)
			}
			raw, err := callJSON(ctx, invoker, discopanelv1connect.PropertiesServiceGetServerPropertiesProcedure, map[string]any{
				"serverId": id,
			})
			if err != nil {
				return nil, mapResourceErr(req.Params.URI, err)
			}
			return jsonResourceResult(req.Params.URI, raw), nil
		})
	}

	if docsIdx := getDocsIndex(); len(docsIdx.pages) > 0 {
		server.AddResource(&sdkmcp.Resource{
			URI:         "discopanel://docs",
			Name:        "docs",
			Description: "Index of all built-in DiscoPanel documentation pages.",
			MIMEType:    "application/json",
		}, func(_ context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
			pages := make([]map[string]any, 0, len(docsIdx.pages))
			for _, p := range docsIdx.pages {
				pages = append(pages, map[string]any{
					"slug":        p.Slug,
					"title":       p.Title,
					"description": p.Description,
				})
			}
			raw, err := json.Marshal(map[string]any{"docs": pages})
			if err != nil {
				return nil, err
			}
			return jsonResourceResult(req.Params.URI, raw), nil
		})

		server.AddResourceTemplate(&sdkmcp.ResourceTemplate{
			URITemplate: "discopanel://docs/{+slug}",
			Name:        "doc",
			Description: "Markdown content of a built-in DiscoPanel documentation page.",
			MIMEType:    "text/markdown",
		}, func(_ context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
			rawSlug, ok := strings.CutPrefix(req.Params.URI, "discopanel://docs/")
			if !ok || rawSlug == "" {
				return nil, sdkmcp.ResourceNotFoundError(req.Params.URI)
			}
			unescaped, err := url.PathUnescape(rawSlug)
			if err != nil {
				return nil, sdkmcp.ResourceNotFoundError(req.Params.URI)
			}
			page, found := docsIdx.lookup(unescaped)
			if !found {
				return nil, sdkmcp.ResourceNotFoundError(req.Params.URI)
			}
			return &sdkmcp.ReadResourceResult{
				Contents: []*sdkmcp.ResourceContents{{
					URI:      req.Params.URI,
					MIMEType: "text/markdown",
					Text:     page.Content,
				}},
			}, nil
		})
	}
}

func parseServerResourceURI(uri string) (id, sub string, ok bool) {
	rest, found := strings.CutPrefix(uri, "discopanel://servers/")
	if !found || rest == "" {
		return "", "", false
	}
	rawID, rawSub, hasSub := strings.Cut(rest, "/")
	if rawID == "" || (hasSub && strings.Contains(rawSub, "/")) {
		return "", "", false
	}
	unescaped, err := url.PathUnescape(rawID)
	if err != nil || unescaped == "" {
		return "", "", false
	}
	return unescaped, rawSub, true
}

func jsonResourceResult(uri string, raw []byte) *sdkmcp.ReadResourceResult {
	return &sdkmcp.ReadResourceResult{
		Contents: []*sdkmcp.ResourceContents{{
			URI:      uri,
			MIMEType: "application/json",
			Text:     string(raw),
		}},
	}
}

func mapResourceErr(uri string, err error) error {
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == "not_found" {
		return sdkmcp.ResourceNotFoundError(uri)
	}
	return err
}
