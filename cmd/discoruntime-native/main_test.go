package main

import (
	"path/filepath"
	"testing"

	agentv1 "github.com/discohaus/discopanel/pkg/proto/discopanel/agent/v1"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
)

func TestResolveCommandBinary(t *testing.T) {
	dir := t.TempDir()
	bin, args, err := resolveCommand(dir, &v1.LaunchSpec{
		Kind:   v1.LaunchKind_LAUNCH_KIND_BINARY,
		Binary: "pumpkin",
		Args:   []string{"--init-settings"},
	})
	if err != nil {
		t.Fatalf("resolveCommand failed: %v", err)
	}
	if bin != filepath.Join(dir, "pumpkin") {
		t.Fatalf("bin = %q, want %q", bin, filepath.Join(dir, "pumpkin"))
	}
	if len(args) != 1 || args[0] != "--init-settings" {
		t.Fatalf("unexpected args: %v", args)
	}

	// Reject path traversal
	if _, _, err := resolveCommand(dir, &v1.LaunchSpec{
		Kind:   v1.LaunchKind_LAUNCH_KIND_BINARY,
		Binary: "../escape",
	}); err == nil {
		t.Fatal("expected traversal rejection")
	}
}

func TestReadyAndPlayerParsing(t *testing.T) {
	ansiReady := "\x1b[32mINFO\x1b[0m Server is now running. Connect using port: \x1b[33mJava Edition:\x1b[0m 0.0.0.0:25565"
	if !isReadyLine(stripANSI(ansiReady)) {
		t.Fatal("expected Pumpkin ready line to match")
	}

	ev := parsePlayerEvent("22:21:59  INFO Steve joined the game")
	if ev == nil || ev.Type != agentv1.PlayerEventType_PLAYER_EVENT_TYPE_JOIN || ev.Player != "Steve" {
		t.Fatalf("unexpected Pumpkin join event: %+v", ev)
	}

	ev = parsePlayerEvent("22:22:05  INFO Steve left the game")
	if ev == nil || ev.Type != agentv1.PlayerEventType_PLAYER_EVENT_TYPE_LEAVE || ev.Player != "Steve" {
		t.Fatalf("unexpected Pumpkin leave event: %+v", ev)
	}

	ev = parsePlayerEvent("[12:00:00 INFO]: Alex joined the game")
	if ev == nil || ev.Type != agentv1.PlayerEventType_PLAYER_EVENT_TYPE_JOIN || ev.Player != "Alex" {
		t.Fatalf("unexpected bracketed join event: %+v", ev)
	}

	if spoof := parsePlayerEvent("22:22:10  INFO <Alice> Steve joined the game"); spoof != nil {
		t.Fatalf("expected chat message not to match player event, got %+v", spoof)
	}
}

func TestProcParsing(t *testing.T) {
	stat := "42 (pumpkin) S 1 42 42 0 -1 4194304 100 0 0 0 123 45 0 0 20 0 8 0 1000 0 0"
	ticks, ok := parseProcStatTicks(stat)
	if !ok || ticks != 168 {
		t.Fatalf("ticks = %d ok=%v, want 168", ticks, ok)
	}

	status := "Name:\tpumpkin\nVmPeak:\t204800 kB\nVmRSS:\t131072 kB\n"
	rss := parseProcStatusRSSMB(status)
	if rss != 128.0 {
		t.Fatalf("rss = %v, want 128.0", rss)
	}
}
