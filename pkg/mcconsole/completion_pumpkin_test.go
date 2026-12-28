package mcconsole

import (
	"context"
	"slices"
	"testing"
)

func TestPumpkinCompletionEngine(t *testing.T) {
	pages := map[string]string{
		"help": `--------------- <<< Help - Page 1/2 >>> ---------------
/advancement - manage advancement of players
    Usage: /advancement (revoke|grant)
/banlist - Prints the banlist of players, IPs, or both at once.
    Usage: /banlist [[ips]|[players]]
/clear - Clear your inventory or that of target(s).
    Usage: /clear [<targets>]
/clone - Clones blocks from one region to another.
    Usage: /clone (<begin>|from)
/gamemode - Change a player's gamemode.
    Usage: /gamemode <gamemode>
--------------- <<< Page 1/2 >>> ---------------`,
		"help 2": "\x1b[33m--------------- <<< Help - Page 2/2 >>> ---------------\x1b[0m\n" +
			"/difficulty - Query or change the difficulty of the world.\n" +
			"    Usage: /difficulty [[peaceful]|[easy]|[normal]|[hard]]\n" +
			"/stop - Stop the server.\n" +
			"    Usage: /stop\n" +
			"/teleport - Teleports entities, including players.\n" +
			"    Usage: /teleport (<location>|<destination>|<targets>)\n" +
			"\x1b[33m--------------- <<< Page 2/2 >>> ---------------\x1b[0m",
	}

	commands := CommandFunc(func(_ context.Context, cmd string) (string, error) {
		return pages[cmd], nil
	})
	players := PlayerListFunc(func() ([]string, error) {
		return []string{"Alex", "Steve"}, nil
	})

	engine := NewPumpkinEngine(commands, players)
	ctx := context.Background()

	// Base command prefix completion
	tokens, err := engine.GetPredictions(ctx, "cl")
	if err != nil {
		t.Fatalf("GetPredictions(cl) failed: %v", err)
	}
	gotTexts := tokenTexts(tokens)
	if !slices.Equal(gotTexts, []string{"clear", "clone"}) {
		t.Fatalf("base predictions = %v, want [clear clone]", gotTexts)
	}

	// Leading slash preserved when user types /
	tokens, err = engine.GetPredictions(ctx, "/st")
	if err != nil {
		t.Fatalf("GetPredictions(/st) failed: %v", err)
	}
	if got := tokenTexts(tokens); !slices.Equal(got, []string{"/stop"}) {
		t.Fatalf("slash predictions = %v, want [/stop]", got)
	}

	// Required static alternatives: (revoke|grant)
	tokens, err = engine.GetPredictions(ctx, "advancement ")
	if err != nil {
		t.Fatalf("GetPredictions(advancement ) failed: %v", err)
	}
	if got := tokenTexts(tokens); !slices.Equal(got, []string{"grant", "revoke"}) {
		t.Fatalf("advancement predictions = %v, want [grant revoke]", got)
	}
	for _, tok := range tokens {
		if tok.IsOptional || tok.IsArgument {
			t.Fatalf("expected required static token, got %+v", tok)
		}
	}

	// Optional static alternatives: [[ips]|[players]]
	tokens, err = engine.GetPredictions(ctx, "banlist ")
	if err != nil {
		t.Fatalf("GetPredictions(banlist ) failed: %v", err)
	}
	if got := tokenTexts(tokens); !slices.Equal(got, []string{"ips", "players"}) {
		t.Fatalf("banlist predictions = %v, want [ips players]", got)
	}
	for _, tok := range tokens {
		if !tok.IsOptional || tok.IsArgument {
			t.Fatalf("expected optional static token, got %+v", tok)
		}
	}

	// Optional targets argument expands players and selectors
	tokens, err = engine.GetPredictions(ctx, "clear ")
	if err != nil {
		t.Fatalf("GetPredictions(clear ) failed: %v", err)
	}
	gotTexts = tokenTexts(tokens)
	if !slices.Contains(gotTexts, "Steve") || !slices.Contains(gotTexts, "@a") || !slices.Contains(gotTexts, "targets") {
		t.Fatalf("clear predictions missing expected player/selector/arg: %v", gotTexts)
	}

	// Mixed literal and argument: (<begin>|from)
	tokens, err = engine.GetPredictions(ctx, "clone ")
	if err != nil {
		t.Fatalf("GetPredictions(clone ) failed: %v", err)
	}
	if got := tokenTexts(tokens); !slices.Equal(got, []string{"from", "begin"}) {
		t.Fatalf("clone predictions = %v, want [from begin]", got)
	}
	if tokens[0].IsArgument || !tokens[1].IsArgument {
		t.Fatalf("clone token argument flags wrong: %+v %+v", tokens[0], tokens[1])
	}

	// Mapped gamemode argument
	tokens, err = engine.GetPredictions(ctx, "gamemode c")
	if err != nil {
		t.Fatalf("GetPredictions(gamemode c) failed: %v", err)
	}
	if got := tokenTexts(tokens); !slices.Equal(got, []string{"creative", "gamemode"}) {
		t.Fatalf("gamemode c predictions = %v, want [creative gamemode]", got)
	}

	// No arguments command returns empty predictions
	tokens, err = engine.GetPredictions(ctx, "stop ")
	if err != nil {
		t.Fatalf("GetPredictions(stop ) failed: %v", err)
	}
	if len(tokens) != 0 {
		t.Fatalf("stop predictions = %v, want empty", tokenTexts(tokens))
	}
}

func TestIsPumpkinHelpFooter(t *testing.T) {
	if !IsPumpkinHelpFooter("--------------- <<< Page 1/14 >>> ---------------") {
		t.Fatal("expected plain footer to match")
	}
	if !IsPumpkinHelpFooter("\x1b[33m--------------- <<< Page 14/14 >>> ---------------\x1b[0m") {
		t.Fatal("expected ANSI footer to match")
	}
	if IsPumpkinHelpFooter("--------------- <<< Help - Page 1/14 >>> ---------------") {
		t.Fatal("expected header not to match footer")
	}
}

func TestPumpkinHelpMatcherAndTPS(t *testing.T) {
	match := NewPumpkinHelpMatcher()

	// Unrelated lines before header are not swallowed
	if consume, done := match("22:41:36  INFO Steve joined the game"); consume || done {
		t.Fatalf("expected normal log line not to be consumed: consume=%v done=%v", consume, done)
	}
	if consume, done := match("--------------- <<< Help - Page 1/14 >>> ---------------"); !consume || done {
		t.Fatalf("expected header consumed without done: consume=%v done=%v", consume, done)
	}
	if consume, done := match("/advancement - manage advancement of players"); !consume || done {
		t.Fatalf("expected command line consumed: consume=%v done=%v", consume, done)
	}
	// Interleaved timestamped server log line passes through
	if consume, done := match("22:41:37  INFO Alex joined the game"); consume || done {
		t.Fatalf("expected interleaved server log not to be consumed: consume=%v done=%v", consume, done)
	}
	if consume, done := match("    Usage: /advancement (revoke|grant)"); !consume || done {
		t.Fatalf("expected usage line consumed: consume=%v done=%v", consume, done)
	}
	if consume, done := match("--------------- <<< Page 1/14 >>> ---------------"); !consume || !done {
		t.Fatalf("expected footer consumed and done: consume=%v done=%v", consume, done)
	}

	tps, mspt, ok := ParsePumpkinTPS("\x1b[32mTPS: 20.0 MSPT: 0.74ms\x1b[0m")
	if !ok || tps != 20.0 || mspt != 0.74 {
		t.Fatalf("ParsePumpkinTPS = (%v, %v, %v), want (20.0, 0.74, true)", tps, mspt, ok)
	}
	if _, _, ok := ParsePumpkinTPS("22:41:36  INFO Starting Pumpkin"); ok {
		t.Fatal("expected non-TPS line not to parse")
	}

	tpsMatch := NewPumpkinTPSMatcher()
	if consume, done := tpsMatch("22:41:36  INFO hello"); consume || done {
		t.Fatalf("expected non-TPS line untouched: consume=%v done=%v", consume, done)
	}
	if consume, done := tpsMatch("TPS: 19.8 MSPT: 1.25ms"); !consume || !done {
		t.Fatalf("expected TPS line consumed and done: consume=%v done=%v", consume, done)
	}
}

func tokenTexts(tokens []*Token) []string {
	out := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		out = append(out, tok.Text)
	}
	return out
}
