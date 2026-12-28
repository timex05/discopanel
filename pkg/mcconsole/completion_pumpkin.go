package mcconsole

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	ansiEscapeRegex = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)
	// Header: --------------- <<< Help - Page 1/14 >>> ---------------
	pumpkinHelpHeaderRegex = regexp.MustCompile(`(?m)^-+\s*<<<\s*Help\s*-\s*Page\s+(\d+)/(\d+)\s*>>>\s*-+\s*$`)
	// Footer: --------------- <<< Page 1/14 >>> ---------------
	pumpkinHelpFooterRegex = regexp.MustCompile(`(?m)^-+\s*<<<\s*Page\s+(\d+)/(\d+)\s*>>>\s*-+\s*$`)
	// Command entry: /advancement - manage advancement of players
	pumpkinHelpCommandRegex = regexp.MustCompile(`^/([^\s]+)\s+-\s+`)
	// Usage line:     Usage: /advancement (revoke|grant)
	pumpkinHelpUsageRegex = regexp.MustCompile(`^\s*Usage:\s+/([^\s]+)(?:\s+(.*))?$`)
	// Timestamped Pumpkin server log line: 22:41:36  INFO ...
	pumpkinServerLogRegex = regexp.MustCompile(`^\d{2}:\d{2}:\d{2}\s+(?:TRACE|DEBUG|INFO|WARN|ERROR)\s+`)
	// /tps output: TPS: 20.0 MSPT: 0.74ms
	pumpkinTPSRegex = regexp.MustCompile(`(?i)^TPS:\s*([0-9]+(?:\.[0-9]+)?)\s+MSPT:\s*([0-9]+(?:\.[0-9]+)?)\s*ms\b`)
)

const (
	maxPumpkinHelpPages = 50
	pumpkinLoadTimeout  = 15 * time.Second
)

// Single argument or literal candidate in a Pumpkin usage slot
type pumpkinNode struct {
	text       string
	isArgument bool
	isOptional bool
}

// Command parsed from Pumpkin's paginated help output
type PumpkinCommand struct {
	Name  string
	Slots [][]pumpkinNode
}

// Predicts commands and first-level usage arguments from Pumpkin help pages
type PumpkinEngine struct {
	Commands         []*PumpkinCommand
	helpFunc         func(ctx context.Context, command string) (string, error)
	argumentMappings map[string]func() []MappedValue
}

// Creates a Pumpkin completion engine
func NewPumpkinEngine(commandProvider CommandProvider, playerListProvider PlayerListProvider) *PumpkinEngine {
	return &PumpkinEngine{
		helpFunc:         helpLookup(commandProvider),
		argumentMappings: vanillaArgumentMappings(playerListProvider),
	}
}

// Reports whether line is a Pumpkin help page header delimiter
func IsPumpkinHelpHeader(line string) bool {
	return pumpkinHelpHeaderRegex.MatchString(strings.TrimSpace(stripConsoleFormatting(line)))
}

// Reports whether line is a Pumpkin help page footer delimiter
func IsPumpkinHelpFooter(line string) bool {
	return pumpkinHelpFooterRegex.MatchString(strings.TrimSpace(stripConsoleFormatting(line)))
}

// Returns a stateful capture matcher that silently consumes one Pumpkin help page from header to footer
func NewPumpkinHelpMatcher() func(line string) (consume bool, done bool) {
	inPage := false
	return func(line string) (bool, bool) {
		clean := strings.TrimSpace(stripConsoleFormatting(line))
		if !inPage {
			if pumpkinHelpHeaderRegex.MatchString(clean) {
				inPage = true
				return true, false
			}
			return false, false
		}
		if pumpkinHelpFooterRegex.MatchString(clean) {
			inPage = false
			return true, true
		}
		// Never swallow interleaved timestamped server log lines
		if pumpkinServerLogRegex.MatchString(clean) {
			return false, false
		}
		return true, false
	}
}

// Parses Pumpkin's /tps output line ("TPS: 20.0 MSPT: 0.74ms")
func ParsePumpkinTPS(line string) (tps float64, mspt float64, ok bool) {
	clean := strings.TrimSpace(stripConsoleFormatting(line))
	m := pumpkinTPSRegex.FindStringSubmatch(clean)
	if len(m) != 3 {
		return 0, 0, false
	}
	parsedTPS, err1 := strconv.ParseFloat(m[1], 64)
	parsedMSPT, err2 := strconv.ParseFloat(m[2], 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return parsedTPS, parsedMSPT, true
}

// Returns a capture matcher that silently consumes one Pumpkin /tps output line
func NewPumpkinTPSMatcher() func(line string) (consume bool, done bool) {
	return func(line string) (bool, bool) {
		if _, _, ok := ParsePumpkinTPS(line); ok {
			return true, true
		}
		return false, false
	}
}

func stripConsoleFormatting(input string) string {
	return StripMinecraftColors(ansiEscapeRegex.ReplaceAllString(input, ""))
}

func (e *PumpkinEngine) EnsureCommandsLoaded(ctx context.Context) error {
	if len(e.Commands) == 0 {
		return e.LoadCommands(ctx)
	}
	return nil
}

// Loads every paginated help page from Pumpkin and parses command names and usages
func (e *PumpkinEngine) LoadCommands(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	loadCtx, cancel := context.WithTimeout(ctx, pumpkinLoadTimeout)
	defer cancel()

	first, err := e.helpPage(loadCtx, 1)
	if err != nil {
		return err
	}

	pages := []string{first}
	total := 1
	if match := pumpkinHelpHeaderRegex.FindStringSubmatch(first); len(match) == 3 {
		if parsed, parseErr := strconv.Atoi(match[2]); parseErr == nil && parsed > 1 {
			total = min(parsed, maxPumpkinHelpPages)
		}
	} else if match := pumpkinHelpFooterRegex.FindStringSubmatch(first); len(match) == 3 {
		if parsed, parseErr := strconv.Atoi(match[2]); parseErr == nil && parsed > 1 {
			total = min(parsed, maxPumpkinHelpPages)
		}
	}

	for page := 2; page <= total; page++ {
		if err := loadCtx.Err(); err != nil {
			return err
		}
		text, err := e.helpPage(loadCtx, page)
		if err != nil {
			return err
		}
		pages = append(pages, text)
	}

	byName := make(map[string]*PumpkinCommand)
	commands := make([]*PumpkinCommand, 0)
	for _, page := range pages {
		for _, parsed := range parsePumpkinHelpPage(page) {
			if existing, ok := byName[parsed.Name]; ok {
				if len(existing.Slots) == 0 && len(parsed.Slots) > 0 {
					existing.Slots = parsed.Slots
				}
				continue
			}
			byName[parsed.Name] = parsed
			commands = append(commands, parsed)
		}
	}

	if len(commands) == 0 {
		return errors.New("no commands found in Pumpkin help output")
	}

	e.Commands = commands
	return nil
}

func (e *PumpkinEngine) helpPage(ctx context.Context, page int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if e.helpFunc == nil {
		return "", errors.New("help lookup is not configured")
	}
	query := ""
	if page > 1 {
		query = strconv.Itoa(page)
	}
	raw, err := e.helpFunc(ctx, query)
	if err != nil {
		return "", err
	}
	return stripConsoleFormatting(strings.TrimSpace(raw)), nil
}

func (e *PumpkinEngine) GetPredictions(ctx context.Context, command string) ([]*Token, error) {
	if err := validateHelpInput(command); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := e.EnsureCommandsLoaded(ctx); err != nil {
		return nil, err
	}

	leadingSlash := strings.HasPrefix(command, "/")
	trimmed := strings.TrimPrefix(command, "/")
	parts := strings.Split(trimmed, " ")
	if len(parts) == 1 {
		prefix := parts[0]
		predictions := make([]*Token, 0)
		for _, cmd := range e.Commands {
			if strings.HasPrefix(cmd.Name, prefix) {
				text := cmd.Name
				if leadingSlash {
					text = "/" + text
				}
				predictions = append(predictions, &Token{Text: text})
			}
		}
		sort.Slice(predictions, func(i, j int) bool {
			return predictions[i].Text < predictions[j].Text
		})
		return predictions, nil
	}

	var target *PumpkinCommand
	for _, cmd := range e.Commands {
		if cmd.Name == parts[0] {
			target = cmd
			break
		}
	}
	if target == nil {
		return []*Token{}, nil
	}

	slotIdx := len(parts) - 2
	if slotIdx < 0 || slotIdx >= len(target.Slots) {
		return []*Token{}, nil
	}

	prefix := parts[len(parts)-1]
	predictions := make([]*Token, 0)
	seen := make(map[string]bool)

	for _, node := range target.Slots[slotIdx] {
		if node.isArgument {
			hasMappedMatches := false
			if mappingFunc, exists := e.argumentMappings[node.text]; exists {
				for _, mv := range mappingFunc() {
					if strings.HasPrefix(mv.Text, prefix) {
						hasMappedMatches = true
						key := "mapped:" + mv.Text
						if seen[key] {
							continue
						}
						seen[key] = true
						predictions = append(predictions, &Token{
							Text:       mv.Text,
							IsArgument: true,
							IsOptional: node.isOptional,
							IsStatic:   true,
							IsPlayer:   mv.IsPlayer,
						})
					}
				}
			}
			if prefix == "" || strings.HasPrefix(node.text, prefix) || hasMappedMatches {
				key := "arg:" + node.text
				if !seen[key] {
					seen[key] = true
					predictions = append(predictions, &Token{
						Text:       node.text,
						IsArgument: true,
						IsOptional: node.isOptional,
						IsStatic:   false,
					})
				}
			}
		} else if strings.HasPrefix(node.text, prefix) {
			key := "lit:" + node.text
			if seen[key] {
				continue
			}
			seen[key] = true
			predictions = append(predictions, &Token{
				Text:       node.text,
				IsArgument: false,
				IsOptional: node.isOptional,
			})
		}
	}

	sort.Slice(predictions, func(i, j int) bool {
		if predictions[i].IsStatic != predictions[j].IsStatic {
			return predictions[i].IsStatic && !predictions[j].IsStatic
		}
		if predictions[i].IsArgument != predictions[j].IsArgument {
			return !predictions[i].IsArgument && predictions[j].IsArgument
		}
		return predictions[i].Text < predictions[j].Text
	})

	return predictions, nil
}

// Parses one Pumpkin help page into commands and their usage argument slots
func parsePumpkinHelpPage(page string) []*PumpkinCommand {
	byName := make(map[string]*PumpkinCommand)
	order := make([]*PumpkinCommand, 0)

	ensure := func(name string) *PumpkinCommand {
		if cmd, ok := byName[name]; ok {
			return cmd
		}
		cmd := &PumpkinCommand{Name: name}
		byName[name] = cmd
		order = append(order, cmd)
		return cmd
	}

	for _, rawLine := range strings.Split(page, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || pumpkinHelpHeaderRegex.MatchString(trimmed) || pumpkinHelpFooterRegex.MatchString(trimmed) {
			continue
		}
		if m := pumpkinHelpUsageRegex.FindStringSubmatch(line); m != nil {
			cmd := ensure(m[1])
			if usage := strings.TrimSpace(m[2]); usage != "" {
				cmd.Slots = parsePumpkinUsage(usage)
			}
			continue
		}
		if m := pumpkinHelpCommandRegex.FindStringSubmatch(trimmed); m != nil {
			ensure(m[1])
		}
	}

	return order
}

// Splits a Pumpkin usage argument string into sequential argument slots
func parsePumpkinUsage(usage string) [][]pumpkinNode {
	parts := splitTopLevelWhitespace(usage)
	slots := make([][]pumpkinNode, 0, len(parts))
	for _, part := range parts {
		nodes := dedupePumpkinNodes(parsePumpkinExpr(part, false))
		if len(nodes) > 0 {
			slots = append(slots, nodes)
		}
	}
	return slots
}

func splitTopLevelWhitespace(s string) []string {
	var parts []string
	var cur strings.Builder
	depthParen, depthBracket, depthAngle := 0, 0, 0
	for _, r := range s {
		switch r {
		case '(':
			depthParen++
		case ')':
			if depthParen > 0 {
				depthParen--
			}
		case '[':
			depthBracket++
		case ']':
			if depthBracket > 0 {
				depthBracket--
			}
		case '<':
			depthAngle++
		case '>':
			if depthAngle > 0 {
				depthAngle--
			}
		case ' ', '\t':
			if depthParen == 0 && depthBracket == 0 && depthAngle == 0 {
				if cur.Len() > 0 {
					parts = append(parts, cur.String())
					cur.Reset()
				}
				continue
			}
		}
		cur.WriteRune(r)
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	return parts
}

func parsePumpkinExpr(expr string, optional bool) []pumpkinNode {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil
	}

	// Unwrap outer matching [...] (marks enclosed expressions optional)
	if hasMatchingWrapper(expr, '[', ']') {
		return parsePumpkinExpr(expr[1:len(expr)-1], true)
	}
	// Unwrap outer matching (...)
	if hasMatchingWrapper(expr, '(', ')') {
		return parsePumpkinExpr(expr[1:len(expr)-1], optional)
	}

	// Split top-level alternatives separated by |
	if alts := splitTopLevelPipe(expr); len(alts) > 1 {
		var out []pumpkinNode
		for _, alt := range alts {
			out = append(out, parsePumpkinExpr(alt, optional)...)
		}
		return out
	}

	// Argument placeholder <name>
	if hasMatchingWrapper(expr, '<', '>') {
		name := strings.TrimSpace(expr[1 : len(expr)-1])
		if name == "" {
			return nil
		}
		return []pumpkinNode{{text: name, isArgument: true, isOptional: optional}}
	}

	return []pumpkinNode{{text: expr, isArgument: false, isOptional: optional}}
}

func hasMatchingWrapper(s string, open, close byte) bool {
	if len(s) < 2 || s[0] != open || s[len(s)-1] != close {
		return false
	}
	depth := 0
	for i := 0; i < len(s); i++ {
		if s[i] == open {
			depth++
		} else if s[i] == close {
			depth--
			if depth == 0 && i < len(s)-1 {
				return false
			}
		}
	}
	return depth == 0
}

func splitTopLevelPipe(s string) []string {
	var parts []string
	var cur strings.Builder
	depthParen, depthBracket, depthAngle := 0, 0, 0
	for _, r := range s {
		switch r {
		case '(':
			depthParen++
		case ')':
			if depthParen > 0 {
				depthParen--
			}
		case '[':
			depthBracket++
		case ']':
			if depthBracket > 0 {
				depthBracket--
			}
		case '<':
			depthAngle++
		case '>':
			if depthAngle > 0 {
				depthAngle--
			}
		case '|':
			if depthParen == 0 && depthBracket == 0 && depthAngle == 0 {
				parts = append(parts, cur.String())
				cur.Reset()
				continue
			}
		}
		cur.WriteRune(r)
	}
	parts = append(parts, cur.String())
	return parts
}

func dedupePumpkinNodes(nodes []pumpkinNode) []pumpkinNode {
	seen := make(map[string]bool, len(nodes))
	out := make([]pumpkinNode, 0, len(nodes))
	for _, n := range nodes {
		key := n.text
		if n.isArgument {
			key = "<" + key + ">"
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, n)
	}
	return out
}
