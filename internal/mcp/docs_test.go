package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDocsIndexSearchAndRead(t *testing.T) {
	idx := getDocsIndex()
	if len(idx.pages) < 20 {
		t.Fatalf("expected at least 20 embedded doc pages, got %d", len(idx.pages))
	}

	// Empty query lists pages
	all := idx.search("", 25)
	if len(all) == 0 {
		t.Fatal("expected results for empty query")
	}

	// Targeted queries rank matching guides first
	for _, tc := range []struct {
		query    string
		wantSlug string
	}{
		{"keycloak oidc", "guides/oidc/keycloak"},
		{"mcp server", "guides/mcp"},
		{"environment variables config.yaml", "configuration"},
		{"autopause", "guides/autopause"},
	} {
		hits := idx.search(tc.query, 5)
		if len(hits) == 0 {
			t.Fatalf("query %q returned 0 results", tc.query)
		}
		found := false
		for _, h := range hits {
			if h["slug"] == tc.wantSlug {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("query %q did not match %q; got %+v", tc.query, tc.wantSlug, hits)
		}
	}

	// Lookup normalizes extensions, slashes, and short slugs
	for _, raw := range []string{"configuration", "/configuration.mdx", "guides/mcp", "guides/mcp.mdx", "mcp"} {
		page, ok := idx.lookup(raw)
		if !ok {
			t.Errorf("lookup(%q) failed", raw)
			continue
		}
		if strings.Contains(page.Content, "import { Code }") {
			t.Errorf("lookup(%q) did not strip MDX import lines", raw)
		}
	}

	// Section extraction
	cfgPage, ok := idx.lookup("configuration")
	if !ok {
		t.Fatal("missing configuration doc")
	}
	secLines, startLine, found := extractDocSection(cfgPage.Lines, "Environment variables")
	if !found || len(secLines) == 0 || startLine < 1 {
		t.Fatalf("failed to extract Environment variables section")
	}
	if !strings.Contains(strings.Join(secLines, "\n"), "DISCOPANEL_") {
		t.Fatalf("extracted section missing expected content: %s", strings.Join(secLines, "\n"))
	}
}

func TestDocsMCPToolsAndResourcesViaBridge(t *testing.T) {
	env := newTestEnv(t, true, false)
	tok := env.seedUser(t, "doc-user", "user")
	ctx := context.Background()
	user, err := env.authManager.AuthenticateFromHeader(ctx, "Bearer "+tok)
	if err != nil {
		t.Fatal(err)
	}

	bridge, err := NewBridge(env.rpcMux, env.enforcer)
	if err != nil {
		t.Fatal(err)
	}
	session, err := bridge.Connect(ctx, Caller{User: user, AuthHeader: "Bearer " + tok}, CapabilitySet{Read: true})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	// Both search_docs and read_doc are available even in read-only mode
	toolsRes, err := session.Client.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var hasSearchDocs, hasReadDoc bool
	for _, tool := range toolsRes.Tools {
		if tool.Name == "search_docs" {
			hasSearchDocs = true
		}
		if tool.Name == "read_doc" {
			hasReadDoc = true
		}
	}
	if !hasSearchDocs || !hasReadDoc {
		t.Fatalf("expected search_docs and read_doc in read-only bridge (search=%v read=%v)", hasSearchDocs, hasReadDoc)
	}

	// Call search_docs
	searchRes, err := session.Client.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "search_docs",
		Arguments: map[string]any{"query": "proxy domains"},
	})
	if err != nil || searchRes.IsError {
		t.Fatalf("search_docs failed: err=%v res=%+v", err, searchRes)
	}
	var searchPayload struct {
		TotalPages int              `json:"total_pages"`
		Results    []map[string]any `json:"results"`
	}
	if err := json.Unmarshal([]byte(searchRes.Content[0].(*sdkmcp.TextContent).Text), &searchPayload); err != nil {
		t.Fatal(err)
	}
	if searchPayload.TotalPages < 20 || len(searchPayload.Results) == 0 {
		t.Fatalf("unexpected search_docs payload: %+v", searchPayload)
	}

	// Call read_doc
	readRes, err := session.Client.CallTool(ctx, &sdkmcp.CallToolParams{
		Name:      "read_doc",
		Arguments: map[string]any{"slug": "guides/proxy"},
	})
	if err != nil || readRes.IsError {
		t.Fatalf("read_doc failed: err=%v res=%+v", err, readRes)
	}
	if text := readRes.Content[0].(*sdkmcp.TextContent).Text; !strings.Contains(strings.ToLower(text), "proxy") {
		t.Fatalf("unexpected read_doc content: %s", text)
	}

	// Read discopanel://docs and discopanel://docs/{+slug} resources
	resIndex, err := session.Client.ReadResource(ctx, &sdkmcp.ReadResourceParams{URI: "discopanel://docs"})
	if err != nil || len(resIndex.Contents) == 0 || !strings.Contains(resIndex.Contents[0].Text, "guides/proxy") {
		t.Fatalf("failed reading discopanel://docs: err=%v res=%+v", err, resIndex)
	}
	resCfg, err := session.Client.ReadResource(ctx, &sdkmcp.ReadResourceParams{URI: "discopanel://docs/configuration"})
	if err != nil || len(resCfg.Contents) == 0 || !strings.Contains(resCfg.Contents[0].Text, "DISCOPANEL_") {
		t.Fatalf("failed reading discopanel://docs/configuration: err=%v res=%+v", err, resCfg)
	}
	resDoc, err := session.Client.ReadResource(ctx, &sdkmcp.ReadResourceParams{URI: "discopanel://docs/guides/proxy"})
	if err != nil || len(resDoc.Contents) == 0 || !strings.Contains(strings.ToLower(resDoc.Contents[0].Text), "proxy") {
		t.Fatalf("failed reading discopanel://docs/guides/proxy: err=%v res=%+v", err, resDoc)
	}
}
