package herdr_test

// Package exception: this package wraps the orca tool, so every test here is an adapter test of it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kapetan-io/dispatch/internal/environment"
	"github.com/kapetan-io/dispatch/internal/harness"
	"github.com/kapetan-io/dispatch/internal/herdr"
	"github.com/kapetan-io/dispatch/internal/herdrtest"
)

const (
	envOrcaState = "ORCA_STANDIN_STATE"
	orcaSession  = "6f0c1e2a-0000-4000-8000-0000000000b2"
	// trustDialog is the screen Claude shows on its first run in a folder, with the cursor on "No".
	trustDialog = "Do you trust this folder?\n❯ No, exit\n  Yes, I trust this folder"
)

// orcaStandIn keeps what a running Orca holds in a JSON file, so each orca process the adapter
// starts sees the one before it, and a test edits the same state.
type orcaStandIn struct {
	// Down makes every call answer as orca does when no Orca runs.
	Down  bool               `json:"down"`
	Repos []string           `json:"repos"`
	Names map[string]string  `json:"names"`
	Terms []*orcaStandInTerm `json:"terms"`
	Calls []string           `json:"calls"`
	Next  int                `json:"next"`
	// Dialog is what a new terminal running Claude shows before Claude reports to Orca.
	Dialog string `json:"dialog"`
	// TruncatedTerminals makes `terminal list` answer as Orca does when it listed only part of it.
	TruncatedTerminals bool `json:"truncated_terminals"`
	// TruncatedAgents cuts `agent list` short as Orca does on a host with many workspaces, which a
	// list of one tree never is.
	TruncatedAgents bool `json:"truncated_agents"`
	// FailClose makes `terminal close` fail.
	FailClose bool `json:"fail_close"`
	// FailCreate makes `terminal create` fail.
	FailCreate bool `json:"fail_create"`
}

type orcaStandInTerm struct {
	Handle    string            `json:"handle"`
	Tab       string            `json:"tab"`
	Leaf      string            `json:"leaf"`
	Tree      string            `json:"tree"`
	Title     string            `json:"title"`
	Command   string            `json:"command"`
	Connected bool              `json:"connected"`
	Screen    string            `json:"screen"`
	Sends     []string          `json:"sends"`
	Presses   []string          `json:"presses"`
	Agent     *orcaStandInAgent `json:"agent"`
}

type orcaStandInAgent struct {
	State     string  `json:"state"`
	Session   *string `json:"session"`
	UpdatedAt uint64  `json:"updated_at"`
}

func (s orcaStandIn) term(handle string) *orcaStandInTerm {
	for _, t := range s.Terms {
		if t.Handle == handle {
			return t
		}
	}
	return nil
}

// add opens a terminal in tree, in tab when tab is set and else in a new tab.
func (s *orcaStandIn) add(tree, tab, title string) *orcaStandInTerm {
	s.Next++
	if tab == "" {
		tab = fmt.Sprintf("tab-%d", s.Next)
	}
	t := &orcaStandInTerm{Handle: fmt.Sprintf("term_%d", s.Next), Tab: tab, Leaf: fmt.Sprintf("leaf-%d", s.Next), Tree: tree, Title: title, Connected: true}
	s.Terms = append(s.Terms, t)
	return t
}

// reboot does to the terminal what a machine restart does to Orca's: its program is gone, and Orca
// restores its pane, with the same tab and pane ids, under a new handle. It returns the new handle.
func (s *orcaStandIn) reboot(handle string) string {
	t := s.term(handle)
	s.Next++
	t.Handle, t.Connected, t.Agent, t.Screen = fmt.Sprintf("term_%d", s.Next), false, nil, ""
	return t.Handle
}

type orcaStandInError struct{ code, message string }

func (e orcaStandInError) Error() string { return e.message }

// runOrcaStandIn answers `orca <words> [--flag value]... --json` as Orca 1.4 does.
func runOrcaStandIn(path string, args []string) int {
	var result any
	err := withOrcaState(path, func(s *orcaStandIn) error {
		s.Calls = append(s.Calls, strings.Join(args, " "))
		if s.Down {
			return orcaStandInError{"runtime_unavailable", "Could not read Orca runtime metadata"}
		}
		var err error
		result, err = s.serve(args)
		return err
	})
	var refusal orcaStandInError
	if errors.As(err, &refusal) {
		raw, _ := json.Marshal(map[string]any{"ok": false, "error": map[string]any{"code": refusal.code, "message": refusal.message}})
		fmt.Println(string(raw))
		return 1
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	raw, _ := json.Marshal(map[string]any{"ok": true, "result": result})
	fmt.Println(string(raw))
	return 0
}

func withOrcaState(path string, fn func(*orcaStandIn) error) error {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	var state orcaStandIn
	if raw, _ := os.ReadFile(path); len(raw) > 0 {
		if err := json.Unmarshal(raw, &state); err != nil {
			return err
		}
	}
	fnErr := fn(&state)
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err := file.Truncate(0); err != nil {
		return err
	}
	if _, err := file.WriteAt(raw, 0); err != nil {
		return err
	}
	return fnErr
}

// orcaFlags splits an orca command line into its words and flags. A flag Orca takes with no
// value maps to "".
func orcaFlags(args []string) (words []string, flags map[string]string) {
	flags = map[string]string{}
	bare := []string{"--enter", "--tab", "--include-visual-layouts", "--screen", "--json", "--keep-open"}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case !strings.HasPrefix(arg, "--"):
			words = append(words, arg)
		case strings.Contains(arg, "="):
			name, value, _ := strings.Cut(arg, "=")
			flags[name] = value
		case slices.Contains(bare, arg):
			flags[arg] = ""
		case i+1 < len(args):
			flags[arg] = args[i+1]
			i++
		}
	}
	return words, flags
}

func (s *orcaStandIn) serve(args []string) (any, error) {
	words, flags := orcaFlags(args)
	tree := strings.TrimPrefix(flags["--worktree"], "path:")
	handle := flags["--terminal"]
	switch strings.Join(words, " ") {
	case "repo show":
		if !slices.Contains(s.Repos, strings.TrimPrefix(flags["--repo"], "path:")) {
			return nil, orcaStandInError{"repo_not_found", "Repo not found"}
		}
		return map[string]any{"repo": map[string]any{"path": flags["--repo"]}}, nil
	case "repo add":
		s.Repos = append(s.Repos, flags["--path"])
		return map[string]any{"repo": map[string]any{"path": flags["--path"]}}, nil
	case "worktree show":
		return map[string]any{"worktree": map[string]any{"path": tree, "displayName": s.Names[tree]}}, nil
	case "worktree set":
		if s.Names == nil {
			s.Names = map[string]string{}
		}
		s.Names[tree] = flags["--display-name"]
		return map[string]any{"worktree": map[string]any{"path": tree}}, nil
	case "terminal list":
		var terms, tabs []map[string]any
		seen := map[string]bool{}
		for _, t := range s.Terms {
			terms = append(terms, map[string]any{"handle": t.Handle, "tabId": t.Tab, "leafId": t.Leaf, "connected": t.Connected, "title": "zsh"})
			if !seen[t.Tab] {
				seen[t.Tab] = true
				tabs = append(tabs, map[string]any{"tabId": t.Tab, "title": t.Title, "panes": map[string]any{"type": "leaf", "handle": t.Handle}})
			}
		}
		layout := []any{map[string]any{"root": map[string]any{"type": "group", "tabs": tabs}}}
		return map[string]any{"terminals": terms, "visualLayouts": layout, "truncated": s.TruncatedTerminals}, nil
	case "agent list":
		if tree == "" {
			return map[string]any{"agents": s.agents(""), "truncated": s.TruncatedAgents}, nil
		}
		return map[string]any{"agents": s.agents(tree), "truncated": false}, nil
	case "terminal create":
		if s.FailCreate {
			return nil, orcaStandInError{"runtime_error", "create failed"}
		}
		t := s.add(tree, "", flags["--title"])
		t.Command = flags["--command"]
		if strings.Contains(t.Command, "claude") {
			t.Agent = &orcaStandInAgent{State: "done", Session: new("orca-" + t.Handle), UpdatedAt: 1}
			if s.Dialog != "" {
				t.Screen, t.Agent = s.Dialog, &orcaStandInAgent{State: "waiting"}
			}
		}
		return map[string]any{"terminal": map[string]any{"handle": t.Handle, "tabId": t.Tab, "paneKey": t.Tab + ":" + t.Leaf}}, nil
	}
	t := s.term(handle)
	if t == nil {
		return nil, orcaStandInError{"terminal_handle_stale", "Terminal handle is stale"}
	}
	switch strings.Join(words, " ") {
	case "terminal show":
		return map[string]any{"terminal": map[string]any{"handle": t.Handle, "tabId": t.Tab, "leafId": t.Leaf, "connected": t.Connected}}, nil
	case "terminal read":
		return map[string]any{"terminal": map[string]any{"status": "running", "tail": strings.Split(t.Screen, "\n"), "source": "screen"}}, nil
	case "terminal send":
		if _, enter := flags["--enter"]; !enter {
			t.Presses = append(t.Presses, flags["--text"])
			// Any key past the dialog lets Claude start and report to Orca.
			if t.Agent != nil && t.Screen != "❯ " {
				t.Screen = "❯ "
				if t.Agent.Session == nil {
					t.Agent = &orcaStandInAgent{State: "done", Session: new("orca-" + t.Handle), UpdatedAt: 1}
				}
			}
			return map[string]any{"send": map[string]any{"handle": t.Handle}}, nil
		}
		t.Sends = append(t.Sends, flags["--text"])
		if t.Agent != nil && t.Agent.Session != nil {
			t.Agent.State = "working"
			t.Agent.UpdatedAt++
		}
		return map[string]any{"send": map[string]any{"handle": t.Handle}}, nil
	case "terminal rename":
		for _, other := range s.Terms {
			if other.Tab == t.Tab {
				other.Title = flags["--title"]
			}
		}
		return map[string]any{"terminal": map[string]any{"handle": t.Handle}}, nil
	case "terminal close":
		if s.FailClose {
			return nil, orcaStandInError{"runtime_error", "close failed"}
		}
		// Without --tab only the terminal's own pane closes, and Orca drops a tab left with none.
		_, whole := flags["--tab"]
		s.Terms = slices.DeleteFunc(s.Terms, func(other *orcaStandInTerm) bool { return other == t || whole && other.Tab == t.Tab })
		return map[string]any{"close": map[string]any{"handle": t.Handle, "tabId": t.Tab}}, nil
	}
	return nil, fmt.Errorf("the stand-in orca has no answer for %q", args)
}

func (s *orcaStandIn) agents(tree string) []map[string]any {
	var out []map[string]any
	for _, t := range s.Terms {
		if t.Agent == nil || !t.Connected || tree != "" && t.Tree != tree {
			continue
		}
		out = append(out, map[string]any{"orcaSessionId": t.Agent.Session, "kind": "terminal", "agent": "claude", "state": t.Agent.State, "paneKey": t.Tab + ":" + t.Leaf, "updatedAt": t.Agent.UpdatedAt})
	}
	return out
}

// orcaRig is the Orca adapter over the stand-in orca.
type orcaRig struct {
	orca     *herdr.Orca
	state    string
	stateDir string
	program  herdr.Program
}

func newOrcaRig(t *testing.T) *orcaRig {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	bin := t.TempDir()
	require.NoError(t, os.Symlink(exe, filepath.Join(bin, "orca")))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o755))
	state := filepath.Join(t.TempDir(), "orca.json")
	stateDir := t.TempDir()
	// The race detector otherwise holds each stand-in process for a second at exit.
	env := environment.Environment{"PATH=" + bin, envOrcaState + "=" + state, "GORACE=atexit_sleep_ms=0"}
	return &orcaRig{
		state:    state,
		stateDir: stateDir,
		orca:     herdr.NewOrca(stateDir).WithEnv(env).WithKinds("claude").WithDispatchBin("/bin/dispatch").WithPace(time.Millisecond),
		program:  harness.ClaudeCode{}.Program(harness.Start{Model: "sonnet", PluginRoot: "/plugin", Session: orcaSession}),
	}
}

func (r *orcaRig) edit(t *testing.T, fn func(*orcaStandIn)) {
	t.Helper()
	require.NoError(t, withOrcaState(r.state, func(s *orcaStandIn) error { fn(s); return nil }))
}

func (r *orcaRig) held(t *testing.T) (state orcaStandIn) {
	t.Helper()
	r.edit(t, func(s *orcaStandIn) { state = *s })
	return state
}

func (r *orcaRig) term(t *testing.T, handle string) orcaStandInTerm {
	t.Helper()
	got := r.held(t).term(handle)
	require.NotNil(t, got)
	return *got
}

func (r *orcaRig) worker(tree string) herdr.Worker {
	return herdr.Worker{Workspace: tree, Dir: tree, Label: "ENG-1 title", Name: "eng-1", PluginRoot: "/plugin", Program: r.program}
}

// record writes the worker record dispatch keeps for a terminal it started, as StartWorker does.
func (r *orcaRig) record(t *testing.T, term *orcaStandInTerm, session string) {
	t.Helper()
	dir := filepath.Join(r.stateDir, "orca-workers")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	raw, err := json.Marshal(map[string]string{"tree": term.Tree, "session": session, "pane_key": term.Tab + ":" + term.Leaf, "tab": term.Tab})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, term.Handle+".json"), raw, 0o644))
}

// orcaStandInContract sets up the situations the host-neutral scenarios start from as worker
// terminals of the stand-in, each with a worker record.
type orcaStandInContract struct{ rig *orcaRig }

func (c orcaStandInContract) workspace(t *testing.T, label string) herdrtest.Layout {
	t.Helper()
	tree := t.TempDir()
	var term orcaStandInTerm
	c.rig.edit(t, func(s *orcaStandIn) {
		if s.Names == nil {
			s.Names = map[string]string{}
		}
		s.Names[tree] = label
		term = *s.add(tree, "", label)
	})
	c.rig.record(t, &term, "")
	return herdrtest.Layout{Workspace: tree, Tab: term.Tab, Pane: term.Handle}
}

func (c orcaStandInContract) tab(t *testing.T, workspace, label string) herdrtest.Layout {
	t.Helper()
	var term orcaStandInTerm
	c.rig.edit(t, func(s *orcaStandIn) { term = *s.add(workspace, "", label) })
	c.rig.record(t, &term, "")
	return herdrtest.Layout{Workspace: workspace, Tab: term.Tab, Pane: term.Handle}
}

func (c orcaStandInContract) agent(t *testing.T, pane, status string) {
	t.Helper()
	state := map[string]string{"idle": "done", "working": "working", "blocked": "blocked"}[status]
	require.NotEmpty(t, state)
	c.rig.edit(t, func(s *orcaStandIn) {
		s.term(pane).Agent = &orcaStandInAgent{State: state, Session: new("orca-" + pane), UpdatedAt: uint64(time.Now().UnixMilli())}
	})
}

func TestOrcaKeepsTheHostNeutralHerdrContract(t *testing.T) {
	for _, scenario := range herdrtest.Scenarios {
		if scenario.TUIOnly {
			continue
		}
		t.Run(scenario.Name, func(t *testing.T) {
			t.Parallel()
			rig := newOrcaRig(t)
			subject := orcaStandInContract{rig: rig}
			scenario.Run(t, herdrtest.Subject{
				Multiplexer: rig.orca,
				PluginRoot:  "/plugin",
				Program:     rig.program,
				Checkout:    func() (string, string) { return t.TempDir(), t.TempDir() },
				Workspace:   func(label string) herdrtest.Layout { return subject.workspace(t, label) },
				Tab:         func(workspace, label string) herdrtest.Layout { return subject.tab(t, workspace, label) },
				Agent:       func(pane, status string) { subject.agent(t, pane, status) },
			})
		})
	}
}

func TestOrcaStartWorkerRunsClaudeInATerminalOfTheTree(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()

	started, err := r.orca.StartWorker(context.Background(), r.worker(tree))

	require.NoError(t, err)
	assert.Equal(t, orcaSession, started.Session)
	term := r.term(t, started.Pane)
	assert.Equal(t, tree, term.Tree)
	assert.Equal(t, "ENG-1 title", term.Title)
	assert.True(t, strings.HasPrefix(term.Command, "exec /usr/bin/env "))
	for _, word := range []string{"'AUTONOMOUS_WORKER=1'", "'DISPATCH_BIN=/bin/dispatch'", "'DISPATCH_PLUGIN_ROOT=/plugin'", "'--session-id' '" + orcaSession + "'"} {
		assert.Contains(t, term.Command, word)
	}
}

func TestOrcaStartWorkerRefusesATreeThatAClaudeOrALoadingTerminalHolds(t *testing.T) {
	for _, test := range []struct {
		name  string
		agent *orcaStandInAgent
		want  func(t *testing.T, err error)
	}{
		{
			name:  "a Claude runs there",
			agent: &orcaStandInAgent{State: "working", Session: new("orca-1")},
			want:  func(t *testing.T, err error) { require.ErrorIs(t, err, herdr.ErrSessionRunning) },
		},
		{
			name: "a terminal runs no agent yet",
			want: func(t *testing.T, err error) {
				var loading *herdr.TerminalWithoutAgent
				require.ErrorAs(t, err, &loading)
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newOrcaRig(t)
			tree := t.TempDir()
			first, err := r.orca.StartWorker(context.Background(), r.worker(tree))
			require.NoError(t, err)
			r.edit(t, func(s *orcaStandIn) { s.term(first.Pane).Agent = test.agent })

			_, err = r.orca.StartWorker(context.Background(), r.worker(tree))

			test.want(t, err)
			assert.Len(t, r.held(t).Terms, 1)
		})
	}
}

func TestOrcaStartWorkerResumesTheSessionOfATerminalOrcaLost(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	first, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	var restored string
	r.edit(t, func(s *orcaStandIn) { restored = s.reboot(first.Pane) })
	w := r.worker(tree)
	w.Program.Session = "ffffffff-0000-4000-8000-000000000000"

	started, err := r.orca.StartWorker(context.Background(), w)

	require.NoError(t, err)
	assert.NotEqual(t, first.Pane, started.Pane)
	assert.Equal(t, orcaSession, started.Session)
	assert.Contains(t, r.term(t, started.Pane).Command, "'--resume' '"+orcaSession+"'")
	assert.Nil(t, r.held(t).term(restored))
}

// A tab the user closed leaves no pane behind, and its worker starts fresh, as under Rex.
func TestOrcaStartWorkerStartsAFreshSessionAfterTheUserClosedTheWorkersTab(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	_, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) { s.Terms = nil })
	w := r.worker(tree)
	w.Program.Session = "ffffffff-0000-4000-8000-000000000000"

	started, err := r.orca.StartWorker(context.Background(), w)

	require.NoError(t, err)
	assert.Equal(t, w.Program.Session, started.Session)
	assert.NotContains(t, r.term(t, started.Pane).Command, "--resume")
}

func TestOrcaStartWorkerStartsAFreshSessionOnAFreshLease(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	first, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) { s.reboot(first.Pane) })
	w := r.worker(tree)
	w.Program.Session = "ffffffff-0000-4000-8000-000000000000"
	w.FreshLease = true

	started, err := r.orca.StartWorker(context.Background(), w)

	require.NoError(t, err)
	assert.Equal(t, w.Program.Session, started.Session)
	assert.NotContains(t, r.term(t, started.Pane).Command, "--resume")
}

func TestOrcaStartWorkerClosesAndNeverResumesAClaudeThatExited(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	first, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) {
		term := s.term(first.Pane)
		term.Connected, term.Agent = false, nil
	})
	w := r.worker(tree)
	w.Program.Session = "ffffffff-0000-4000-8000-000000000000"

	started, err := r.orca.StartWorker(context.Background(), w)

	require.NoError(t, err)
	assert.Equal(t, w.Program.Session, started.Session)
	assert.Nil(t, r.held(t).term(first.Pane))
	assert.NotContains(t, r.term(t, started.Pane).Command, "--resume")
}

func TestOrcaStartWorkerRefusesAnArgumentOrcasShellCouldMisread(t *testing.T) {
	r := newOrcaRig(t)
	w := r.worker(t.TempDir())
	w.PluginRoot = "/it's/plugin"

	_, err := r.orca.StartWorker(context.Background(), w)

	require.ErrorContains(t, err, "can't be passed through Orca's shell")
	assert.Empty(t, r.held(t).Terms)
}

func TestOrcaAgentAtATerminalDispatchDidNotStartMakesNoOrcaCall(t *testing.T) {
	r := newOrcaRig(t)
	r.edit(t, func(s *orcaStandIn) {
		term := s.add(t.TempDir(), "", "the user's own")
		term.Agent = &orcaStandInAgent{State: "working", Session: new("orca-1")}
	})

	_, ok, err := r.orca.AgentAt(context.Background(), "term_1")

	require.NoError(t, err)
	assert.False(t, ok)
	assert.Empty(t, r.held(t).Calls)
}

func TestOrcaAgentAtGivesTheWorkersSession(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	started, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)

	agent, ok, err := r.orca.AgentAt(context.Background(), started.Pane)

	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, orcaSession, agent.Session)
	assert.Equal(t, tree, agent.WorkspaceID)
	assert.Equal(t, "idle", agent.Status)
}

func TestOrcaReadsAClaudeThatHasNotReportedAsUnknown(t *testing.T) {
	r := newOrcaRig(t)
	r.edit(t, func(s *orcaStandIn) { s.Dialog = trustDialog })
	started, err := r.orca.StartWorker(context.Background(), r.worker(t.TempDir()))
	require.NoError(t, err)

	snap, err := r.orca.Read(context.Background())

	require.NoError(t, err)
	require.Len(t, snap.Agents, 1)
	assert.Equal(t, "unknown", snap.Agents[0].Status)
	assert.Equal(t, started.Pane, snap.Agents[0].PaneID)
}

func TestOrcaFailsEveryCallWhenOrcaIsNotRunning(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	_, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) { s.Down = true })

	_, readErr := r.orca.Read(context.Background())
	_, startErr := r.orca.StartWorker(context.Background(), r.worker(t.TempDir()))
	_, openErr := r.orca.OpenWorkspace(context.Background(), herdr.NewWorkspace{Repo: tree, Path: tree})

	require.ErrorIs(t, readErr, herdr.ErrOrcaNotRunning)
	require.ErrorIs(t, startErr, herdr.ErrOrcaNotRunning)
	require.ErrorIs(t, openErr, herdr.ErrOrcaNotRunning)
	assert.EqualError(t, readErr, "Orca is not running, and dispatch never starts it: open Orca")
}

func TestOrcaOpenWorkspaceRegistersTheRepoOnce(t *testing.T) {
	r := newOrcaRig(t)
	repo, tree := t.TempDir(), t.TempDir()

	id, err := r.orca.OpenWorkspace(context.Background(), herdr.NewWorkspace{Repo: repo, Path: tree, Label: "ENG-1"})
	require.NoError(t, err)
	again, err := r.orca.OpenWorkspace(context.Background(), herdr.NewWorkspace{Repo: repo, Path: tree, Label: "ENG-1"})

	require.NoError(t, err)
	assert.Equal(t, tree, id)
	assert.Equal(t, tree, again)
	assert.Equal(t, []string{repo}, r.held(t).Repos)
}

func TestOrcaShowsTheWorkspaceLabelOnTheTreeAndTheTabLabelOnTheTab(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	started, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	snap, err := r.orca.Read(context.Background())
	require.NoError(t, err)
	require.Len(t, snap.Tabs, 1)

	require.NoError(t, r.orca.RenameWorkspace(context.Background(), tree, "🔴 ENG-1"))
	require.NoError(t, r.orca.RenameTab(context.Background(), snap.Tabs[0].ID, "ENG-1 renamed"))

	snap, err = r.orca.Read(context.Background())
	require.NoError(t, err)
	require.Len(t, snap.Workspaces, 1)
	assert.Equal(t, herdr.Workspace{ID: tree, Label: "🔴 ENG-1", CheckoutPath: tree}, snap.Workspaces[0])
	assert.Equal(t, herdr.Tab{ID: r.term(t, started.Pane).Tab, Label: "ENG-1 renamed", WorkspaceID: tree}, snap.Tabs[0])
}

func TestOrcaLeavesATreeNoWorkerHoldsUnnamed(t *testing.T) {
	r := newOrcaRig(t)

	require.NoError(t, r.orca.RenameWorkspace(context.Background(), t.TempDir(), "🔴 ENG-1"))

	assert.Empty(t, r.held(t).Names)
}

// A design worker closes its own terminal at hand-off and leaves its record, and the tree, which the
// user may open in Orca next, is no longer dispatch's to name.
func TestOrcaLeavesATreeUnnamedOnceItsWorkerClosedItsOwnTerminal(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	started, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) {
		s.Terms = slices.DeleteFunc(s.Terms, func(t *orcaStandInTerm) bool { return t.Handle == started.Pane })
	})

	require.NoError(t, r.orca.RenameWorkspace(context.Background(), tree, "🔴 ENG-1"))

	assert.Empty(t, r.held(t).Names)
}

// After a reboot Orca restores the worker's pane under a new handle, and the tree is still the
// worker's, which the next start resumes.
func TestOrcaNamesATreeWhoseWorkerPaneOrcaRestoredAfterAReboot(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	started, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) { s.reboot(started.Pane) })

	require.NoError(t, r.orca.RenameWorkspace(context.Background(), tree, "🔴 ENG-1"))

	assert.Equal(t, "🔴 ENG-1", r.held(t).Names[tree])
}

func TestOrcaCloseWorkspaceClosesItsWorkersAndClearsTheTreeName(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	_, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	require.NoError(t, r.orca.RenameWorkspace(context.Background(), tree, "🟢 ENG-1"))
	r.edit(t, func(s *orcaStandIn) { s.add(tree, "", "the user's own") })

	require.NoError(t, r.orca.CloseWorkspace(context.Background(), tree))

	held := r.held(t)
	require.Len(t, held.Terms, 1)
	assert.Equal(t, "the user's own", held.Terms[0].Title)
	assert.Empty(t, held.Names[tree])
	snap, err := r.orca.Read(context.Background())
	require.NoError(t, err)
	assert.Empty(t, snap.Workspaces)
}

func TestOrcaKickoffAnswersTheTrustDialogAndTypesTheText(t *testing.T) {
	r := newOrcaRig(t)
	r.edit(t, func(s *orcaStandIn) { s.Dialog = trustDialog })
	started, err := r.orca.StartWorker(context.Background(), r.worker(t.TempDir()))
	require.NoError(t, err)

	require.NoError(t, r.orca.Kickoff(context.Background(), started.Pane, "/dispatch:build ENG-1", r.program.Startup))

	term := r.term(t, started.Pane)
	assert.Equal(t, []string{"\x1b[B"}, term.Presses[:1])
	assert.Equal(t, []string{"/dispatch:build ENG-1"}, term.Sends)
	assert.Equal(t, "working", term.Agent.State)
}

func TestOrcaKickoffReportsAClaudeThatExited(t *testing.T) {
	r := newOrcaRig(t)
	started, err := r.orca.StartWorker(context.Background(), r.worker(t.TempDir()))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) {
		term := s.term(started.Pane)
		term.Connected, term.Agent = false, nil
		term.Screen = "error: unknown option '--bogus'"
	})

	err = r.orca.Kickoff(context.Background(), started.Pane, "/dispatch:build ENG-1", r.program.Startup)

	var exited *herdr.ProgramExited
	require.ErrorAs(t, err, &exited)
	assert.Contains(t, exited.Screen, "unknown option")
}

func TestOrcaStartWorkerLoadsTheDispatchPluginAndPutsItsShimsFirstOnPath(t *testing.T) {
	r := newOrcaRig(t)

	started, err := r.orca.StartWorker(context.Background(), r.worker(t.TempDir()))

	require.NoError(t, err)
	command := r.term(t, started.Pane).Command
	assert.Contains(t, command, "'--plugin-dir' '/plugin'")
	assert.Contains(t, command, "'PATH=/plugin/scripts/shims:")
}

func TestOrcaKickoffAnswersTheBypassPermissionsDialogAndTypesTheText(t *testing.T) {
	r := newOrcaRig(t)
	r.edit(t, func(s *orcaStandIn) {
		s.Dialog = "WARNING: Claude Code running in Bypass Permissions mode\n❯ 1. No, exit\n  2. Yes, I accept"
	})
	started, err := r.orca.StartWorker(context.Background(), r.worker(t.TempDir()))
	require.NoError(t, err)

	require.NoError(t, r.orca.Kickoff(context.Background(), started.Pane, "/dispatch:build ENG-1", r.program.Startup))

	term := r.term(t, started.Pane)
	require.NotEmpty(t, term.Presses)
	assert.Equal(t, "\x1b[B\r", term.Presses[0])
	assert.Equal(t, []string{"/dispatch:build ENG-1"}, term.Sends)
}

// record-stop has one second for the lookup and its report, so a worker's hook costs one orca call.
func TestOrcaAgentAtAWorkerTerminalMakesOneOrcaCall(t *testing.T) {
	r := newOrcaRig(t)
	started, err := r.orca.StartWorker(context.Background(), r.worker(t.TempDir()))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) { s.Calls = nil })

	_, ok, err := r.orca.AgentAt(context.Background(), started.Pane)

	require.NoError(t, err)
	assert.True(t, ok)
	assert.Len(t, r.held(t).Calls, 1)
}

func TestOrcaAgentAtAWorkerTerminalOrcaNoLongerListsFindsNone(t *testing.T) {
	r := newOrcaRig(t)
	started, err := r.orca.StartWorker(context.Background(), r.worker(t.TempDir()))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) { s.Terms = nil })

	_, ok, err := r.orca.AgentAt(context.Background(), started.Pane)

	require.NoError(t, err)
	assert.False(t, ok)
}

// Orca lists 200 terminals unless told otherwise, and a worker cut from a partial list would read as
// lost and get a second Claude resumed on its session.
func TestOrcaStartWorkerRefusesToActOnAPartialList(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	first, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) { s.TruncatedTerminals = true })

	_, err = r.orca.StartWorker(context.Background(), r.worker(tree))

	require.ErrorIs(t, err, herdr.ErrOrcaListIncomplete)
	held := r.held(t)
	assert.Len(t, held.Terms, 1)
	assert.NotNil(t, held.term(first.Pane))
	assert.Contains(t, held.Calls[len(held.Calls)-1], "--limit")
}

// Orca cuts its agent list short on a host with many workspaces and takes no limit, so Read asks
// about each worker's tree instead.
func TestOrcaReadAsksEachTreeWhenOrcaCutsTheAgentListShort(t *testing.T) {
	r := newOrcaRig(t)
	started, err := r.orca.StartWorker(context.Background(), r.worker(t.TempDir()))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) { s.TruncatedAgents = true })

	snap, err := r.orca.Read(context.Background())

	require.NoError(t, err)
	require.Len(t, snap.Agents, 1)
	assert.Equal(t, started.Pane, snap.Agents[0].PaneID)
	assert.Equal(t, "idle", snap.Agents[0].Status)
}

func TestOrcaStartWorkerNamesTheTerminalItCouldNeitherRecordNorClose(t *testing.T) {
	r := newOrcaRig(t)
	// A records directory dispatch can read but not write fails the record after the create.
	require.NoError(t, os.Mkdir(filepath.Join(r.stateDir, "orca-workers"), 0o555))
	r.edit(t, func(s *orcaStandIn) { s.FailClose = true })

	_, err := r.orca.StartWorker(context.Background(), r.worker(t.TempDir()))

	require.ErrorContains(t, err, "term_1")
	require.ErrorContains(t, err, "no worker record")
}

// A resumed Claude repaints its conversation, which may quote a startup dialog, and its tree's
// dialogs were answered at its first start, so the kickoff types without pressing anything.
func TestOrcaKickoffTypesIntoAResumedClaudeWhoseConversationQuotesADialog(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	first, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) {
		s.reboot(first.Pane)
	})
	resumed, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	require.Contains(t, r.term(t, resumed.Pane).Command, "--resume")
	r.edit(t, func(s *orcaStandIn) {
		s.term(resumed.Pane).Screen = "> pick 2. Yes, I accept in the dialog\n❯ "
	})

	require.NoError(t, r.orca.Kickoff(context.Background(), resumed.Pane, "/dispatch:build ENG-1", r.program.Startup))

	term := r.term(t, resumed.Pane)
	assert.Empty(t, term.Presses)
	assert.Equal(t, []string{"/dispatch:build ENG-1"}, term.Sends)
}

func TestOrcaCloseTabLeavesAPaneTheUserSplitIntoTheWorkersTab(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	started, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	var mine string
	r.edit(t, func(s *orcaStandIn) { mine = s.add(tree, s.term(started.Pane).Tab, "the user's own").Handle })

	require.NoError(t, r.orca.CloseTab(context.Background(), r.term(t, mine).Tab))

	held := r.held(t)
	assert.Nil(t, held.term(started.Pane))
	assert.NotNil(t, held.term(mine))
}

// Orca reads Claude's SessionStart as done, so a Claude that reported it before its startup dialog
// closed lists as idle while the dialog still shows.
func TestOrcaKickoffAnswersADialogOrcaAlreadyListsAsIdle(t *testing.T) {
	r := newOrcaRig(t)
	started, err := r.orca.StartWorker(context.Background(), r.worker(t.TempDir()))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) {
		s.term(started.Pane).Screen = "WARNING: Claude Code running in Bypass Permissions mode\n❯ 1. No, exit\n  2. Yes, I accept"
	})

	require.NoError(t, r.orca.Kickoff(context.Background(), started.Pane, "/dispatch:build ENG-1", r.program.Startup))

	term := r.term(t, started.Pane)
	require.NotEmpty(t, term.Presses)
	assert.Equal(t, "\x1b[B\r", term.Presses[0])
	assert.Equal(t, []string{"/dispatch:build ENG-1"}, term.Sends)
}

// Orca cuts its agent list short on a host with many workspaces, so a launch, a hook's lookup and a
// kickoff each ask about their own tree.
func TestOrcaWorksOnAHostWhoseAgentListOrcaCutsShort(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	started, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) { s.TruncatedAgents = true })

	agent, ok, err := r.orca.AgentAt(context.Background(), started.Pane)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "idle", agent.Status)

	require.NoError(t, r.orca.Kickoff(context.Background(), started.Pane, "/dispatch:build ENG-1", r.program.Startup))
	assert.Equal(t, []string{"/dispatch:build ENG-1"}, r.term(t, started.Pane).Sends)

	_, err = r.orca.StartWorker(context.Background(), r.worker(tree))
	require.ErrorIs(t, err, herdr.ErrSessionRunning)
}

// The record of a terminal Orca lost is the only copy of its session, so a start that fails keeps it
// for the next try to resume.
func TestOrcaStartWorkerKeepsTheLostSessionWhenTheCreateFails(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	first, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) {
		s.reboot(first.Pane)
		s.FailCreate = true
	})
	_, err = r.orca.StartWorker(context.Background(), r.worker(tree))
	require.Error(t, err)
	r.edit(t, func(s *orcaStandIn) { s.FailCreate = false })

	started, err := r.orca.StartWorker(context.Background(), r.worker(tree))

	require.NoError(t, err)
	assert.Equal(t, first.Session, started.Session)
	assert.Contains(t, r.term(t, started.Pane).Command, "'--resume' '"+first.Session+"'")
}

// Orca restores the pane of a Claude that had already exited as it restores a running one's, so a
// worker dispatch saw end before the reboot is never resumed.
func TestOrcaStartWorkerNeverResumesAClaudeThatExitedBeforeAReboot(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	first, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) {
		term := s.term(first.Pane)
		term.Connected, term.Agent = false, nil
	})
	_, err = r.orca.Read(context.Background())
	require.NoError(t, err)
	var restored string
	r.edit(t, func(s *orcaStandIn) { restored = s.reboot(first.Pane) })
	w := r.worker(tree)
	w.Program.Session = "ffffffff-0000-4000-8000-000000000000"

	started, err := r.orca.StartWorker(context.Background(), w)

	require.NoError(t, err)
	assert.Equal(t, w.Program.Session, started.Session)
	assert.NotContains(t, r.term(t, started.Pane).Command, "--resume")
	assert.Nil(t, r.held(t).term(restored))
}

// After a reboot the worker's record names a handle Orca no longer lists, so closing the tree
// closes the pane Orca restored it to.
func TestOrcaCloseWorkspaceClosesThePaneOrcaRestoredAfterAReboot(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	first, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	r.edit(t, func(s *orcaStandIn) { s.reboot(first.Pane) })

	require.NoError(t, r.orca.CloseWorkspace(context.Background(), tree))

	assert.Empty(t, r.held(t).Terms)
	started, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	assert.NotContains(t, r.term(t, started.Pane).Command, "--resume")
}

// A restored pane that won't close keeps its record, so a later start closes it, and never
// resumes it, since its session lives on in the worker that resumed it.
func TestOrcaStartWorkerClosesARestoredPaneThatWouldNotCloseOnTheNextStart(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	first, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	var restored string
	r.edit(t, func(s *orcaStandIn) {
		restored = s.reboot(first.Pane)
		s.FailClose = true
	})
	resumed, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	require.NotNil(t, r.held(t).term(restored))
	r.edit(t, func(s *orcaStandIn) {
		s.FailClose = false
		term := s.term(resumed.Pane)
		term.Connected, term.Agent = false, nil
	})
	w := r.worker(tree)
	w.Program.Session = "ffffffff-0000-4000-8000-000000000000"

	started, err := r.orca.StartWorker(context.Background(), w)

	require.NoError(t, err)
	assert.Equal(t, w.Program.Session, started.Session)
	assert.Nil(t, r.held(t).term(restored))
}

func TestOrcaStartWorkerRefusesATreeWhosePaneOrcaRestoredRunsAgain(t *testing.T) {
	for _, test := range []struct {
		name  string
		agent *orcaStandInAgent
		want  func(t *testing.T, err error)
	}{
		{
			name:  "a Claude runs there",
			agent: &orcaStandInAgent{State: "working", Session: new("orca-1")},
			want:  func(t *testing.T, err error) { require.ErrorIs(t, err, herdr.ErrSessionRunning) },
		},
		{
			name: "it runs no agent yet",
			want: func(t *testing.T, err error) {
				var loading *herdr.TerminalWithoutAgent
				require.ErrorAs(t, err, &loading)
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newOrcaRig(t)
			tree := t.TempDir()
			first, err := r.orca.StartWorker(context.Background(), r.worker(tree))
			require.NoError(t, err)
			r.edit(t, func(s *orcaStandIn) {
				term := s.term(s.reboot(first.Pane))
				term.Connected, term.Agent = true, test.agent
			})

			_, err = r.orca.StartWorker(context.Background(), r.worker(tree))

			test.want(t, err)
			assert.Len(t, r.held(t).Terms, 1)
		})
	}
}

// A restored pane that runs a program again was started by someone other than dispatch, so closing
// the tree leaves it open and drops only the worker's record.
func TestOrcaCloseWorkspaceLeavesARestoredPaneThatRunsAgain(t *testing.T) {
	r := newOrcaRig(t)
	tree := t.TempDir()
	first, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	var restored string
	r.edit(t, func(s *orcaStandIn) {
		restored = s.reboot(first.Pane)
		s.term(restored).Connected = true
	})

	require.NoError(t, r.orca.CloseWorkspace(context.Background(), tree))

	require.NotNil(t, r.held(t).term(restored))
	started, err := r.orca.StartWorker(context.Background(), r.worker(tree))
	require.NoError(t, err)
	assert.NotContains(t, r.term(t, started.Pane).Command, "--resume")
}
