package herdr

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/kapetan-io/dispatch/internal/treekey"
)

// orcaCreateTimeout bounds a terminal create that no longer follows the launch's context.
const orcaCreateTimeout = time.Minute

func (o *Orca) StartWorker(ctx context.Context, w Worker) (Started, error) {
	program := w.Program
	exe, err := findExecutable(o.env, program)
	if err != nil {
		return Started{}, err
	}
	var started Started
	err = o.withStructure(ctx, func() error {
		gone, err := o.clearTree(ctx, w.Dir)
		if err != nil {
			return err
		}
		argv, session, resumed := program.StartArgv(), program.Session, false
		if resume, ok := program.ResumeArgv(gone.session); ok && !w.FreshLease {
			argv, session, resumed = resume, gone.session, true
		}
		command, err := o.command(w, exe, argv)
		if err != nil {
			return err
		}
		var made struct {
			Terminal struct {
				Handle  string `json:"handle"`
				TabID   string `json:"tabId"`
				PaneKey string `json:"paneKey"`
			} `json:"terminal"`
		}
		// A launch cancelled while the create is in flight would leave a Claude with no record, so
		// the create runs to its own end once begun.
		if err := ctx.Err(); err != nil {
			return err
		}
		createCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), orcaCreateTimeout)
		defer cancel()
		if err := o.call(createCtx, &made, "terminal", "create", "--worktree", "path:"+w.Dir, "--title", w.Label, "--command", command); err != nil {
			return err
		}
		t := made.Terminal
		if err := o.keepWorker(t.Handle, orcaWorker{Tree: w.Dir, Session: session, PaneKey: t.PaneKey, Tab: t.TabID, Resumed: resumed}); err != nil {
			// A terminal with no record is no worker of dispatch's, so it must not outlive the failure,
			// and a close that fails too leaves a Claude running that the error has to name.
			if closeErr := o.closeTerminal(context.WithoutCancel(ctx), t.Handle); closeErr != nil {
				return errors.Join(err, fmt.Errorf("while closing Orca terminal %s, which runs on with no worker record: %w", t.Handle, closeErr))
			}
			return err
		}
		o.clearLost(context.WithoutCancel(ctx), gone)
		started = Started{Pane: t.Handle, Agent: "dw-" + treekey.Digest("dispatch-terminal", w.Dir, 24), Session: session}
		return nil
	})
	return started, err
}

// clearTree checks the tree's worker terminals. It fails with ErrSessionRunning when a Claude runs
// in one, and with *TerminalWithoutAgent when one runs none, because that may be a racing launch
// still loading. It closes the terminals whose program ended.
//
// A terminal Orca no longer lists by its handle was either closed or lost with its program, as to a
// reboot. Orca restores a lost one's pane, with its tab and pane ids, under a new handle and without
// its program; a closed one's pane is gone. clearTree returns a restored worker's session, which the
// caller resumes unless this launch took the lease fresh, as the Herdr app adapter resumes a Claude
// its host lost. A closed worker starts fresh, as under Rex. The unlisted records and the restored
// panes are left for the caller to clear with clearLost once its new worker is recorded. A program
// that ended by itself is never resumed, because a Claude that exited was quit or crashed, and a
// record marked Ended keeps that true across a reboot.
func (o *Orca) clearTree(ctx context.Context, tree string) (lostWorkers, error) {
	records, err := o.workers()
	if err != nil {
		return lostWorkers{}, err
	}
	var mine []string
	for _, handle := range slices.Sorted(maps.Keys(records)) {
		if treekey.Of(records[handle].Tree) == treekey.Of(tree) {
			mine = append(mine, handle)
		}
	}
	if len(mine) == 0 {
		return lostWorkers{}, nil
	}
	terminals, _, err := o.terminals(ctx)
	if err != nil {
		return lostWorkers{}, err
	}
	byPane := map[string]orcaTerminal{}
	for _, t := range terminals {
		byPane[t.paneKey()] = t
	}
	agents, err := o.agents(ctx, tree)
	if err != nil {
		return lostWorkers{}, err
	}
	var loading *TerminalWithoutAgent
	var ended []string
	gone := lostWorkers{panes: map[string]string{}}
	for _, handle := range mine {
		t, listed := terminals[handle]
		if !listed {
			gone.records = append(gone.records, handle)
			restored, ok := byPane[records[handle].PaneKey]
			if !ok {
				continue
			}
			if restored.Connected {
				// Something runs in the restored pane again, so it is the tree's worker or a racing one.
				if _, running := agents[restored.paneKey()]; running {
					return lostWorkers{}, ErrSessionRunning
				}
				if loading == nil {
					loading = &TerminalWithoutAgent{Address: restored.Handle}
				}
				continue
			}
			gone.panes[handle] = restored.Handle
			if gone.session == "" && !records[handle].Ended {
				gone.session = records[handle].Session
			}
			continue
		}
		switch {
		case !t.Connected:
			ended = append(ended, handle)
		default:
			if _, running := agents[t.paneKey()]; running {
				return lostWorkers{}, ErrSessionRunning
			}
			if loading == nil {
				loading = &TerminalWithoutAgent{Address: handle}
			}
		}
	}
	if loading != nil {
		return lostWorkers{}, loading
	}
	for _, handle := range ended {
		if err := o.closeTerminal(ctx, handle); err != nil {
			return lostWorkers{}, err
		}
		if err := o.forgetWorker(handle); err != nil {
			return lostWorkers{}, err
		}
	}
	return gone, nil
}

// lostWorkers is what clearTree found of a tree's workers that Orca no longer lists by handle.
type lostWorkers struct {
	// session is the session to resume, "" when no lost worker whose program still ran left a
	// restored pane.
	session string
	// records are the handles of the lost workers' records.
	records []string
	// panes are the handles Orca restored lost workers' panes under, by the handle of the record.
	panes map[string]string
}

// clearLost closes the restored panes and forgets the lost workers' records, once a new worker is
// recorded. A record whose pane won't close stays, marked Ended so it is never resumed, and the
// next start of the tree closes the pane again. The new worker runs by now, so nothing here fails
// the start.
func (o *Orca) clearLost(ctx context.Context, gone lostWorkers) {
	records, _ := o.workers()
	for _, handle := range gone.records {
		if restored, ok := gone.panes[handle]; ok {
			if err := o.closeTerminal(ctx, restored); err != nil {
				if w, ok := records[handle]; ok {
					w.Ended = true
					_ = o.keepWorker(handle, w)
				}
				continue
			}
		}
		_ = o.forgetWorker(handle)
	}
}

// command is the line Orca types into the terminal's shell. exec makes the terminal end with the
// program, so Orca shows a program that ended as a disconnected terminal and not a shell prompt.
// env sets dispatch's stamps, and PATH is one of them so the worker's shims come first.
func (o *Orca) command(w Worker, exe string, argv []string) (string, error) {
	stamps := map[string]string{
		"PATH":                 strings.Join(append(slices.Clone(w.Program.PathFirst), o.env.Get("PATH")), ":"),
		"AUTONOMOUS_WORKER":    "1",
		"DISPATCH_PLUGIN_ROOT": w.PluginRoot,
	}
	if o.dispatchBin != "" {
		stamps["DISPATCH_BIN"] = o.dispatchBin
	}
	maps.Copy(stamps, w.Program.Env)
	var words []string
	for _, key := range slices.Sorted(maps.Keys(stamps)) {
		words = append(words, key+"="+stamps[key])
	}
	words = append(append(words, exe), argv...)
	line := []string{"exec", "/usr/bin/env"}
	for _, word := range words {
		quoted, err := shellWord(word)
		if err != nil {
			return "", err
		}
		line = append(line, quoted)
	}
	return strings.Join(line, " "), nil
}

// shellWord single-quotes word for the user's login shell, which may be fish. Inside single quotes
// fish still reads a backslash or a quote as an escape and a POSIX shell doesn't, so a word holding
// either is refused rather than passed differently by the two.
func shellWord(word string) (string, error) {
	if strings.ContainsAny(word, `'\`) {
		return "", fmt.Errorf("the worker's command holds %q, and a quote or backslash can't be passed through Orca's shell", word)
	}
	return "'" + word + "'", nil
}

func (o *Orca) Kickoff(ctx context.Context, pane, text string, startup Startup) error {
	w, ok := o.worker(pane)
	if !ok {
		return ErrKickoffUnconfirmed
	}
	return o.workLog.kickoff(ctx, orcaKickoff{o: o, pane: pane, key: w.PaneKey, tree: w.Tree, resumed: w.Resumed, startup: startup}, text, startup)
}

// orcaKickoff gives the kickoff driver Orca's four operations on one terminal. Its send never answers
// started, because Orca can't report delivery to a Claude it did not launch itself.
type orcaKickoff struct {
	o       *Orca
	pane    string
	key     string
	tree    string
	resumed bool
	startup Startup
}

func (k orcaKickoff) read(ctx context.Context) (observed, error) {
	var shown struct {
		Terminal orcaTerminal `json:"terminal"`
	}
	err := k.o.call(ctx, &shown, "terminal", "show", "--terminal", k.pane)
	if orcaGone(err) {
		return observed{}, nil
	}
	if err != nil {
		return observed{}, err
	}
	// A terminal someone closed is gone from Orca, so one still listed but disconnected ended by itself.
	if !shown.Terminal.Connected {
		return observed{Exited: true}, nil
	}
	// The terminal runs nothing but the program, so a live one is the agent even before Orca lists
	// it: Orca learns of Claude from its hooks, which may not run while a startup dialog shows.
	seen := observed{Alive: true, Agent: true, Status: "unknown"}
	agents, err := k.o.agents(ctx, k.tree)
	if err != nil {
		return observed{}, err
	}
	if a, ok := agents[k.key]; ok {
		seen.Status, seen.Turn = a.status(), a.UpdatedAt
	}
	// Orca reads Claude's SessionStart hook as done, and Claude may report it before a startup
	// dialog closes, so a dialog on the screen wins over idle. Only on a fresh start: a resumed
	// Claude repaints its conversation, which may quote a dialog, and its tree's dialogs were
	// answered at its first start.
	if seen.Status == "idle" && !k.resumed && k.dialogShown(ctx) {
		seen.Status = "unknown"
	}
	return seen, nil
}

// dialogShown reports whether the screen shows a startup dialog the kickoff knows how to answer.
func (k orcaKickoff) dialogShown(ctx context.Context) bool {
	screen := k.screen(ctx, 0)
	for _, answer := range k.startup.Answers {
		if answer.shows(screen) {
			return true
		}
	}
	return false
}

// screen is what the terminal shows. Orca reads a rendered screen with no history, so history is
// not used, and a startup dialog already answered and scrolled off is never answered again.
func (k orcaKickoff) screen(ctx context.Context, history int) string {
	var read struct {
		Terminal struct {
			Tail []string `json:"tail"`
		} `json:"terminal"`
	}
	if err := k.o.call(ctx, &read, "terminal", "read", "--terminal", k.pane, "--screen"); err != nil {
		return ""
	}
	return oneLine(strings.Join(read.Terminal.Tail, "\n"))
}

func (k orcaKickoff) press(ctx context.Context, keys []string) {
	var data strings.Builder
	for _, key := range keys {
		data.WriteString(keyBytes(key))
	}
	_ = k.o.call(ctx, nil, "terminal", "send", "--terminal", k.pane, "--text", data.String())
}

// send types text and presses Enter when the status read just before still says status. It
// returns the agent's last report before the text went in, so a later report shows the text ran.
func (k orcaKickoff) send(ctx context.Context, text, status string) (sent, error) {
	before, err := k.read(ctx)
	if err != nil {
		return sent{}, err
	}
	if !before.Alive {
		return sent{}, errors.New("the worker's terminal is gone")
	}
	if !before.Agent || before.Status != status {
		return sent{Outcome: sendNotStarted}, nil
	}
	if err := k.o.call(ctx, nil, "terminal", "send", "--terminal", k.pane, "--text", text, "--enter"); err != nil {
		return sent{}, err
	}
	return sent{Outcome: sendUnknown, Turn: before.Turn}, nil
}
