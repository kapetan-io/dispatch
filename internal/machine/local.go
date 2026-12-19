package machine

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/kapetan-io/dispatch/internal/config"
	"github.com/kapetan-io/dispatch/internal/environment"
	"github.com/kapetan-io/dispatch/internal/harness"
	"github.com/kapetan-io/dispatch/internal/herdr"
	"github.com/kapetan-io/dispatch/internal/launcher"
	"github.com/kapetan-io/dispatch/internal/sessionlog"
	"github.com/kapetan-io/dispatch/internal/treehouse"
	"github.com/kapetan-io/dispatch/internal/typed"
	"github.com/kapetan-io/dispatch/internal/workers"
)

// Local is the machine dispatch run is on. It composes the multiplexer that runs the workers'
// terminals, the treehouse pool each repo leases trees from, the launcher and the harnesses.
type Local struct {
	Multiplexer herdr.Multiplexer
	Pool        treehouse.Pool
	// Repos are the [repos.<label>] tables: Read reads each one's pool, and Launch finds a label's clone.
	Repos config.Repos
	// ReadLimit bounds the read of the multiplexer and of each pool. Zero leaves only ctx's.
	ReadLimit time.Duration
	// The fields below are what an action drives. Read needs none of them.
	Launcher   launcher.Launcher
	Harnesses  harness.Registry
	PluginRoot string
	// Workers holds the kickoff record a close ends.
	Workers *workers.Store
	// Env is what the git commands of a return run with.
	Env environment.Environment
	// StateDir holds the session logs a return removes.
	StateDir string
	// Typed is the send record, told each nudge before it is delivered.
	Typed *typed.Log
}

// Reading is one read of the local machine. A multiplexer that could not be read leaves
// MultiplexerErr set and the snapshot empty, and a pool that could not be read sets PoolErrs under
// its repo's label, so each source fails on its own.
type Reading struct {
	Snapshot       herdr.Snapshot
	MultiplexerErr error
	Trees          []treehouse.Tree
	PoolErrs       map[string]error
}

// Read reads the multiplexer and the pool of every repo.
func (l *Local) Read(ctx context.Context) Reading {
	r := Reading{PoolErrs: map[string]error{}}
	readCtx, done := l.bound(ctx)
	r.Snapshot, r.MultiplexerErr = l.Multiplexer.Read(readCtx)
	done()
	for label, repo := range l.Repos {
		readCtx, done := l.bound(ctx)
		trees, err := l.Pool.Trees(readCtx, repo.Path)
		done()
		if err != nil {
			r.PoolErrs[label] = treehouse.StatusError(repo.Path, err)
			continue
		}
		r.Trees = append(r.Trees, trees...)
	}
	return r
}

func (l *Local) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if l.ReadLimit == 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, l.ReadLimit)
}

// Name is the multiplexer's name, which the errors about an unread multiplexer start with.
func (l *Local) Name() string { return l.Multiplexer.Name() }

// RepoAt is the label of the repo whose clone is dir, or "" when no [repos.<label>] table names it.
func (l *Local) RepoAt(dir string) string {
	for label, repo := range l.Repos {
		if repo.Path == dir {
			return label
		}
	}
	return ""
}

// As is the local machine as the view shows it. Its actions find each worker's workspace, tab,
// session and tree in that view, so an action acts on what the decision was made from.
func (l *Local) As(v View) Machine { return localAs{l: l, v: v} }

type localAs struct {
	l *Local
	v View
}

// worker is the worker the ref names, false when the view shows no workspace on its tree.
func (s localAs) worker(ref Ref) (Worker, bool) {
	wk, ok := s.v.workerFor(ref)
	return wk, ok && wk.WorkspaceID != ""
}

func (s localAs) Launch(ctx context.Context, l Launch) (launcher.Result, error) {
	_, repo, ok := s.l.Repos.Find(l.Repo)
	if !ok {
		return launcher.Result{}, fmt.Errorf("no [repos.%s] table names a clone", l.Repo)
	}
	program, err := s.l.Harnesses.Program(l.Kind, l.Model, s.l.PluginRoot)
	if err != nil {
		return launcher.Result{}, err
	}
	return s.l.Launcher.Launch(ctx, launcher.Request{
		RepoDir: repo.Path, Repo: l.Repo, Ticket: l.Ticket, Title: l.Title, Branch: l.Branch, StartPR: l.StartPR, Stack: l.Stack,
		Program: program, Kickoff: l.Kickoff, WhileQueued: l.WhileQueued, QueueLimit: l.QueueLimit,
	}), nil
}

func (s localAs) Deliver(ctx context.Context, ref Ref, text string) error {
	wk, ok := s.worker(ref)
	if !ok || wk.Session == "" {
		return fmt.Errorf("nothing sent: %w", ErrNoWorker)
	}
	h, ok := s.l.Harnesses.ForAgent(wk.Kind)
	if !ok {
		return fmt.Errorf("no harness for agent kind %q, nothing sent", wk.Kind)
	}
	s.l.Typed.Note(wk.TreePath, text)
	if err := h.Deliver(ctx, wk.Session, text); err != nil {
		s.l.Typed.Withdraw(wk.TreePath, text)
		return fmt.Errorf("nothing sent: %w", err)
	}
	return nil
}

func (s localAs) Label(ctx context.Context, ref Ref, l Labels) error {
	wk, ok := s.worker(ref)
	if !ok {
		return ErrNoWorker
	}
	if l.Workspace != "" {
		if err := s.l.Multiplexer.RenameWorkspace(ctx, wk.WorkspaceID, l.Workspace); err != nil {
			return fmt.Errorf("while renaming workspace %s: %w", wk.WorkspaceID, err)
		}
	}
	if l.Tab != "" {
		if err := s.l.Multiplexer.RenameTab(ctx, wk.TabID, l.Tab); err != nil {
			return fmt.Errorf("while renaming tab %s: %w", wk.TabID, err)
		}
	}
	return nil
}

func (s localAs) Close(ctx context.Context, ref Ref) (string, error) {
	wk, ok := s.worker(ref)
	if !ok || wk.WorkspaceID == "" {
		return "", nil
	}
	id := wk.WorkspaceID
	if err := s.l.Multiplexer.CloseWorkspace(ctx, id); err != nil {
		return "", fmt.Errorf("while closing workspace %s: %w", id, err)
	}
	// A closed workspace ends any launch on its tree, and a record left open would be read
	// onto the next session there.
	if err := s.l.Workers.CloseKickoffOn(wk.TreePath); err != nil {
		return "", fmt.Errorf("closed workspace %s, but its kickoff record stays open: %w", id, err)
	}
	s.l.Typed.Clear(wk.TreePath)
	return "workspace " + id, nil
}

// Return closes the tree's workspace, looks at the tree again, removes untracked files and gives
// the tree back. Work found on the second look keeps the tree, because the worker could have
// written to it since the cycle ran, unless discard is set. A discard drops uncommitted changes
// and untracked files; the ticket's branch and its commits stay, since treehouse returns a tree
// by detaching HEAD.
func (s localAs) Return(ctx context.Context, ref Ref, discard bool) (Returned, error) {
	tree, ok := s.v.treeOf(ref)
	if !ok {
		return Returned{}, fmt.Errorf("%s is not in a pool dispatch read", ref.Worker)
	}
	path := tree.Path
	if id := onTree(tree, s.v.Snapshot).WorkspaceID; id != "" {
		if err := s.l.Multiplexer.CloseWorkspace(ctx, id); err != nil {
			return Returned{}, fmt.Errorf("while closing workspace %s: %w", id, err)
		}
	}
	work, err := treehouse.Inspect(ctx, s.l.Env, path)
	if err != nil {
		return Returned{}, err
	}
	// A reviewer's checkout of a PR's later head is in no remote-tracking ref until the PR is fetched again.
	if work.Detached && work.Unpushed > 0 {
		treehouse.RefreshStartPRs(ctx, s.l.Env, path)
		if work, err = treehouse.Inspect(ctx, s.l.Env, path); err != nil {
			return Returned{}, err
		}
	}
	// Commits on a branch survive a return, so only a detached HEAD puts them at risk.
	var lost []string
	if work.TrackedChanges && !discard {
		lost = append(lost, "uncommitted changes")
	}
	if work.Detached && work.Unpushed > 0 {
		lost = append(lost, fmt.Sprintf("%d %s on a detached HEAD that no remote has", work.Unpushed, map[bool]string{true: "commit", false: "commits"}[work.Unpushed == 1]))
	}
	if len(lost) > 0 {
		return Returned{Refused: true, Detail: "the worker left " + strings.Join(lost, " and ") + " in " + path}, nil
	}
	files, err := treehouse.Untracked(ctx, s.l.Env, path)
	if err != nil {
		return Returned{}, err
	}
	detail := "returned " + path
	if discard && work.TrackedChanges {
		detail += ", discarded uncommitted changes"
	}
	if len(files) > 0 {
		if err := treehouse.RemoveUntracked(ctx, s.l.Env, path); err != nil {
			return Returned{}, err
		}
		left, err := treehouse.Untracked(ctx, s.l.Env, path)
		if err != nil {
			return Returned{}, err
		}
		// git clean skips a nested repository, and returning the tree would discard it.
		if len(left) > 0 {
			return Returned{Refused: true, Detail: "untracked " + nameList(left) + " in " + path + " survived git clean"}, nil
		}
		detail += ", removed untracked " + nameList(files)
	}
	sessionlog.Remove(s.l.StateDir, path)
	if err := s.l.Pool.Return(ctx, tree.RepoDir, path, tree.LeaseHolder); err != nil {
		return Returned{}, fmt.Errorf("while returning %s to the pool: %w", path, err)
	}
	return Returned{Detail: detail}, nil
}

// nameList joins file names with spaces and quotes a name that holds whitespace
// or a control character, so a list never reads ambiguously.
func nameList(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = name
		if strings.ContainsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			quoted[i] = strconv.Quote(name)
		}
	}
	return strings.Join(quoted, " ")
}
