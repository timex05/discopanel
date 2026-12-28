// Minimal non-Java process supervisor for native DiscoPanel server runtimes (e.g. Pumpkin)
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	shellparse "github.com/arkady-emelyanov/go-shellparse"
	"github.com/discohaus/discopanel/pkg/mcconsole"
	agentv1 "github.com/discohaus/discopanel/pkg/proto/discopanel/agent/v1"
	"github.com/discohaus/discopanel/pkg/proto/discopanel/agent/v1/agentv1connect"
	v1 "github.com/discohaus/discopanel/pkg/proto/discopanel/v1"
	"github.com/discohaus/discopanel/pkg/protometa"
	"github.com/discohaus/discopanel/pkg/runtimespec"
	"golang.org/x/net/http2"
)

const (
	runtimeVersion = "native-1"
	defaultDataDir = "/data"
)

var (
	ansiPattern      = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)
	logPrefixPattern = regexp.MustCompile(`^(?:\[[^\]]+\]\s*|\d{2}:\d{2}:\d{2}\s+)?(?:TRACE|DEBUG|INFO|WARN|ERROR):?\s+`)
	joinPattern      = regexp.MustCompile(`^([A-Za-z0-9_]{1,16}) joined the game`)
	leftPattern      = regexp.MustCompile(`^([A-Za-z0-9_]{1,16}) left the game`)
)

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[discoruntime] "+format+"\n", args...)
}

func main() {
	os.Exit(run())
}

func run() int {
	dataDir := os.Getenv("DISCOPANEL_DATA_DIR")
	if dataDir == "" {
		dataDir = defaultDataDir
	}

	spec, err := runtimespec.ReadLaunchSpec(dataDir)
	if err != nil {
		logf("ERROR failed to read launch spec: %v", err)
		return 1
	}

	binPath, args, err := resolveCommand(dataDir, spec)
	if err != nil {
		logf("ERROR %v", err)
		return 1
	}

	uid, gid := parseUIDGID()
	if os.Geteuid() == 0 && uid > 0 {
		ensureDataOwnership(dataDir, binPath, uid, gid)
	}

	cmd := exec.Command(binPath, args...)
	cmd.Dir = dataDir
	cmd.Env = os.Environ()
	configureChildCredentials(cmd, uid, gid)

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		logf("ERROR failed to create stdin pipe: %v", err)
		return 1
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		logf("ERROR failed to create stdout pipe: %v", err)
		return 1
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		logf("ERROR failed to create stderr pipe: %v", err)
		return 1
	}

	var stdinMu sync.Mutex
	writeStdin := func(line string) error {
		if strings.ContainsAny(line, "\r\n\x00") {
			return errors.New("command contains control characters")
		}
		stdinMu.Lock()
		defer stdinMu.Unlock()
		_, werr := io.WriteString(stdinPipe, line+"\n")
		return werr
	}

	startedAt := time.Now()
	if err := cmd.Start(); err != nil {
		logf("ERROR failed to start %s: %v", binPath, err)
		return 1
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var ready atomic.Bool
	var stopRequested atomic.Bool

	agentSpec, aerr := runtimespec.ReadAgentSpec(dataDir)
	if aerr != nil {
		logf("WARN could not read agent spec: %v", aerr)
	}

	var agent *agentClient
	if agentSpec != nil && agentSpec.Enabled && agentSpec.PanelUrl != "" && agentSpec.Token != "" {
		agent = newAgentClient(agentSpec, spec, writeStdin)
		go agent.run(ctx)
	}

	// Forward container stdin to child process so docker attach works as fallback
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			_ = writeStdin(sc.Text())
		}
	}()

	var tpsPending atomic.Int32

	onLine := func(raw string) bool {
		clean := stripANSI(raw)
		if !ready.Load() && isReadyLine(clean) {
			if ready.CompareAndSwap(false, true) && agent != nil {
				agent.send(&agentv1.AgentMessage{
					Payload: &agentv1.AgentMessage_Ready{
						Ready: &agentv1.Ready{StartupSeconds: time.Since(startedAt).Seconds()},
					},
				})
			}
		}
		if spec.Loader == v1.ModLoader_MOD_LOADER_PUMPKIN {
			if tps, mspt, ok := mcconsole.ParsePumpkinTPS(clean); ok {
				if agent != nil {
					agent.send(&agentv1.AgentMessage{
						Payload: &agentv1.AgentMessage_TickSample{
							TickSample: &agentv1.TickSample{
								Tps:     tps,
								MsptAvg: mspt,
								MsptMax: mspt,
							},
						},
					})
				}
				if consumePending(&tpsPending) {
					return true
				}
			}
		}
		if agent != nil {
			if ev := parsePlayerEvent(clean); ev != nil {
				agent.send(&agentv1.AgentMessage{
					Payload: &agentv1.AgentMessage_PlayerEvent{PlayerEvent: ev},
				})
			}
		}
		return false
	}

	var streamWG sync.WaitGroup
	streamWG.Add(2)
	go func() {
		defer streamWG.Done()
		relayOutput(stdoutPipe, os.Stdout, onLine)
	}()
	go func() {
		defer streamWG.Done()
		relayOutput(stderrPipe, os.Stderr, onLine)
	}()

	// Periodically sample process CPU and RSS (and Pumpkin TPS/MSPT) for panel telemetry
	if agent != nil {
		go sampleProcessLoop(ctx, cmd.Process.Pid, agent)
		if spec.Loader == v1.ModLoader_MOD_LOADER_PUMPKIN {
			go samplePumpkinTPSLoop(ctx, &ready, &tpsPending, writeStdin)
		}
	}

	// Forward termination signals gracefully
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		for sig := range sigCh {
			if stopRequested.CompareAndSwap(false, true) {
				if agent != nil {
					agent.send(&agentv1.AgentMessage{
						Payload: &agentv1.AgentMessage_Stopping{Stopping: &agentv1.Stopping{}},
					})
				}
				_ = writeStdin("stop")
			}
			_ = cmd.Process.Signal(sig)
		}
	}()

	waitErr := cmd.Wait()
	streamWG.Wait()
	signal.Stop(sigCh)

	exitCode := 0
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = 1
		}
	}

	wasReady := ready.Load()
	stopped := stopRequested.Load()
	crashed := !stopped && exitCode != 0
	bootFailed := crashed && !wasReady
	exitedAtMs := time.Now().UnixMilli()

	if agent != nil {
		agent.sendAndWaitAck(&agentv1.AgentMessage{
			Payload: &agentv1.AgentMessage_Exited{
				Exited: &agentv1.Exited{
					ExitCode:       int32(exitCode),
					Crashed:        crashed,
					ExitedAtUnixMs: exitedAtMs,
					OomKilled:      exitCode == 137 && !stopped,
					BootFailed:     bootFailed,
					WasReady:       wasReady,
					StopRequested:  stopped,
				},
			},
		}, exitedAtMs, 2*time.Second)
	}

	return exitCode
}

func resolveCommand(dataDir string, spec *v1.LaunchSpec) (string, []string, error) {
	switch spec.Kind {
	case v1.LaunchKind_LAUNCH_KIND_BINARY:
		rel := strings.TrimSpace(spec.Binary)
		if rel == "" {
			return "", nil, errors.New("launch spec missing binary path")
		}
		target, err := safeJoin(dataDir, rel)
		if err != nil {
			return "", nil, err
		}
		return target, append([]string(nil), spec.Args...), nil
	case v1.LaunchKind_LAUNCH_KIND_CUSTOM:
		tokens, err := shellparse.StringToSlice(strings.TrimSpace(spec.Exec))
		if err != nil || len(tokens) == 0 {
			return "", nil, fmt.Errorf("invalid custom launch exec %q", spec.Exec)
		}
		bin := tokens[0]
		if strings.HasPrefix(bin, "./") || !strings.HasPrefix(bin, "/") {
			if candidate, err := safeJoin(dataDir, bin); err == nil {
				if _, statErr := os.Stat(candidate); statErr == nil {
					bin = candidate
				}
			}
		}
		return bin, tokens[1:], nil
	default:
		return "", nil, fmt.Errorf("unsupported launch kind %s for native runtime", spec.Kind)
	}
}

func safeJoin(root, rel string) (string, error) {
	cleanRoot := filepath.Clean(root)
	joined := filepath.Clean(filepath.Join(cleanRoot, filepath.FromSlash(rel)))
	if joined != cleanRoot && !strings.HasPrefix(joined, cleanRoot+string(os.PathSeparator)) {
		return "", fmt.Errorf("binary path %q escapes data directory", rel)
	}
	return joined, nil
}

func parseUIDGID() (int, int) {
	uid, gid := 1000, 1000
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("UID"))); err == nil && v >= 0 {
		uid = v
	}
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("GID"))); err == nil && v >= 0 {
		gid = v
	}
	return uid, gid
}

// Ensures root-created panel files inside /data are writable by the non-root server user
func ensureDataOwnership(dataDir, binPath string, uid, gid int) {
	_ = os.Lchown(dataDir, uid, gid)
	_ = os.Lchown(binPath, uid, gid)
	if entries, err := os.ReadDir(dataDir); err == nil {
		for _, e := range entries {
			p := filepath.Join(dataDir, e.Name())
			_ = os.Lchown(p, uid, gid)
			// Pumpkin reads ops.json and whitelist.json inside data/
			if e.IsDir() && (e.Name() == "data" || e.Name() == "logs" || e.Name() == "plugins") {
				if sub, err := os.ReadDir(p); err == nil {
					for _, se := range sub {
						_ = os.Lchown(filepath.Join(p, se.Name()), uid, gid)
					}
				}
			}
		}
	}
}

func stripANSI(s string) string {
	return ansiPattern.ReplaceAllString(s, "")
}

func isReadyLine(clean string) bool {
	return strings.Contains(clean, "Server is now running.") ||
		(strings.Contains(clean, "Done (") && strings.Contains(clean, "For help, type"))
}

func parsePlayerEvent(clean string) *agentv1.PlayerEvent {
	// Strip optional timestamp / level prefix before matching join/leave text
	msg := strings.TrimSpace(clean)
	if stripped := logPrefixPattern.ReplaceAllString(msg, ""); stripped != msg {
		msg = strings.TrimSpace(stripped)
	} else if idx := strings.LastIndex(msg, "]: "); idx >= 0 {
		msg = strings.TrimSpace(msg[idx+3:])
	}
	if m := joinPattern.FindStringSubmatch(msg); m != nil {
		return &agentv1.PlayerEvent{
			Type:          agentv1.PlayerEventType_PLAYER_EVENT_TYPE_JOIN,
			Player:        m[1],
			PlayersOnline: -1,
		}
	}
	if m := leftPattern.FindStringSubmatch(msg); m != nil {
		return &agentv1.PlayerEvent{
			Type:          agentv1.PlayerEventType_PLAYER_EVENT_TYPE_LEAVE,
			Player:        m[1],
			PlayersOnline: -1,
		}
	}
	return nil
}

func relayOutput(src io.Reader, dst io.Writer, onLine func(string) bool) {
	r := bufio.NewReaderSize(src, 32*1024)
	for {
		line, err := r.ReadString('\n')
		if len(line) > 0 {
			suppress := onLine(strings.TrimRight(line, "\r\n"))
			if !suppress {
				_, _ = io.WriteString(dst, line)
			}
		}
		if err != nil {
			return
		}
	}
}

func consumePending(counter *atomic.Int32) bool {
	for {
		cur := counter.Load()
		if cur <= 0 {
			return false
		}
		if counter.CompareAndSwap(cur, cur-1) {
			return true
		}
	}
}

func samplePumpkinTPSLoop(ctx context.Context, ready *atomic.Bool, pending *atomic.Int32, writeStdin func(string) error) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !ready.Load() {
				continue
			}
			// Keep pending bounded in case a prior probe timed out
			if pending.Load() < 2 {
				pending.Add(1)
			}
			if err := writeStdin("tps"); err != nil {
				consumePending(pending)
			}
		}
	}
}

type agentClient struct {
	spec       *v1.AgentSpec
	launch     *v1.LaunchSpec
	writeStdin func(string) error
	client     agentv1connect.AgentServiceClient
	outCh      chan *agentv1.AgentMessage

	ackMu sync.Mutex
	ackCh map[int64]chan struct{}
}

func newAgentClient(spec *v1.AgentSpec, launch *v1.LaunchSpec, writeStdin func(string) error) *agentClient {
	httpClient := newH2CClient(spec.PanelUrl)
	return &agentClient{
		spec:       spec,
		launch:     launch,
		writeStdin: writeStdin,
		client:     agentv1connect.NewAgentServiceClient(httpClient, spec.PanelUrl),
		outCh:      make(chan *agentv1.AgentMessage, 128),
		ackCh:      make(map[int64]chan struct{}),
	}
}

func newH2CClient(panelURL string) *http.Client {
	if strings.HasPrefix(strings.ToLower(panelURL), "https://") {
		return &http.Client{Transport: &http2.Transport{}}
	}
	return &http.Client{
		Transport: &http2.Transport{
			AllowHTTP: true,
			DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, addr)
			},
		},
	}
}

func (a *agentClient) send(msg *agentv1.AgentMessage) {
	select {
	case a.outCh <- msg:
	default:
		// Drop oldest telemetry when channel is full rather than blocking child output
	}
}

func (a *agentClient) sendAndWaitAck(msg *agentv1.AgentMessage, exitedAtMs int64, timeout time.Duration) {
	ch := make(chan struct{})
	a.ackMu.Lock()
	a.ackCh[exitedAtMs] = ch
	a.ackMu.Unlock()
	defer func() {
		a.ackMu.Lock()
		delete(a.ackCh, exitedAtMs)
		a.ackMu.Unlock()
	}()

	a.send(msg)
	select {
	case <-ch:
	case <-time.After(timeout):
	}
}

func (a *agentClient) run(ctx context.Context) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := a.connectOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			logf("WARN panel agent stream disconnected: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 15*time.Second {
			backoff *= 2
		}
	}
}

func (a *agentClient) connectOnce(ctx context.Context) error {
	stream := a.client.Session(ctx)
	stream.RequestHeader().Set("Authorization", "Bearer "+a.spec.Token)

	hello := &agentv1.AgentMessage{
		Payload: &agentv1.AgentMessage_Hello{
			Hello: &agentv1.Hello{
				ServerId:  a.spec.ServerId,
				Source:    agentv1.HelloSource_HELLO_SOURCE_RUNTIME,
				Version:   runtimeVersion,
				Loader:    protometa.Name(a.launch.Loader),
				McVersion: a.launch.McVersion,
				JavaMajor: 0,
			},
		},
	}
	if err := stream.Send(hello); err != nil {
		return err
	}

	sessCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	recvErr := make(chan error, 1)
	go func() {
		for {
			msg, err := stream.Receive()
			if err != nil {
				recvErr <- err
				return
			}
			a.handlePanelMessage(msg)
		}
	}()

	for {
		select {
		case <-sessCtx.Done():
			_ = stream.CloseRequest()
			return nil
		case err := <-recvErr:
			_ = stream.CloseRequest()
			return err
		case msg := <-a.outCh:
			if err := stream.Send(msg); err != nil {
				_ = stream.CloseRequest()
				return err
			}
		}
	}
}

func (a *agentClient) handlePanelMessage(msg *agentv1.PanelMessage) {
	switch p := msg.GetPayload().(type) {
	case *agentv1.PanelMessage_ConsoleCommand:
		if cmd := strings.TrimSpace(p.ConsoleCommand.GetCommand()); cmd != "" {
			if err := a.writeStdin(cmd); err != nil {
				logf("WARN failed to write console command: %v", err)
			}
		}
	case *agentv1.PanelMessage_ChatMessage:
		line := mcconsole.TellrawCommand(p.ChatMessage.GetSender(), p.ChatMessage.GetMessage())
		if err := a.writeStdin(line); err != nil {
			logf("WARN failed to write chat message: %v", err)
		}
	case *agentv1.PanelMessage_ExitAck:
		ms := p.ExitAck.GetExitedAtUnixMs()
		a.ackMu.Lock()
		if ch, ok := a.ackCh[ms]; ok {
			close(ch)
			delete(a.ackCh, ms)
		}
		a.ackMu.Unlock()
	}
}

func sampleProcessLoop(ctx context.Context, pid int, agent *agentClient) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	prevTicks, prevOK := readProcCPUTicks(pid)
	prevTime := time.Now()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			rssMB := readProcRSSMB(pid)
			ticks, ok := readProcCPUTicks(pid)
			cpuPct := 0.0
			if ok && prevOK {
				elapsed := now.Sub(prevTime).Seconds()
				if elapsed > 0 && ticks >= prevTicks {
					// Linux USER_HZ is 100 ticks/sec
					cpuPct = (float64(ticks-prevTicks) / 100.0 / elapsed) * 100.0
				}
			}
			prevTicks, prevOK = ticks, ok
			prevTime = now

			agent.send(&agentv1.AgentMessage{
				Payload: &agentv1.AgentMessage_ProcSample{
					ProcSample: &agentv1.ProcSample{
						CpuPercent: cpuPct,
						RssMb:      rssMB,
					},
				},
			})
		}
	}
}

func readProcCPUTicks(pid int) (uint64, bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, false
	}
	return parseProcStatTicks(string(data))
}

func parseProcStatTicks(statLine string) (uint64, bool) {
	rparen := strings.LastIndexByte(statLine, ')')
	if rparen < 0 || rparen+2 >= len(statLine) {
		return 0, false
	}
	fields := strings.Fields(statLine[rparen+2:])
	// After ") ", field[11] is utime (14th column) and field[12] is stime (15th column)
	if len(fields) < 13 {
		return 0, false
	}
	utime, err1 := strconv.ParseUint(fields[11], 10, 64)
	stime, err2 := strconv.ParseUint(fields[12], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return utime + stime, true
}

func readProcRSSMB(pid int) float64 {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	return parseProcStatusRSSMB(string(data))
}

func parseProcStatusRSSMB(status string) float64 {
	for _, line := range strings.Split(status, "\n") {
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			if kb, err := strconv.ParseFloat(fields[1], 64); err == nil {
				return kb / 1024.0
			}
		}
	}
	return 0
}
