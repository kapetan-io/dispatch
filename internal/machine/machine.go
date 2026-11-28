// Package machine is where workers run. The executor and the labeller reach every worker through
// its machine, picked by the worker row's where, so nothing above this package asks where a worker
// runs.
package machine

import (
	"context"
	"errors"
	"time"

	"github.com/kapetan-io/dispatch/internal/launcher"
)

// Machine is the port a worker is acted on through. Its methods name a worker by Ref, and how the
// machine finds that worker's workspace, pane or session is its own business.
type Machine interface {
	// Launch starts a worker for the ticket on its branch, or carries on what an earlier launch
	// left. An error refuses the launch before anything starts. Otherwise the result carries the
	// launcher's statuses, which are the port's too, and pool_exhausted means no free tree now,
	// never a failure.
	Launch(ctx context.Context, l Launch) (launcher.Result, error)
	// Deliver puts text into the worker's session through its harness. Nil means the whole text
	// arrived, and an error means none of it did.
	Deliver(ctx context.Context, w Ref, text string) error
	// Label sets what the worker's workspace and tab show. An empty label leaves that one as it is.
	Label(ctx context.Context, w Ref, l Labels) error
	// Close ends the worker's session and keeps its work. It says what it closed, or "" when
	// nothing showed the worker.
	Close(ctx context.Context, w Ref) (string, error)
	// Return gives the worker's tree back once no session runs in it. It refuses, changing
	// nothing, when work would be lost without discard.
	Return(ctx context.Context, w Ref, discard bool) (Returned, error)
}

// Ref names one worker: the ticket, the label of its repo's [repos.<label>] table, and Worker, the
// machine's own name for it. A machine acts only on the worker Worker names, and on none when it
// holds no such worker. The local machine names a worker by its tree's path, since one ticket can
// hold two trees in a repo.
type Ref struct {
	Ticket string
	Repo   string
	Worker string
}

// Launch is one ticket to start a worker for. The machine finds the repo's clone from its label
// and builds the program from the harness kind and model.
type Launch struct {
	Repo    string
	Ticket  string
	Title   string
	Branch  string
	StartPR int
	Stack   *launcher.Stack
	Kind    string
	Model   string
	Kickoff string
	// WhileQueued and QueueLimit are launcher.Request's: the caller's launch deadline pauses while
	// the launch waits behind another launch into the same clone, for at most QueueLimit.
	WhileQueued func() (resume func())
	QueueLimit  time.Duration
}

// Labels are what a worker's workspace and tab show.
type Labels struct {
	Workspace string
	Tab       string
}

// Returned is how a return ended when it did not fail. Refused means nothing changed. Detail says
// what was returned or why it was refused.
type Returned struct {
	Refused bool
	Detail  string
}

// ErrNoWorker is a Deliver or Label for a ref the machine shows no worker for.
var ErrNoWorker = errors.New("no worker")
