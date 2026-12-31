package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caveman-ai/blocks/internal/blockfile"
	"github.com/caveman-ai/blocks/internal/hook"
	"github.com/caveman-ai/blocks/internal/hook/dialect/agy"
	"github.com/caveman-ai/blocks/internal/hook/dialect/claude"
	"github.com/caveman-ai/blocks/internal/hook/dialect/cursor"
	"github.com/caveman-ai/blocks/internal/hook/dialect/generic"
	"github.com/caveman-ai/blocks/internal/hook/protocol"
	"github.com/caveman-ai/blocks/internal/promote"
	"github.com/caveman-ai/blocks/internal/repo"
	"github.com/caveman-ai/blocks/internal/stats"
	"github.com/caveman-ai/blocks/internal/telemetry"
	"github.com/spf13/cobra"
)

func hookCmd() *cobra.Command {
	var harness, phase string
	c := &cobra.Command{
		Use:   "hook --harness <claude|codex|cursor|agy|generic> [--phase pre|post]",
		Short: "Entry point the harness calls on every shell command; always exits 0.",
		// The hook must never fail a session: stray arguments and unknown flags are ignored.
		Args:               cobra.ArbitraryArgs,
		FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
		Run: func(c *cobra.Command, _ []string) {
			out := c.OutOrStdout()
			var once sync.Once
			answer := func(b []byte) { once.Do(func() { out.Write(b) }) }
			var agySent atomic.Bool
			// The watchdog answers empty and exits 0 when stdin never closes or a decision runs long.
			go func() {
				time.Sleep(hookDeadline)
				if agySent.Load() {
					answer(emptyAnswer("agy", phase))
				}
				answer(emptyAnswer(harness, phase))
				os.Exit(0)
			}()
			stdin, _ := io.ReadAll(io.LimitReader(os.Stdin, hookMaxInput))
			speaks := harness
			// agy imports the Claude Code plugin, whose command says claude, and denies on its answers.
			if harness == "claude" && agy.Sent(stdin) {
				agySent.Store(true)
				speaks = "agy"
			}
			b, sendable := hookAnswer(speaks, phase, stdin, time.Now)
			answer(b)
			// The answer is written. The rest finishes after it or is abandoned when the watchdog
			// exits: telemetry's once-a-day flush, and a daily prune started by hookAnswer.
			if sendable {
				hookFlush()
			}
			hookBackground.Wait()
		},
	}
	c.Flags().StringVar(&harness, "harness", "generic", "dialect of the calling harness")
	c.Flags().StringVar(&phase, "phase", "", "pre or post, for harnesses whose payload does not say")
	return c
}

// Bounds on one hook process. A payload over hookMaxInput is cut and fails to parse: empty answer.
// hookMaxFiles bounds the .blocks/*.py headers one call reads, whatever index_max says.
//
// ponytail: past hookMaxFiles files (sorted by name) a block's provenance no longer silences rule 9;
// such a repo is far over index_max and sync already refuses it.
const (
	hookDeadline = 2 * time.Second
	hookMaxInput = 1 << 20
	hookMaxFiles = 200
)

// hookBackground tracks the daily state-dir prune the hook starts; it never delays the answer.
var hookBackground sync.WaitGroup

type dialect struct {
	parse  func([]byte) (protocol.Request, error)
	render func(protocol.Response, string) ([]byte, error)
}

var dialects = map[string]dialect{
	"claude":  {claude.Parse, claude.Render},
	"codex":   {claude.Parse, claude.Render},
	"cursor":  {cursor.Parse, cursor.Render},
	"agy":     {agy.Parse, agy.Render},
	"generic": {generic.Parse, generic.Render},
}

// emptyAnswer is the dialect's allow-with-no-hint answer, "{}" for an unknown harness.
func emptyAnswer(harness, phase string) []byte {
	d, ok := dialects[harness]
	if !ok {
		return []byte("{}\n")
	}
	if phase == "" {
		phase = hook.PhasePre
	}
	return render(d, protocol.Allow(""), phase)
}

// hookObserve is run on a pre-run call inside a repo before the hook counts anything: it reads the
// saved choice and marks the day when a switch or a choice has telemetry off (docs/TELEMETRY.md), so
// even a hook that is killed cannot leave an off day unmarked. It reports whether a flush may be
// started and never fails the hook.
func hookObserve() (sendable bool) {
	defer func() {
		if recover() != nil {
			sendable = false
		}
	}()
	return observeTelemetry(true).Sendable
}

// hookFlush starts the detached flush at most once per 24 hours, after the answer is written. The
// hook itself opens no connection.
func hookFlush() {
	defer func() { _ = recover() }()
	if o := telemetryOptions(); telemetry.TouchAttempt(o.Base, o.Now()) {
		spawnTelemetry(nil)
	}
}

// hookAnswer turns one harness payload into the harness's answer. Every failure, panics included,
// becomes the dialect's empty answer; internal errors go to <stateDir>/hook.log. sendable reports a
// pre-run call inside a repo with telemetry on: the caller may start the daily flush.
func hookAnswer(harness, phase string, stdin []byte, now func() time.Time) (out []byte, sendable bool) {
	d, ok := dialects[harness]
	if !ok {
		return []byte("{}\n"), false
	}
	if phase == "" {
		phase = hook.PhasePre
	}
	stateDir := ""
	defer func() {
		if r := recover(); r != nil {
			hookLog(stateDir, fmt.Errorf("H001 panic: %v", r), now())
			out = render(d, protocol.Allow(""), phase)
		}
	}()

	req, err := d.parse(stdin)
	if err != nil {
		return render(d, protocol.Allow(""), phase), false
	}
	if req.Phase == "" {
		req.Phase = phase
	}
	phase = req.Phase
	if req.Cwd == "" {
		req.Cwd, _ = os.Getwd()
	}
	// Rule 1 and its 5 ms budget: nothing else is loaded outside a repo.
	root, ok := repo.FindRoot(req.Cwd)
	if !ok {
		return render(d, protocol.Allow(""), phase), false
	}
	if stateDir, err = repo.StateDir(root); err != nil {
		return render(d, protocol.Allow(""), phase), false
	}
	cfg := hook.Config{RepoRoot: root, StateDir: stateDir}
	if req.Phase == hook.PhasePre { // post only replays the cache (rule 0)
		cfg = hookConfig(root, stateDir, now)
		if repo.PruneDue(stateDir, now()) {
			hookBackground.Add(1)
			go func() {
				defer hookBackground.Done()
				repo.Prune(stateDir, now())
			}()
		}
		sendable = hookObserve()
	}
	deps := hook.DefaultDeps(stateDir)
	deps.Log = func(err error) { hookLog(stateDir, err, now()) }
	dec := hook.Decide(cfg, hook.Input{Phase: req.Phase, Command: req.Command, Cwd: req.Cwd, Session: req.Session, CallID: req.CallID}, deps)
	for _, e := range dec.Events {
		if err := stats.Append(stateDir, stats.Event{TS: e.TS, Session: e.Session, Harness: harness, Kind: e.Kind, Block: e.Block, FP: e.FP, OK: e.OK, Lines: e.Lines, Bytes: e.Bytes}); err != nil {
			hookLog(stateDir, err, now())
		}
	}
	return render(d, protocol.Allow(dec.Hint), phase), sendable
}

// hookConfig builds the engine's view of the repo: indexed blocks with compiled patterns, the fps
// that blocks' provenance covers, and config.toml's hint switch. A bad config.toml means defaults.
//
// It reads block headers only, never fixtures, so a repo's size cannot slow the hook: at most
// hookMaxFiles .blocks/*.py files in name order, each a regular file of at most
// blockfile.HeaderMax bytes read through its header, stopping once index_max blocks are indexed.
// Without fixtures there is no content hash, so "indexed" is approximated as a non-empty
// [stamp].verified and an empty state: a block edited since its last verify still hints until sync
// or verify catches it. The runner checks the real hash before running anything. A stamped header
// that fails blockfile.Validate is skipped and logged once: its name and params never reach a hint.
func hookConfig(root, stateDir string, now func() time.Time) hook.Config {
	conf, err := repo.LoadConfig(root)
	if err != nil {
		hookLog(stateDir, err, now())
		conf = repo.DefaultConfig()
	}
	cfg := hook.Config{RepoRoot: root, StateDir: stateDir, HintEnabled: conf.Hint, Now: now}
	paths, _ := filepath.Glob(filepath.Join(root, ".blocks", "*.py")) // sorted, like sync
	if len(paths) > hookMaxFiles {
		paths = paths[:hookMaxFiles]
	}
	var bs []*blockfile.Block
	logged := false
	for _, p := range paths {
		if len(cfg.Blocks) >= conf.IndexMax {
			break
		}
		b, err := blockfile.LoadHeader(p)
		if err != nil {
			continue
		}
		bs = append(bs, b)
		if s := b.Header.Stamp; s == nil || s.Verified == "" || s.State != "" {
			continue
		}
		if err := blockfile.Validate(b); err != nil {
			if !logged {
				hookLog(stateDir, fmt.Errorf("H002 %s not loaded: %v", filepath.Base(p), err), now())
				logged = true
			}
			continue
		}
		cfg.Blocks = append(cfg.Blocks, hook.BlockInfo{Name: b.Header.Name, Effects: string(b.Header.Effects),
			Matches: compile(b), Hint: blockfile.CallHint(b)})
	}
	cfg.CoveredFPs = promote.Covered(bs)
	return cfg
}

func render(d dialect, resp protocol.Response, phase string) []byte {
	b, err := d.render(resp, phase)
	if err != nil {
		return []byte("{}\n")
	}
	return append(b, '\n')
}

// hookLog appends one line to <stateDir>/hook.log, at most one per minute, never through a symlink.
func hookLog(stateDir string, err error, now time.Time) {
	if stateDir == "" {
		return
	}
	p := filepath.Join(stateDir, "hook.log")
	if fi, e := os.Lstat(p); e == nil && now.Sub(fi.ModTime()) < time.Minute {
		return
	}
	f, e := os.OpenFile(p, os.O_WRONLY|os.O_APPEND|os.O_CREATE|repo.NoFollow, 0o600)
	if e != nil {
		return
	}
	fmt.Fprintf(f, "%s %s\n", now.UTC().Format(time.RFC3339), oneLine(err.Error()))
	f.Close()
}
