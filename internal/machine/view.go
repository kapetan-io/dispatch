package machine

import (
	"slices"

	"github.com/kapetan-io/dispatch/internal/herdr"
	"github.com/kapetan-io/dispatch/internal/treehouse"
	"github.com/kapetan-io/dispatch/internal/treekey"
	"github.com/kapetan-io/dispatch/internal/workers"
)

// A local worker is found by the join from a ticket's worker row to the tree the row names, to the
// lease on that tree held by the ticket, to the workspace showing that tree, to the session of a
// registered harness that the multiplexer reports there. A row with no tree, or whose tree is not
// leased to the ticket, is no worker, and neither is a lease no row names. The multiplexer's own
// agent names are not used, because they clear when the program exits.

// WorkerState is what the worker's session is doing. NoWorker is the saved
// value "none": no session runs in the worker, or the ticket holds no tree.
type WorkerState string

const (
	NoWorker WorkerState = "none"
	Working  WorkerState = "working"
	Idle     WorkerState = "idle"
	Blocked  WorkerState = "blocked"
)

// Worker is the ticket's place on one tree it holds: the tree, the workspace
// showing it, and the session there now, if any.
type Worker struct {
	State       WorkerState
	TreePath    string
	RepoDir     string
	WorkspaceID string
	PaneID      string
	TabID       string
	// Session is the id the multiplexer reports for the session running there, or empty.
	Session string
	// Kind is the agent kind the multiplexer detected there, such as "claude".
	Kind string
	// UnconfirmedSince is when the latest launch on this tree began, in milliseconds, while its
	// kickoff record is open and no Stop is later. Zero means the launch typed its kickoff.
	UnconfirmedSince int64
	// noStatus is set while the session reports no status, as Claude does at a startup dialog.
	noStatus bool
}

// StatusKnown reports whether the multiplexer can tell what the session is doing. Claude reports
// no status while it shows a startup dialog.
func (w Worker) StatusKnown() bool { return !w.noStatus }

// View is one read of the machine dispatch run is on, joined to the worker rows: what its
// multiplexer showed and the trees of every pool that was read.
type View struct {
	Snapshot herdr.Snapshot
	Trees    []treehouse.Tree
	// Rows are the worker rows, and Recorded is true when a database was read for them. Without
	// one every lease reads as a worker.
	Rows     workers.Snapshot
	Recorded bool
}

// WorkersOf looks up one worker for each tree a worker row of the ticket names and the ticket
// holds the lease on. A ticket has several when its design includes a library in another repo.
func (v View) WorkersOf(ticket string) []Worker {
	if !v.Recorded {
		return workersByLease(ticket, v.Trees, v.Snapshot)
	}
	rows := v.Rows.Of(ticket)
	var all []Worker
	for _, t := range v.Trees {
		if t.LeaseHolder != ticket {
			continue
		}
		// The resync matches a row to a lease by the resolved path, so two spellings of one tree
		// are one tree here too.
		if slices.ContainsFunc(rows, func(row workers.Worker) bool { return treekey.Of(row.Row.Tree) == treekey.Of(t.Path) }) {
			all = append(all, onTree(t, v.Snapshot))
		}
	}
	return all
}

// workersByLease looks up one worker for each tree the ticket holds a lease on, which is how a
// world with no worker rows, read from history written before them, finds its workers.
func workersByLease(ticket string, trees []treehouse.Tree, snap herdr.Snapshot) []Worker {
	var all []Worker
	for _, t := range trees {
		if t.LeaseHolder == ticket {
			all = append(all, onTree(t, snap))
		}
	}
	return all
}

func onTree(t treehouse.Tree, snap herdr.Snapshot) Worker {
	w := Worker{State: NoWorker, TreePath: t.Path, RepoDir: t.RepoDir}
	for _, ws := range snap.Workspaces {
		if ws.CheckoutPath == t.Path {
			w.WorkspaceID = ws.ID
			break
		}
	}
	if w.WorkspaceID == "" {
		return w
	}
	if a, ok := snap.SessionIn(w.WorkspaceID); ok {
		w.PaneID = a.PaneID
		w.TabID = a.TabID
		w.Session = a.Session
		w.Kind = a.Kind
		w.State = stateOf(a.Status)
		w.noStatus = a.Status == "unknown"
	}
	return w
}

func stateOf(status string) WorkerState {
	switch status {
	case "idle", "done":
		return Idle
	case "blocked":
		return Blocked
	default:
		// working, and unknown, which the multiplexer reports while it can't tell.
		return Working
	}
}

// RefOn names the worker on a tree, or the ticket holding it when no worker row names the tree.
// repoAt gives the repo label of a clone directory. It is false for a tree no read listed.
func (v View) RefOn(tree string, repoAt func(dir string) string) (Ref, bool) {
	if row, ok := v.Rows.OnTree(tree); ok {
		return Ref{Ticket: row.Ticket, Repo: row.Repo, Worker: tree}, true
	}
	for _, t := range v.Trees {
		if t.Path == tree && t.LeaseHolder != "" {
			return Ref{Ticket: t.LeaseHolder, Repo: repoAt(t.RepoDir), Worker: tree}, true
		}
	}
	return Ref{}, false
}

// treeOf is the tree the ref names, false when the view lists none. A ref with no Worker names
// the ticket's first worker in the repo.
func (v View) treeOf(ref Ref, repoAt func(dir string) string) (treehouse.Tree, bool) {
	for _, t := range v.Trees {
		if ref.Worker != "" && t.Path == ref.Worker {
			return t, true
		}
	}
	if ref.Worker != "" {
		return treehouse.Tree{}, false
	}
	for _, wk := range v.WorkersOf(ref.Ticket) {
		if r, ok := v.RefOn(wk.TreePath, repoAt); ok && r.Repo == ref.Repo {
			for _, t := range v.Trees {
				if t.Path == wk.TreePath {
					return t, true
				}
			}
		}
	}
	return treehouse.Tree{}, false
}

// workerFor is the worker on the tree the ref names, false when the view lists no such tree.
func (v View) workerFor(ref Ref, repoAt func(dir string) string) (Worker, bool) {
	t, ok := v.treeOf(ref, repoAt)
	if !ok {
		return Worker{}, false
	}
	return onTree(t, v.Snapshot), true
}
