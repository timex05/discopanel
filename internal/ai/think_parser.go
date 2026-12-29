package ai

import "strings"

var (
	openThoughtTags  = []string{"<thought>", "<think>"}
	closeThoughtTags = []string{"</thought>", "</think>"}
)

// thinkParser separates inline <thought>...</thought> and <think>...</think> blocks
// from normal assistant text safely across arbitrary chunk boundaries.
type thinkParser struct {
	inThought bool
	pending   string
}

// Feed consumes one streamed chunk (plus an optional provider-level thought flag)
// and returns the emitted thinking and text segments.
func (p *thinkParser) Feed(chunk string, forceThought bool) (thinking, text string) {
	if chunk == "" && p.pending == "" {
		return "", ""
	}

	var tBuf, cBuf strings.Builder
	s := p.pending + chunk
	p.pending = ""

	for len(s) > 0 {
		if !p.inThought {
			if forceThought {
				// Provider marked this chunk as thought content directly.
				if endIdx, endLen := findFirstTag(s, closeThoughtTags); endIdx >= 0 {
					part := stripLeadingOpenTag(s[:endIdx])
					tBuf.WriteString(part)
					s = s[endIdx+endLen:]
					forceThought = false
					continue
				}
				if keep := partialTagSuffixLen(s, closeThoughtTags); keep > 0 {
					part := stripLeadingOpenTag(s[:len(s)-keep])
					tBuf.WriteString(part)
					p.pending = s[len(s)-keep:]
					p.inThought = true
					break
				}
				tBuf.WriteString(stripLeadingOpenTag(s))
				p.inThought = true
				break
			}

			openIdx, openLen := findFirstTag(s, openThoughtTags)
			closeIdx, closeLen := findFirstTag(s, closeThoughtTags)

			if openIdx >= 0 && (closeIdx < 0 || openIdx < closeIdx) {
				cBuf.WriteString(s[:openIdx])
				s = s[openIdx+openLen:]
				p.inThought = true
				continue
			}
			if closeIdx >= 0 {
				// Lone closing tag after a provider-flagged thought block.
				tBuf.WriteString(s[:closeIdx])
				s = s[closeIdx+closeLen:]
				continue
			}

			// Buffer trailing partial open/close tag prefix for the next chunk.
			keep := max(partialTagSuffixLen(s, openThoughtTags), partialTagSuffixLen(s, closeThoughtTags))
			if keep > 0 {
				cBuf.WriteString(s[:len(s)-keep])
				p.pending = s[len(s)-keep:]
				break
			}

			cBuf.WriteString(s)
			break
		}

		// Inside an active thought block: look for a closing tag.
		closeIdx, closeLen := findFirstTag(s, closeThoughtTags)
		if closeIdx >= 0 {
			tBuf.WriteString(stripLeadingOpenTag(s[:closeIdx]))
			s = s[closeIdx+closeLen:]
			p.inThought = false
			forceThought = false
			continue
		}

		keep := partialTagSuffixLen(s, closeThoughtTags)
		if keep > 0 {
			tBuf.WriteString(stripLeadingOpenTag(s[:len(s)-keep]))
			p.pending = s[len(s)-keep:]
			break
		}

		tBuf.WriteString(stripLeadingOpenTag(s))
		break
	}

	return tBuf.String(), cBuf.String()
}

// Flush emits any remaining buffered suffix at the end of a stream.
func (p *thinkParser) Flush() (thinking, text string) {
	if p.pending == "" {
		return "", ""
	}
	rem := p.pending
	p.pending = ""
	if p.inThought {
		return rem, ""
	}
	return "", rem
}

func findFirstTag(s string, tags []string) (idx, length int) {
	bestIdx := -1
	bestLen := 0
	for _, tag := range tags {
		if i := strings.Index(s, tag); i >= 0 && (bestIdx < 0 || i < bestIdx) {
			bestIdx = i
			bestLen = len(tag)
		}
	}
	return bestIdx, bestLen
}

func partialTagSuffixLen(s string, tags []string) int {
	best := 0
	for _, tag := range tags {
		maxCheck := min(len(s), len(tag)-1)
		for n := maxCheck; n > best; n-- {
			if strings.HasSuffix(s, tag[:n]) {
				best = n
				break
			}
		}
	}
	return best
}

func stripLeadingOpenTag(s string) string {
	for _, tag := range openThoughtTags {
		s = strings.TrimPrefix(s, tag)
	}
	return s
}
