package herdr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/kapetan-io/dispatch/internal/environment"
	"github.com/kapetan-io/dispatch/internal/lock"
	"github.com/kapetan-io/dispatch/internal/treekey"
)

// Orca is the Multiplexer that drives a running Orca app through the orca command. Each worker is a
// terminal Orca runs in the tree's worktree, and Orca never starts or stops from here.
//
// The port's words map onto Orca like this. A workspace is the Orca worktree of the tree, with the
// tree path as its id. A tab is the terminal's tab, with Orca's tab id. A pane is the terminal,
// with its handle. Which terminals are workers, and on which session, is kept in dispatch's state
// dir, because Orca has nowhere to keep it.
type Orca struct {
	workLog
	stateDir    string
	env         environment.Environment
	dispatchBin string
	kinds       []string

	mu  sync.Mutex
	bin string
}

// NewOrca returns a Multiplexer for Orca that keeps its worker records and its structure lock,
// orca.lock, in stateDir.
func NewOrca(stateDir string) *Orca {
	return &Orca{stateDir: stateDir, workLog: newWorkLog()}
}

// WithEnv runs orca, and finds it, with env instead of the process's environment. ORCA_USER_DATA_PATH
// in env picks which Orca profile it reaches.
func (o *Orca) WithEnv(env environment.Environment) *Orca {
	o.env = env
	return o
}

// WithDispatchBin names the dispatch binary stamped as a started worker's DISPATCH_BIN.
func (o *Orca) WithDispatchBin(bin string) *Orca {
	o.dispatchBin = bin
	return o
}

// WithKinds names the agents Orca reports that may hold a session. Unset, Orca finds none.
func (o *Orca) WithKinds(kinds ...string) *Orca {
	o.kinds = kinds
	return o
}

// WithPace sets the unit of waiting between polls while a worker starts. The default is 1s.
func (o *Orca) WithPace(d time.Duration) *Orca {
	if d > 0 {
		o.pace = d
	}
	return o
}

// WithTrace appends what Kickoff sees to the file at path.
func (o *Orca) WithTrace(path string) *Orca {
	o.trace = path
	return o
}

// WithProgress sends a line to w for each wait and failure while a worker starts.
func (o *Orca) WithProgress(w io.Writer) *Orca {
	if w != nil {
		o.progress = w
	}
	return o
}

var _ Multiplexer = (*Orca)(nil)

func (o *Orca) Name() string { return "Orca" }

// orcaTerminal is a terminal as `orca terminal list` and `orca terminal show` report it.
type orcaTerminal struct {
	Handle string `json:"handle"`
	TabID  string `json:"tabId"`
	LeafID string `json:"leafId"`
	// Connected is false once the terminal's program has ended. Orca keeps no exit status for it.
	Connected bool `json:"connected"`
}

// paneKey is the key `orca agent list` names the terminal's agent by.
func (t orcaTerminal) paneKey() string { return t.TabID + ":" + t.LeafID }

// orcaAgent is an agent as `orca agent list` reports it.
type orcaAgent struct {
	// SessionID is Orca's own id for the agent, null until the agent first reports to Orca.
	SessionID *string `json:"orcaSessionId"`
	Agent     string  `json:"agent"`
	State     string  `json:"state"`
	PaneKey   string  `json:"paneKey"`
	UpdatedAt uint64  `json:"updatedAt"`
}

// status is the five words the rest of dispatch reads. Orca's done is an agent at its prompt
// whether or not it ran a turn, which is idle. Its waiting and blocked both mean the agent needs a
// person. An agent that has not reported to Orca yet, as Claude at a startup dialog, is unknown,
// because idle would let the kickoff type into the dialog.
func (a orcaAgent) status() string {
	if a.SessionID == nil {
		return "unknown"
	}
	switch a.State {
	case "working":
		return "working"
	case "done":
		return "idle"
	case "blocked", "waiting":
		return "blocked"
	}
	return "unknown"
}

// orcaListLimit lifts Orca's default cap of 200 terminals, so a worker's terminal is never cut from
// the list and taken for one Orca lost.
const orcaListLimit = "100000"

// ErrOrcaListIncomplete is returned when Orca answers with part of a list. Acting on part of one
// would take a running worker for a lost one and start a second Claude on its session.
var ErrOrcaListIncomplete = errors.New("Orca listed only some of its terminals or agents")

// terminals lists every terminal Orca runs, by handle, and the title of every tab.
func (o *Orca) terminals(ctx context.Context) (map[string]orcaTerminal, map[string]string, error) {
	var list struct {
		Terminals []orcaTerminal `json:"terminals"`
		Layouts   []struct {
			Root map[string]any `json:"root"`
		} `json:"visualLayouts"`
		Truncated bool `json:"truncated"`
	}
	if err := o.call(ctx, &list, "terminal", "list", "--include-visual-layouts", "--limit", orcaListLimit); err != nil {
		return nil, nil, err
	}
	if list.Truncated {
		return nil, nil, ErrOrcaListIncomplete
	}
	terminals := map[string]orcaTerminal{}
	for _, t := range list.Terminals {
		terminals[t.Handle] = t
	}
	titles := map[string]string{}
	for _, l := range list.Layouts {
		tabTitles(l.Root, titles)
	}
	return terminals, titles, nil
}

// tabTitles collects the title of each tab in a layout. The tab title is the one the window shows
// and `orca terminal rename` sets; a terminal's own title is its pane's.
func tabTitles(node any, titles map[string]string) {
	switch n := node.(type) {
	case map[string]any:
		if tabs, ok := n["tabs"].([]any); ok {
			for _, tab := range tabs {
				if t, ok := tab.(map[string]any); ok {
					id, _ := t["tabId"].(string)
					title, _ := t["title"].(string)
					if id != "" {
						titles[id] = title
					}
				}
			}
		}
		for _, child := range n {
			tabTitles(child, titles)
		}
	case []any:
		for _, child := range n {
			tabTitles(child, titles)
		}
	}
}

// agents lists the agents Orca reports in tree, or in every tree when tree is "", by pane key,
// keeping only the kinds dispatch runs. Orca cuts the full list short on a host with many
// workspaces and has no limit to lift, so a question about one tree asks about that tree alone.
func (o *Orca) agents(ctx context.Context, tree string) (map[string]orcaAgent, error) {
	var list struct {
		Agents    []orcaAgent `json:"agents"`
		Truncated bool        `json:"truncated"`
	}
	args := []string{"agent", "list"}
	if tree != "" {
		args = append(args, "--worktree", "path:"+tree)
	}
	if err := o.call(ctx, &list, args...); err != nil {
		return nil, err
	}
	if list.Truncated {
		return nil, ErrOrcaListIncomplete
	}
	out := map[string]orcaAgent{}
	for _, a := range list.Agents {
		if slices.Contains(o.kinds, a.Agent) && a.PaneKey != "" {
			out[a.PaneKey] = a
		}
	}
	return out, nil
}

// agentsByTree asks Orca for the agents of each tree where a worker's terminal still runs, one call
// per tree. A record whose terminal is gone has no agent to find, and its tree may be gone too.
func (o *Orca) agentsByTree(ctx context.Context, records map[string]orcaWorker, terminals map[string]orcaTerminal) (map[string]orcaAgent, error) {
	out := map[string]orcaAgent{}
	asked := map[string]bool{}
	for handle, w := range records {
		if t, listed := terminals[handle]; !listed || !t.Connected || asked[treekey.Of(w.Tree)] {
			continue
		}
		asked[treekey.Of(w.Tree)] = true
		agents, err := o.agents(ctx, w.Tree)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, agents)
	}
	return out, nil
}

// workspaceLabel is the display name Orca shows for the tree, or "" when Orca can't say.
func (o *Orca) workspaceLabel(ctx context.Context, tree string) string {
	var shown struct {
		Worktree struct {
			DisplayName string `json:"displayName"`
		} `json:"worktree"`
	}
	if err := o.call(ctx, &shown, "worktree", "show", "--worktree", "path:"+tree); err != nil {
		return ""
	}
	return shown.Worktree.DisplayName
}

func (o *Orca) Read(ctx context.Context) (Snapshot, error) {
	records, err := o.workers()
	if err != nil {
		return Snapshot{}, err
	}
	if len(records) == 0 {
		return Snapshot{}, nil
	}
	terminals, titles, err := o.terminals(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	agents, err := o.agents(ctx, "")
	if errors.Is(err, ErrOrcaListIncomplete) {
		agents, err = o.agentsByTree(ctx, records, terminals)
	}
	if err != nil {
		return Snapshot{}, err
	}
	var s Snapshot
	spaces, tabs := map[string]bool{}, map[string]bool{}
	for _, handle := range slices.Sorted(maps.Keys(records)) {
		w := records[handle]
		t, listed := terminals[handle]
		if !listed {
			continue
		}
		if !spaces[w.Tree] {
			spaces[w.Tree] = true
			s.Workspaces = append(s.Workspaces, Workspace{ID: w.Tree, Label: o.workspaceLabel(ctx, w.Tree), CheckoutPath: w.Tree})
		}
		if !tabs[t.TabID] {
			tabs[t.TabID] = true
			s.Tabs = append(s.Tabs, Tab{ID: t.TabID, Label: titles[t.TabID], WorkspaceID: w.Tree})
		}
		// Orca keeps the tab of a terminal whose program ended, so the loop sees an agent-less tab
		// there and can close it.
		if !t.Connected {
			if !w.Ended {
				o.markEnded(handle)
			}
			continue
		}
		s.Panes = append(s.Panes, Pane{ID: handle, TabID: t.TabID, WorkspaceID: w.Tree})
		if a, ok := agents[t.paneKey()]; ok {
			s.Agents = append(s.Agents, Agent{Kind: a.Agent, Status: a.status(), PaneID: handle, TabID: t.TabID, WorkspaceID: w.Tree, Session: w.Session})
		}
	}
	return s, nil
}

// AgentAt costs one orca call for a terminal that dispatch started, and none for any other, because
// the hooks that ask run in every Claude session on the machine.
func (o *Orca) AgentAt(ctx context.Context, pane string) (Agent, bool, error) {
	w, ok := o.worker(pane)
	if !ok {
		return Agent{}, false, nil
	}
	agents, err := o.agents(ctx, w.Tree)
	if err != nil {
		return Agent{}, false, err
	}
	a, ok := agents[w.PaneKey]
	if !ok {
		return Agent{}, false, nil
	}
	return Agent{Kind: a.Agent, Status: a.status(), PaneID: pane, TabID: w.Tab, WorkspaceID: w.Tree, Session: w.Session}, true, nil
}

// OpenWorkspace registers the repo with Orca when Orca lacks it, because a tree of an unregistered
// repo takes no terminal, and returns the tree as the workspace id.
func (o *Orca) OpenWorkspace(ctx context.Context, w NewWorkspace) (string, error) {
	err := o.call(ctx, nil, "repo", "show", "--repo", "path:"+w.Repo)
	if orcaGone(err) {
		err = o.call(ctx, nil, "repo", "add", "--path", w.Repo)
	}
	if err != nil {
		return "", err
	}
	return w.Path, nil
}

// lockPath is the structure lock's file, which every start and close of a worker terminal holds.
func (o *Orca) lockPath() string { return filepath.Join(o.stateDir, "orca.lock") }

// withStructure runs fn holding the structure lock that every start and close of a worker
// terminal takes, because Orca can't refuse a second terminal for a tree.
func (o *Orca) withStructure(ctx context.Context, fn func() error) error {
	if err := os.MkdirAll(o.stateDir, 0o755); err != nil {
		return fmt.Errorf("while creating the state directory for orca.lock: %w", err)
	}
	held, err := lock.Wait(ctx, o.lockPath())
	if err != nil {
		return err
	}
	defer func() { _ = held.Release() }()
	return fn()
}

// RenameWorkspace sets the display name Orca shows for the tree. A tree no worker of dispatch's
// still holds, or whose records or terminals can't be read in full, keeps its name, so a worktree
// the user opened in Orca is never relabeled.
func (o *Orca) RenameWorkspace(ctx context.Context, id, label string) error {
	if !o.holds(ctx, id) {
		return nil
	}
	err := o.call(ctx, nil, "worktree", "set", "--worktree", "path:"+id, "--display-name", label)
	if orcaGone(err) {
		return nil
	}
	return err
}

// holds reports whether a worker of dispatch's holds tree, compared as treekey.Of does: a record
// names the tree, and Orca lists its terminal, or the pane Orca restored it to after a reboot. A
// record whose pane is gone, as a design worker leaves when it closes its own terminal, holds
// nothing.
func (o *Orca) holds(ctx context.Context, tree string) bool {
	records, err := o.workers()
	if err != nil {
		return false
	}
	var terminals map[string]orcaTerminal
	panes := map[string]bool{}
	for handle, w := range records {
		if treekey.Of(w.Tree) != treekey.Of(tree) {
			continue
		}
		if terminals == nil {
			if terminals, _, err = o.terminals(ctx); err != nil {
				return false
			}
			for _, t := range terminals {
				panes[t.paneKey()] = true
			}
		}
		if _, listed := terminals[handle]; listed || panes[w.PaneKey] {
			return true
		}
	}
	return false
}

// RenameTab sets the title of a worker's tab. A tab no worker holds is left alone.
func (o *Orca) RenameTab(ctx context.Context, id, label string) error {
	records, err := o.workers()
	if err != nil {
		return err
	}
	for _, handle := range slices.Sorted(maps.Keys(records)) {
		if records[handle].Tab != id {
			continue
		}
		err := o.call(ctx, nil, "terminal", "rename", "--terminal", handle, "--title", label)
		if orcaGone(err) {
			continue
		}
		return err
	}
	return nil
}

// CloseWorkspace closes every worker terminal on the tree and returns the tree's display name to
// Orca's own, so a tree back in the pool shows no ticket. Terminals the user opened there are left alone.
func (o *Orca) CloseWorkspace(ctx context.Context, id string) error {
	return o.withStructure(ctx, func() error {
		closed, err := o.closeWorkers(ctx, func(w orcaWorker) bool { return treekey.Of(w.Tree) == treekey.Of(id) })
		if err != nil || !closed {
			return err
		}
		err = o.call(ctx, nil, "worktree", "set", "--worktree", "path:"+id, "--display-name=")
		if orcaGone(err) {
			return nil
		}
		return err
	})
}

func (o *Orca) CloseTab(ctx context.Context, id string) error {
	return o.withStructure(ctx, func() error {
		_, err := o.closeWorkers(ctx, func(w orcaWorker) bool { return w.Tab == id })
		return err
	})
}

// closeWorkers closes each worker terminal that matches and forgets its record. A terminal Orca no
// longer lists by its handle is closed as the pane Orca restored it to after a reboot, when nothing
// runs there, and counts as closed when there is none. It reports whether any record matched.
func (o *Orca) closeWorkers(ctx context.Context, match func(orcaWorker) bool) (bool, error) {
	records, err := o.workers()
	if err != nil {
		return false, err
	}
	var errs []error
	var panes map[string]orcaTerminal
	matched := false
	for _, handle := range slices.Sorted(maps.Keys(records)) {
		w := records[handle]
		if !match(w) {
			continue
		}
		matched = true
		closed, err := o.closeListed(ctx, handle)
		if err == nil && !closed {
			if panes == nil {
				if panes, err = o.terminalsByPane(ctx); err != nil {
					errs = append(errs, err)
					continue
				}
			}
			// A restored pane that runs a program again was started by someone other than
			// dispatch, as clearTree also takes it, so only the record goes.
			if restored, ok := panes[w.PaneKey]; ok && !restored.Connected {
				_, err = o.closeListed(ctx, restored.Handle)
			}
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		errs = append(errs, o.forgetWorker(handle))
	}
	return matched, errors.Join(errs...)
}

// terminalsByPane is every terminal Orca lists, by its pane key.
func (o *Orca) terminalsByPane(ctx context.Context) (map[string]orcaTerminal, error) {
	terminals, _, err := o.terminals(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]orcaTerminal{}
	for _, t := range terminals {
		out[t.paneKey()] = t
	}
	return out, nil
}

// closeListed closes the terminal and reports false when Orca lists no such terminal.
func (o *Orca) closeListed(ctx context.Context, handle string) (bool, error) {
	err := o.call(ctx, nil, "terminal", "close", "--terminal", handle)
	if orcaGone(err) {
		return false, nil
	}
	return err == nil, err
}

// closeTerminal closes the terminal, which ends its program. Orca drops the tab with its last
// pane, and a pane the user split into the worker's tab stays open.
func (o *Orca) closeTerminal(ctx context.Context, handle string) error {
	err := o.call(ctx, nil, "terminal", "close", "--terminal", handle)
	if orcaGone(err) {
		return nil
	}
	return err
}
