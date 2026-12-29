package ai

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxUserPromptBytes    = 16 * 1024
	maxToolResultBytes    = 16 * 1024
	maxHistoryBudgetBytes = 96 * 1024
)

var (
	ErrPromptTooLarge          = fmt.Errorf("message exceeds maximum length of %d bytes", maxUserPromptBytes)
	ErrTooManyConcurrentUser   = errors.New("you already have an active DiscoAI stream running; wait for it to finish or stop it first")
	ErrTooManyConcurrentGlobal = errors.New("DiscoAI is currently busy serving other requests; try again in a moment")
	ErrRateLimited             = errors.New("rate limit exceeded for DiscoAI; wait a moment before sending another message")
)

// truncateUTF8 cuts s to at most maxBytes bytes without splitting a multi-byte UTF-8 rune.
func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n...[truncated]"
}

// trimHistoryForBudget keeps the newest turns within maxBytes while never splitting
// an assistant tool_calls message from its following tool result messages.
func trimHistoryForBudget(messages []Message, maxBytes int) []Message {
	if len(messages) == 0 || maxBytes <= 0 {
		return messages
	}

	// Group messages into atomic units so assistant tool_calls + tool results stay paired.
	type unit struct {
		msgs  []Message
		bytes int
	}
	var units []unit
	for i := 0; i < len(messages); {
		m := messages[i]
		// Drop any stray leading tool message without a preceding assistant message.
		if m.Role == "tool" {
			i++
			continue
		}
		end := i + 1
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			for end < len(messages) && messages[end].Role == "tool" {
				end++
			}
		}
		group := messages[i:end]
		size := 0
		for _, gm := range group {
			size += estimateMessageBytes(gm)
		}
		units = append(units, unit{msgs: group, bytes: size})
		i = end
	}

	if len(units) == 0 {
		return nil
	}

	// Walk backwards from the newest unit, always keeping at least the newest unit.
	total := 0
	startIdx := len(units) - 1
	for i := len(units) - 1; i >= 0; i-- {
		if i < len(units)-1 && total+units[i].bytes > maxBytes {
			break
		}
		total += units[i].bytes
		startIdx = i
	}

	out := make([]Message, 0, len(messages))
	for i := startIdx; i < len(units); i++ {
		out = append(out, units[i].msgs...)
	}
	return out
}

func estimateMessageBytes(m Message) int {
	n := len(m.Role) + len(m.Content) + len(m.ToolCallID) + len(m.ToolName) + 16
	for _, tc := range m.ToolCalls {
		n += len(tc.ID) + len(tc.Name) + len(tc.Arguments) + len(tc.ExtraContent) + 16
	}
	return n
}

// GuardrailLimiter enforces per-user concurrency, global concurrency, and per-user turn rate limits.
type GuardrailLimiter struct {
	mu           sync.Mutex
	globalActive int
	userActive   map[string]int
	userHistory  map[string][]time.Time
	now          func() time.Time
}

// NewGuardrailLimiter creates an initialized concurrency and rate limiter.
func NewGuardrailLimiter() *GuardrailLimiter {
	return &GuardrailLimiter{
		userActive:  make(map[string]int),
		userHistory: make(map[string][]time.Time),
		now:         time.Now,
	}
}

// Acquire reserves a stream slot and optionally consumes one turn from the user's sliding-window rate budget.
func (l *GuardrailLimiter) Acquire(userID string, cfg Settings, countTowardRateLimit bool) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.globalActive >= cfg.MaxConcurrentGlobal {
		return nil, ErrTooManyConcurrentGlobal
	}
	if l.userActive[userID] >= cfg.MaxConcurrentPerUser {
		return nil, ErrTooManyConcurrentUser
	}

	if countTowardRateLimit && cfg.RateLimitTurns > 0 && cfg.RateLimitWindow > 0 {
		now := l.now()
		cutoff := now.Add(-cfg.RateLimitWindow)
		ts := l.userHistory[userID]
		pruned := ts[:0]
		for _, t := range ts {
			if t.After(cutoff) {
				pruned = append(pruned, t)
			}
		}
		if len(pruned) >= cfg.RateLimitTurns {
			l.userHistory[userID] = pruned
			return nil, ErrRateLimited
		}
		l.userHistory[userID] = append(pruned, now)
	}

	l.globalActive++
	l.userActive[userID]++

	released := false
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if released {
			return
		}
		released = true
		if l.globalActive > 0 {
			l.globalActive--
		}
		if l.userActive[userID] > 1 {
			l.userActive[userID]--
		} else {
			delete(l.userActive, userID)
		}
	}, nil
}

// friendlyErrorMessage converts internal or upstream provider errors into clean user-facing messages.
func friendlyErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, ErrPrivateEndpointBlocked) {
		return ErrPrivateEndpointBlocked.Error()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "The request timed out before the AI provider finished responding."
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "401") || strings.Contains(lower, "invalid_api_key") || strings.Contains(lower, "unauthorized"):
		return "AI provider authentication failed. Ask an administrator to verify the provider API key."
	case strings.Contains(lower, "403") || strings.Contains(lower, "forbidden"):
		return "AI provider rejected the request (forbidden). Ask an administrator to check API permissions."
	case strings.Contains(lower, "404") || strings.Contains(lower, "model_not_found") || strings.Contains(lower, "not found"):
		return "Configured AI model or endpoint was not found. Ask an administrator to verify Settings > DiscoAI."
	case strings.Contains(lower, "429") || strings.Contains(lower, "rate limit") || strings.Contains(lower, "quota"):
		return "AI provider rate limit or quota reached. Wait a moment and try again."
	case strings.Contains(lower, "timed out after"):
		return msg
	default:
		return truncateUTF8(msg, 512)
	}
}
