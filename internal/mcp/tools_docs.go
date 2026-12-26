package mcp

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"

	docs "github.com/discohaus/discopanel/docs/discopanel"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"
)

const (
	defaultDocSearchLimit = 8
	maxDocSearchLimit     = 25
	defaultDocMaxLines    = 400
	maxDocContentBytes    = 64 << 10
)

type docPage struct {
	Slug        string
	Title       string
	Description string
	Headings    []string
	Content     string
	Lines       []string
	LowerTitle  string
	LowerDesc   string
	LowerSlug   string
	LowerBody   string
}

type docsIndex struct {
	pages  []*docPage
	bySlug map[string]*docPage
}

var (
	docsOnce   sync.Once
	cachedDocs *docsIndex
)

func getDocsIndex() *docsIndex {
	docsOnce.Do(func() {
		cachedDocs = loadDocsIndex()
	})
	return cachedDocs
}

func loadDocsIndex() *docsIndex {
	idx := &docsIndex{
		bySlug: make(map[string]*docPage),
	}
	docsFS, err := docs.DocsFS()
	if err != nil {
		return idx
	}

	_ = fs.WalkDir(docsFS, ".", func(relPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		ext := strings.ToLower(path.Ext(relPath))
		if ext != ".md" && ext != ".mdx" {
			return nil
		}
		raw, err := fs.ReadFile(docsFS, relPath)
		if err != nil {
			return nil
		}

		slug := normalizeDocSlug(relPath)
		title, desc, body := parseFrontmatterAndCleanMDX(string(raw))
		if title == "" {
			title = slug
		}
		lines := strings.Split(body, "\n")
		headings := extractMarkdownHeadings(lines)

		page := &docPage{
			Slug:        slug,
			Title:       title,
			Description: desc,
			Headings:    headings,
			Content:     body,
			Lines:       lines,
			LowerTitle:  strings.ToLower(title),
			LowerDesc:   strings.ToLower(desc),
			LowerSlug:   strings.ToLower(slug),
			LowerBody:   strings.ToLower(body),
		}
		idx.pages = append(idx.pages, page)
		idx.bySlug[slug] = page
		return nil
	})

	sort.Slice(idx.pages, func(i, j int) bool {
		return idx.pages[i].Slug < idx.pages[j].Slug
	})
	return idx
}

func normalizeDocSlug(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "/")
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, ".mdx")
	s = strings.TrimSuffix(s, ".md")
	s = strings.TrimSuffix(s, "/index")
	if s == "" {
		return "index"
	}
	return s
}

func parseFrontmatterAndCleanMDX(raw string) (title, description, body string) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	rest := normalized

	if strings.HasPrefix(normalized, "---\n") {
		if end := strings.Index(normalized[4:], "\n---"); end >= 0 {
			fmRaw := normalized[4 : 4+end]
			rest = normalized[4+end+4:]
			rest = strings.TrimLeft(rest, "\n")

			var fm struct {
				Title       string `yaml:"title"`
				Description string `yaml:"description"`
			}
			if err := yaml.Unmarshal([]byte(fmRaw), &fm); err == nil {
				title = strings.TrimSpace(fm.Title)
				description = strings.TrimSpace(fm.Description)
			}
		}
	}

	// Strip top-level ESM/Starlight import statements while preserving fenced code blocks.
	inFence := false
	lines := strings.Split(rest, "\n")
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
		}
		if !inFence && strings.HasPrefix(trimmed, "import ") && strings.Contains(trimmed, " from ") {
			continue
		}
		cleaned = append(cleaned, line)
	}

	body = strings.TrimSpace(strings.Join(cleaned, "\n"))
	return title, description, body
}

func extractMarkdownHeadings(lines []string) []string {
	var headings []string
	inFence := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "### ") {
			h := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			if h != "" {
				headings = append(headings, h)
			}
		}
	}
	return headings
}

func (idx *docsIndex) lookup(slug string) (*docPage, bool) {
	norm := normalizeDocSlug(slug)
	if p, ok := idx.bySlug[norm]; ok {
		return p, true
	}
	if p, ok := idx.bySlug[norm+"/index"]; ok {
		return p, true
	}
	// Try suffix match if caller omitted "guides/" or "getting-started/"
	var matched *docPage
	for _, p := range idx.pages {
		if strings.HasSuffix(p.Slug, "/"+norm) {
			if matched != nil {
				return nil, false // ambiguous
			}
			matched = p
		}
	}
	return matched, matched != nil
}

func (idx *docsIndex) search(query string, limit int) []map[string]any {
	if limit <= 0 {
		limit = defaultDocSearchLimit
	}
	if limit > maxDocSearchLimit {
		limit = maxDocSearchLimit
	}

	trimmed := strings.TrimSpace(strings.ToLower(query))
	if trimmed == "" {
		out := make([]map[string]any, 0, min(len(idx.pages), limit))
		for _, p := range idx.pages {
			if len(out) >= limit {
				break
			}
			out = append(out, map[string]any{
				"slug":        p.Slug,
				"title":       p.Title,
				"description": p.Description,
				"headings":    p.Headings,
			})
		}
		return out
	}

	tokens := strings.Fields(trimmed)
	type scored struct {
		page    *docPage
		score   int
		excerpt string
	}
	var matches []scored

	for _, p := range idx.pages {
		score := 0
		if strings.Contains(p.LowerSlug, trimmed) {
			score += 40
		}
		if strings.Contains(p.LowerTitle, trimmed) {
			score += 35
		}
		if strings.Contains(p.LowerDesc, trimmed) {
			score += 20
		}
		if strings.Contains(p.LowerBody, trimmed) {
			score += 12
		}

		matchedTokens := 0
		for _, tok := range tokens {
			tokHit := false
			if strings.Contains(p.LowerSlug, tok) {
				score += 15
				tokHit = true
			}
			if strings.Contains(p.LowerTitle, tok) {
				score += 14
				tokHit = true
			}
			if strings.Contains(p.LowerDesc, tok) {
				score += 8
				tokHit = true
			}
			for _, h := range p.Headings {
				if strings.Contains(strings.ToLower(h), tok) {
					score += 10
					tokHit = true
				}
			}
			if count := strings.Count(p.LowerBody, tok); count > 0 {
				if count > 5 {
					count = 5
				}
				score += count * 2
				tokHit = true
			}
			if tokHit {
				matchedTokens++
			}
		}

		if score == 0 || matchedTokens == 0 {
			continue
		}
		if matchedTokens == len(tokens) && len(tokens) > 1 {
			score += 15
		}

		matches = append(matches, scored{
			page:    p,
			score:   score,
			excerpt: buildDocExcerpt(p, tokens),
		})
	}

	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		return matches[i].page.Slug < matches[j].page.Slug
	})

	if len(matches) > limit {
		matches = matches[:limit]
	}

	out := make([]map[string]any, 0, len(matches))
	for _, m := range matches {
		out = append(out, map[string]any{
			"slug":        m.page.Slug,
			"title":       m.page.Title,
			"description": m.page.Description,
			"headings":    m.page.Headings,
			"excerpt":     m.excerpt,
		})
	}
	return out
}

func buildDocExcerpt(p *docPage, tokens []string) string {
	for i, line := range p.Lines {
		lower := strings.ToLower(line)
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "```") {
			continue
		}
		for _, tok := range tokens {
			if strings.Contains(lower, tok) {
				start := max(0, i-1)
				end := min(len(p.Lines), i+3)
				snippet := strings.TrimSpace(strings.Join(p.Lines[start:end], "\n"))
				if len(snippet) > 320 {
					snippet = snippet[:320] + "…"
				}
				return snippet
			}
		}
	}
	if p.Description != "" {
		return p.Description
	}
	if len(p.Content) > 240 {
		return p.Content[:240] + "…"
	}
	return p.Content
}

func extractDocSection(lines []string, section string) ([]string, int, bool) {
	needle := strings.ToLower(strings.TrimSpace(section))
	if needle == "" {
		return lines, 1, true
	}

	inFence := false
	startIdx := -1
	startLevel := 0
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence || !strings.HasPrefix(trimmed, "#") {
			continue
		}
		level := 0
		for level < len(trimmed) && trimmed[level] == '#' {
			level++
		}
		if level == 0 || level >= len(trimmed) || trimmed[level] != ' ' {
			continue
		}
		headingText := strings.ToLower(strings.TrimSpace(trimmed[level:]))
		if startIdx < 0 {
			if strings.Contains(headingText, needle) {
				startIdx = i
				startLevel = level
			}
		} else if level <= startLevel {
			return lines[startIdx:i], startIdx + 1, true
		}
	}

	if startIdx >= 0 {
		return lines[startIdx:], startIdx + 1, true
	}
	return nil, 0, false
}

func registerDocTools(server *sdkmcp.Server) {
	idx := getDocsIndex()
	if len(idx.pages) == 0 {
		return
	}

	{
		type input struct {
			Query string `json:"query,omitempty" jsonschema:"Search keywords (e.g. 'oidc keycloak', 'proxy domains', 'autopause', 'backups', 'docker compose'). Leave empty to list available documentation pages."`
			Limit int    `json:"limit,omitempty" jsonschema:"Maximum number of results to return (default 8, max 25)"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "search_docs",
			Description: "Search DiscoPanel's official built-in documentation (configuration, installation, proxy, TLS, OIDC, modules, backups, autopause, MCP, troubleshooting, FAQ). Omit query to list pages.",
			Annotations: readAnnotations("Search DiscoPanel Docs", false),
		}, func(_ context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			limit := in.Limit
			if strings.TrimSpace(in.Query) == "" && limit <= 0 {
				limit = maxDocSearchLimit
			}
			results := idx.search(in.Query, limit)
			return jsonToolResult(map[string]any{
				"query":       in.Query,
				"total_pages": len(idx.pages),
				"results":     results,
			})
		})
	}

	{
		type input struct {
			Slug       string `json:"slug" jsonschema:"Documentation page slug from search_docs (e.g. 'configuration', 'guides/proxy', 'guides/oidc/keycloak', 'guides/mcp', 'troubleshooting')"`
			Section    string `json:"section,omitempty" jsonschema:"Optional heading substring to return only that section"`
			OffsetLine int    `json:"offset_line,omitempty" jsonschema:"1-based starting line number (default 1)"`
			MaxLines   int    `json:"max_lines,omitempty" jsonschema:"Maximum lines to return (default 400)"`
		}
		sdkmcp.AddTool(server, &sdkmcp.Tool{
			Name:        "read_doc",
			Description: "Read a page or specific section from DiscoPanel's official built-in documentation.",
			Annotations: readAnnotations("Read DiscoPanel Doc", false),
		}, func(_ context.Context, _ *sdkmcp.CallToolRequest, in input) (*sdkmcp.CallToolResult, any, error) {
			page, ok := idx.lookup(in.Slug)
			if !ok {
				suggestions := idx.search(in.Slug, 5)
				return nil, nil, fmt.Errorf("documentation page %q not found; use search_docs to find valid slugs (closest matches: %d)", in.Slug, len(suggestions))
			}

			targetLines := page.Lines
			baseLine := 1
			if strings.TrimSpace(in.Section) != "" {
				secLines, secStart, found := extractDocSection(page.Lines, in.Section)
				if !found {
					return nil, nil, fmt.Errorf("section %q not found in %q; available headings: %s", in.Section, page.Slug, strings.Join(page.Headings, ", "))
				}
				targetLines = secLines
				baseLine = secStart
			}

			start := in.OffsetLine
			if start < 1 {
				start = 1
			}
			maxLines := in.MaxLines
			if maxLines <= 0 {
				maxLines = defaultDocMaxLines
			}

			startIdx := start - 1
			if startIdx > len(targetLines) {
				startIdx = len(targetLines)
			}
			endIdx := startIdx + maxLines
			if endIdx > len(targetLines) {
				endIdx = len(targetLines)
			}

			chunk := strings.Join(targetLines[startIdx:endIdx], "\n")
			truncated := endIdx < len(targetLines)
			if len(chunk) > maxDocContentBytes {
				chunk = chunk[:maxDocContentBytes]
				truncated = true
			}

			return jsonToolResult(map[string]any{
				"slug":        page.Slug,
				"title":       page.Title,
				"description": page.Description,
				"headings":    page.Headings,
				"total_lines": len(targetLines),
				"start_line":  baseLine + startIdx,
				"end_line":    baseLine + endIdx - 1,
				"truncated":   truncated,
				"content":     chunk,
			})
		})
	}
}
