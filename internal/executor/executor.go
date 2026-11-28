// Package executor carries out the actions a cycle wants. Each action checks the
// source right before it acts, so a decision made on a stale read fails instead
// of landing, and ends as a receipt outcome the ledger keeps. The cycle decides
// what is wanted; the only veto here is a launch while a Claude session runs in the
// worker, the multiplexer was not read, or the ticket's repo pool was not read.
package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/kapetan-io/dispatch/internal/clock"
	"github.com/kapetan-io/dispatch/internal/config"
	"github.com/kapetan-io/dispatch/internal/harness"
	"github.com/kapetan-io/dispatch/internal/httpservice"
	"github.com/kapetan-io/dispatch/internal/launcher"
	"github.com/kapetan-io/dispatch/internal/ledger"
	"github.com/kapetan-io/dispatch/internal/localticket"
	"github.com/kapetan-io/dispatch/internal/machine"
	"github.com/kapetan-io/dispatch/internal/notify"
	"github.com/kapetan-io/dispatch/internal/pullrequest"
	"github.com/kapetan-io/dispatch/internal/rules"
	"github.com/kapetan-io/dispatch/internal/ticket"
	"github.com/kapetan-io/dispatch/internal/ticketbranch"
	"github.com/kapetan-io/dispatch/internal/treehouse"
	"github.com/kapetan-io/dispatch/internal/workers"
	"github.com/kapetan-io/dispatch/internal/world"
)

// Deadlines. A launch takes 8 to 13 seconds when it works. One that lands after its
// deadline shows up as a worker on the next read, which makes the launch rule false.
// A launch's deadline stops while it waits behind another launch into the same repo, and the
// wait has its own limit of QueueDeadlines launch deadlines, so a launch that hangs while it
// holds the repo fails the ones behind it instead of stalling them.
const (
	QueueDeadlines  = 4
	LaunchDeadline  = 25 * time.Second
	DefaultDeadline = time.Minute
)

// Env is the tools an action drives.
type Env struct {
	Config  config.Config
	Systems Systems
	// Local is the machine dispatch run is on, the one the where "local" names.
	Local        *machine.Local
	PullRequests pullrequest.Repository
	// Harnesses holds the adapter for each kind a harness table can name: a launch checks its kind
	// here, and a notification is delivered through one.
	Harnesses harness.Registry
	HTTP      httpservice.Services
	// Followers is the sessions following each ticket, which a notification is sent to. Nil starts with none.
	Followers *notify.Followers
	Stderr    io.Writer
	// Workers holds the worker rows a launch, a close and a return write.
	Workers *workers.Store
	// Branches holds the branch rows, which say whether a repo's branches are imported yet.
	Branches *ticketbranch.Store
	// LaunchDeadline and Deadline override the default budgets, which run on Clock.
	LaunchDeadline time.Duration
	Deadline       time.Duration
	// Clock runs the deadlines. Defaults to the wall clock.
	Clock clock.Clock
}

// Systems are the ticket systems the executor writes to. A nil Local means local tickets are off.
type Systems struct {
	Linear ticket.System
	Local  *localticket.Store
}

// Of returns the system the id belongs to. It checks the nil store itself, because a nil *Store in a
// ticket.System is not a nil interface.
func (y Systems) Of(id string) (ticket.System, error) {
	if ticket.SystemOf(id) != ticket.SystemLocal {
		return y.Linear, nil
	}
	if y.Local == nil {
		return nil, fmt.Errorf("%s is a local ticket, and local tickets are off", id)
	}
	return y.Local.System(), nil
}

// UseLocal gives the executor the local ticket database once the loop has opened it, before any action runs.
func (e *Executor) UseLocal(store *localticket.Store) { e.Systems.Local = store }

// rereadOf is the part of the world to read again after a write to the ticket's own system.
func rereadOf(id string) world.Part {
	if ticket.SystemOf(id) == ticket.SystemLocal {
		return world.FromLocalTickets
	}
	return world.FromLinear
}

// Result is how an action ended.
type Result struct {
	Outcome ledger.Outcome
	Detail  string
	// Note is shown in the run window instead of Detail when it says more.
	Note     string
	Steps    []ledger.Step
	TicketID string
	// Reread names the sources to read again before the next cycle.
	Reread world.Part
	// Nudged is the ticket whose worker was sent a nudge.
	Nudged string
}

// Executor runs actions.
type Executor struct {
	Env
}

// New returns an executor over env.
func New(env Env) *Executor {
	if env.Clock == nil {
		env.Clock = clock.Wall{}
	}
	if env.Followers == nil {
		env.Followers = &notify.Followers{}
	}
	return &Executor{Env: env}
}

// WhyNotLaunch says why a launch must not start whatever the rule asked, or "" when it
// may. A Claude session running in the worker, or a multiplexer or repo pool that was not
// read, means a second session could start beside it.
func (e *Executor) WhyNotLaunch(w rules.Want, wd world.World) string {
	if w.Receipt != "launch" {
		return ""
	}
	if wd.MultiplexerErr != nil {
		return e.Local.Name() + " was not read"
	}
	if wk := wd.WorkerOf(w.Subject); wk.State != world.NoWorker {
		return "a worker is running"
	}
	if t, ok := ticketOf(wd, w.Subject); ok {
		label, _ := world.ScopeOf(e.Config).RepoOf(t)
		repo, _, _ := e.Config.Repos.Find(label)
		if wd.UnreadRepos[repo] {
			return "the pool of " + repo + " was not read"
		}
		// Until the repo's running workers have their rows, a launch could start a second
		// worker for a ticket that has one.
		done, err := e.Workers.Imported(repo)
		switch {
		case repo == "":
		case err != nil:
			return "whether the workers of " + repo + " are imported could not be read: " + err.Error()
		case !done:
			return "the workers of " + repo + " are not imported yet"
		}
		// Until the repo's branches have their rows, a launch could start a new branch beside the
		// ticket's own, or create a stacked branch whose record the import then overlooks.
		done, err = e.Branches.Imported(repo)
		switch {
		case repo == "":
		case err != nil:
			return "whether the branches of " + repo + " are imported could not be read: " + err.Error()
		case !done:
			return "the branches of " + repo + " are not imported yet"
		}
	}
	return ""
}

// ticketOf finds a ticket by identifier in everything the world read.
func ticketOf(wd world.World, id string) (ticket.Ticket, bool) {
	for _, t := range wd.Tickets {
		if t.Identifier == id {
			return t, true
		}
	}
	for _, t := range wd.LeaseHolders {
		if t.Identifier == id {
			return t, true
		}
	}
	for _, kids := range wd.Children {
		for _, t := range kids {
			if t.Identifier == id {
				return t, true
			}
		}
	}
	return ticket.Ticket{}, false
}

func (e *Executor) deadline(receipt string) time.Duration {
	if receipt == "launch" {
		if e.LaunchDeadline > 0 {
			return e.LaunchDeadline
		}
		return LaunchDeadline
	}
	if e.Deadline > 0 {
		return e.Deadline
	}
	return DefaultDeadline
}

// Run carries out w against what wd read when the cycle ran.
func (e *Executor) Run(ctx context.Context, w rules.Want, wd world.World) Result {
	ctx, cancel, queued := clock.WithPausableTimeout(ctx, e.Clock, w.Receipt+" "+w.Subject, e.deadline(w.Receipt))
	defer cancel()
	var res Result
	switch w.Receipt {
	case "launch":
		res = e.launch(ctx, w, wd, queued)
	case "nudge":
		res = e.nudge(ctx, w, wd)
	case "close":
		res = e.closeWorkspace(ctx, w, wd)
	case "move":
		res = e.move(ctx, w, wd)
	case "comment":
		res = e.comment(ctx, w, wd)
	case "escalate":
		res = e.escalate(ctx, w, wd)
	case "return":
		res = e.returnTree(ctx, w, wd)
	case "merge":
		res = e.merge(ctx, w, wd)
	case "notify":
		res = e.notify(ctx, w, wd)
	case "post":
		res = e.post(ctx, w)
	case "create":
		res = e.create(w)
	case "edit":
		res = e.edit(w)
	default:
		res = Result{Outcome: ledger.Failed, Detail: "no executor for " + w.Receipt}
	}
	// A notify or comment that timed out may have landed, and a retry could say it twice.
	// Nudge, post and create decide for themselves: a nudge that failed sent nothing, because
	// Deliver returns nil once its write completes.
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && res.Outcome == ledger.Failed && (w.Receipt == "notify" || w.Receipt == "comment") {
		res.Outcome, res.Detail = ledger.Done, "timeout"
	}
	return res
}

// SafeToRetry reports whether an action with this receipt name can run again after
// its outcome was lost. A message whose outcome was lost may have gone out, and a
// retry could say it twice. A create whose outcome was lost may have filed its ticket,
// and a retry would file a second. Post is on the list, but Run's timeout rule leaves it
// out, because post decides itself whether a timeout went out, and nudge and create fail with nothing sent.
func SafeToRetry(receipt string) bool {
	return !slices.Contains([]string{"nudge", "notify", "comment", "post", "create"}, receipt)
}

func failed(format string, args ...any) Result {
	return Result{Outcome: ledger.Failed, Detail: fmt.Sprintf(format, args...)}
}

func (e *Executor) launch(ctx context.Context, w rules.Want, wd world.World, queued func() func()) Result {
	t, ok := ticketOf(wd, w.Subject)
	if !ok {
		return failed("%s was not read", w.Subject)
	}
	cfg := e.Config
	label, labeled := world.ScopeOf(cfg).RepoOf(t)
	label, repo, _ := cfg.Repos.Find(label)
	// A rule that skips hasRepo would otherwise launch in dispatch's own directory.
	if !labeled || repo.Path == "" {
		return Result{Outcome: ledger.Refused, Detail: t.Identifier + " has no configured repo"}
	}
	model, _ := w.Options["model"].(string)
	ref, _ := w.Options["harness"].(string)
	// Without a harness table, a launch runs Claude Code.
	kind := config.KindClaudeCode
	switch {
	case ref != "" && model != "":
		return Result{Outcome: ledger.Refused, Detail: fmt.Sprintf("launch of %s passes both harness %q and model %q: pass one", t.Identifier, ref, model)}
	case ref != "":
		table, err := cfg.Table(ref)
		if err != nil {
			return Result{Outcome: ledger.Refused, Detail: fmt.Sprintf("launch of %s passes harness %q: %v", t.Identifier, ref, err)}
		}
		kind, model = table.Kind, table.Model
	case model == "":
		model = cfg.WorkerModel()
	}
	// A kind no adapter runs refuses the launch before it writes a row.
	if err := e.Harnesses.Has(kind); err != nil {
		return Result{Outcome: ledger.Refused, Detail: fmt.Sprintf("launch of %s: %v", t.Identifier, err)}
	}
	kickoff, _ := w.Options["kickoff"].(string)
	req := machine.Launch{
		Repo: label, Ticket: t.Identifier, Title: t.Title, Branch: t.Branch, StartPR: t.StartPR, Kind: kind, Model: model, Kickoff: kickoff, WhileQueued: queued, QueueLimit: QueueDeadlines * e.deadline(w.Receipt),
	}
	if on, ok := w.Options["stackOn"].(map[string]any); ok {
		ticket, _ := on["ticket"].(string)
		branch, _ := on["branch"].(string)
		head, _ := on["head"].(string)
		if ticket == "" || branch == "" || head == "" {
			return Result{Outcome: ledger.Refused, Detail: "stackOn names no PR head to start " + t.Identifier + " at"}
		}
		req.Stack = &launcher.Stack{Ticket: ticket, Branch: branch, Head: head}
	}
	// The row exists before a tree is leased, so a lease the launch dies holding is the ticket's
	// worker and not a stray lease.
	had, err := e.Workers.Exists(t.Identifier, label)
	if err == nil {
		err = e.Workers.Ensure(t.Identifier, label, e.Clock.Now())
	}
	if err != nil {
		return failed("%s: %v", launcher.StatusWorkerRowFailed, err)
	}
	m, err := e.machineNamed(whereOf(wd, t.Identifier, label), wd)
	if err != nil {
		return failed("%v", err)
	}
	r, err := m.Launch(ctx, req)
	if err != nil {
		// A launch refused before it started leaves the rows as they were.
		if !had {
			_ = e.Workers.Delete(t.Identifier, label)
		}
		return Result{Outcome: ledger.Refused, Detail: fmt.Sprintf("launch of %s: %v", t.Identifier, err)}
	}
	// A launch the branch rows refuse leases nothing and leaves every row as it was, so the worker
	// row it made for a ticket that had none goes. A failed delete leaves a row with no tree, which
	// the next launch reuses.
	if !had && (r.Status == launcher.StatusBranchTaken || r.Status == launcher.StatusBranchMissing) {
		_ = e.Workers.Delete(t.Identifier, label)
	}
	res := Result{Reread: world.FromLocal}
	switch {
	case r.Status == launcher.StatusOK:
		res.Outcome, res.Detail = ledger.Done, "ok"
		if r.Workspace != "" {
			res.Detail = "ok: workspace " + r.Workspace
		}
		if r.Resumed {
			res.Detail += ", resumed the worker's session without retyping the kickoff"
		}
		if r.Stacked {
			res.Detail += fmt.Sprintf(", stacked on %s at %s (%s)", req.Stack.Ticket, shortSHA(req.Stack.Head), req.Stack.Branch)
		}
	case r.Status == launcher.StatusAlreadyRunning:
		res.Outcome, res.Detail = ledger.Done, launcher.StatusAlreadyRunning
	case r.Status == launcher.StatusPoolExhausted:
		res.Outcome, res.Detail = ledger.Refused, launcher.StatusPoolExhausted
		res.Note = launcher.StatusPoolExhausted + ": " + r.Detail
	default:
		res.Outcome, res.Detail = ledger.Failed, r.Status
		if r.Detail != "" {
			res.Detail = r.Status + ": " + r.Detail
		}
	}
	return res
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func (e *Executor) nudge(ctx context.Context, w rules.Want, wd world.World) Result {
	wk := wd.WorkerOf(w.Subject)
	switch {
	case wk.State == world.NoWorker:
		return failed("%s has no worker", w.Subject)
	case wk.State == world.Blocked:
		return failed("blocked")
	case !wk.StatusKnown():
		return failed("status unknown, nothing sent")
	case wk.Session == "":
		return failed("nothing sent: session not known yet")
	}
	m, ref, err := e.WorkerOn(wk.TreePath, wd)
	if err != nil {
		return failed("nothing sent: %v", err)
	}
	text, _ := w.Args["text"].(string)
	if err := m.Deliver(ctx, ref, text); err != nil {
		return failed("%v", err)
	}
	return Result{Outcome: ledger.Done, Nudged: w.Subject}
}

func (e *Executor) closeWorkspace(ctx context.Context, w rules.Want, wd world.World) Result {
	if w.Target["workspace"] == "" {
		return Result{Outcome: ledger.Done, Detail: "no workspace"}
	}
	m, ref, err := e.WorkerOn(w.Target["tree"], wd)
	if err != nil {
		return failed("%v", err)
	}
	closed, err := m.Close(ctx, ref)
	if err != nil {
		return failed("%v", err)
	}
	if closed == "" {
		return Result{Outcome: ledger.Done, Detail: "no workspace"}
	}
	res := Result{Outcome: ledger.Done, Reread: world.FromLocal}
	if len(w.Once) > 0 && w.Once[0] == "close-unconfirmed" {
		res.Detail = "closed " + closed + ": its launch died before the kickoff ran"
	}
	return res
}

func (e *Executor) move(ctx context.Context, w rules.Want, wd world.World) Result {
	t, ok := ticketOf(wd, w.Subject)
	if !ok {
		return failed("%s was not read", w.Subject)
	}
	key, _ := w.Args["status"].(string)
	sys, err := e.Systems.Of(t.Identifier)
	if err != nil {
		return failed("%v", err)
	}
	name, err := sys.Move(ctx, t, ticket.Job(key), "")
	if err != nil {
		return failed("%v", err)
	}
	why, _ := w.Args["why"].(string)
	return Result{Outcome: ledger.Done, Detail: name + ": " + why, Reread: rereadOf(t.Identifier)}
}

func (e *Executor) comment(ctx context.Context, w rules.Want, wd world.World) Result {
	text, _ := w.Args["text"].(string)
	sys, err := e.Systems.Of(w.Subject)
	if err != nil {
		return failed("%v", err)
	}
	ref, ok := ticketOf(wd, w.Subject)
	if !ok {
		ref = ticket.Ticket{Identifier: w.Subject, ID: w.Target["linearID"]}
	}
	if err := sys.Comment(ctx, ref, text); err != nil {
		return failed("while commenting on %s: %v", w.Subject, err)
	}
	res := Result{Outcome: ledger.Done}
	// A Linear comment waits for the next resync, as it always has. A local one is a cheap read, and the merge check compares comments.
	if ticket.SystemOf(w.Subject) == ticket.SystemLocal {
		res.Reread = world.FromLocalTickets
	}
	return res
}

// escalate moves a ticket to Needs Human and comments why. A system that cannot do both at once
// reports the lost comment, and the receipt keeps the two steps apart so it can be finished later.
func (e *Executor) escalate(ctx context.Context, w rules.Want, wd world.World) Result {
	t, ok := ticketOf(wd, w.Subject)
	if !ok {
		return failed("%s was not read", w.Subject)
	}
	why, _ := w.Args["why"].(string)
	res := Result{Detail: why, TicketID: t.ID, Steps: []ledger.Step{{Name: "move"}, {Name: "comment"}}}
	sys, err := e.Systems.Of(t.Identifier)
	if err == nil {
		_, err = sys.Move(ctx, t, ticket.NeedsHuman, "The dispatcher moved this ticket to Needs Human because "+why)
	}
	switch {
	case errors.Is(err, ticket.ErrNoteLost):
		res.Steps[0].Outcome, res.Steps[1].Outcome, res.Reread, res.Outcome = ledger.Done, ledger.Failed, rereadOf(t.Identifier), ledger.Done
		if e.Stderr != nil {
			_, _ = fmt.Fprintf(e.Stderr, "dispatch: %v\n", err)
		}
	case err != nil:
		res.Outcome, res.Detail = ledger.Failed, err.Error()
		res.Steps[0].Outcome = ledger.Failed
	default:
		res.Steps[0].Outcome, res.Steps[1].Outcome, res.Reread, res.Outcome = ledger.Done, ledger.Done, rereadOf(t.Identifier), ledger.Done
	}
	return res
}

// returnTree gives a tree a worker row names back to its pool, through the worker's machine, and
// then deletes the row.
func (e *Executor) returnTree(ctx context.Context, w rules.Want, wd world.World) Result {
	path := w.Target["path"]
	res := Result{Reread: world.FromLocal}
	if !slices.ContainsFunc(wd.Trees, func(t treehouse.Tree) bool { return t.Path == path }) {
		return failed("%s is not in a pool dispatch read", path)
	}
	// A tree no worker row names is not dispatch's to give back.
	row, recorded, err := e.Workers.OnTree(path)
	if err != nil {
		return failed("%v", err)
	}
	if !recorded {
		res.Outcome, res.Detail = ledger.Refused, "no worker row names "+path+", so dispatch will not return it; return it with treehouse"
		return res
	}
	m, err := e.machineNamed(row.Row.Machine(), wd)
	if err != nil {
		return failed("%v", err)
	}
	got, err := m.Return(ctx, machine.Ref{Ticket: row.Ticket, Repo: row.Repo, Worker: path}, w.Options["discard"] == true)
	switch {
	case err != nil:
		return failed("%v", err)
	case got.Refused:
		res.Outcome, res.Detail = ledger.Refused, got.Detail
		return res
	}
	// A failure here leaves a row whose tree is unleased, which the next resync deletes.
	if err := e.Workers.Delete(row.Ticket, row.Repo); err != nil {
		res.Outcome, res.Detail = ledger.Done, got.Detail+", but its worker row stays until the next read: "+err.Error()
		return res
	}
	res.Outcome, res.Detail = ledger.Done, got.Detail
	return res
}

// machineNamed is the machine a worker row's where names, as wd saw it.
func (e *Executor) machineNamed(where string, wd world.World) (machine.Machine, error) {
	if where != workers.Local {
		return nil, fmt.Errorf("the worker row names machine %q, and remote machines are not built yet", where)
	}
	return e.Local.As(wd.LocalView()), nil
}

// whereOf is the where of the ticket's worker row in the repo, as wd read it. A row made since
// that read is local, because the store makes every row with the where "local".
func whereOf(wd world.World, ticket, repo string) string {
	for _, row := range wd.Rows.Of(ticket) {
		if row.Repo == repo {
			return row.Row.Machine()
		}
	}
	return workers.Local
}

// WorkerOn is the worker on a tree, as wd saw it, and the machine its worker row names. A tree no
// worker row names is a lease on this machine, which a world read before the rows were imported
// still acts on.
func (e *Executor) WorkerOn(tree string, wd world.World) (machine.Machine, machine.Ref, error) {
	view := wd.LocalView()
	ref, ok := view.RefOn(tree, e.Local.RepoAt)
	if !ok {
		return nil, machine.Ref{}, fmt.Errorf("no worker is on %s", tree)
	}
	where := workers.Local
	if row, named := view.Rows.OnTree(tree); named {
		where = row.Row.Machine()
	}
	m, err := e.machineNamed(where, wd)
	return m, ref, err
}

// merge merges the PR at the head the rule saw. GitHub refuses a head that moved,
// and the ticket is read again first so a comment posted since the last read is
// seen before anything merges.
func (e *Executor) merge(ctx context.Context, w rules.Want, wd world.World) Result {
	head, url := w.Target["head"], w.Target["url"]
	t, ok := ticketOf(wd, w.Subject)
	if !ok {
		return failed("%s was not read", w.Subject)
	}
	sys, err := e.Systems.Of(t.Identifier)
	if err != nil {
		return failed("%v", err)
	}
	if err := sys.Unchanged(ctx, t); err != nil {
		if !errors.Is(err, ticket.ErrChanged) {
			return failed("%v", err)
		}
		res := failed("%s changed since the cycle, so the merge waits for a new decision", t.Identifier)
		res.Reread = rereadOf(t.Identifier)
		return res
	}
	if err := e.PullRequests.Merge(ctx, url, head); err != nil {
		msg, _, _ := strings.Cut(err.Error(), "\n")
		// No re-read: the notice for a refused head has to see that head, and the next resync reads the new one.
		return Result{Outcome: ledger.Refused, Detail: msg}
	}
	return Result{Outcome: ledger.Done, Reread: world.FromGitHub}
}

func (e *Executor) notify(ctx context.Context, w rules.Want, wd world.World) Result {
	text, _ := w.Args["text"].(string)
	t, _ := ticketOf(wd, w.Subject)
	if t.Identifier == "" {
		t.Identifier = w.Subject
	}
	reason, ok := w.Options["reason"].(string)
	if !ok && len(w.Once) > 0 {
		reason, _ = w.Once[0].(string)
	}
	notify.Post{Followers: e.Followers, Harnesses: e.Harnesses, Stderr: e.Stderr}.Tell(ctx, notify.Notification{Ticket: t, Reason: reason, Text: text})
	return Result{Outcome: ledger.Done}
}

// TellAll sends text, which is about dispatch rather than a ticket, to every session
// following a ticket, and returns how many sessions took it.
func (e *Executor) TellAll(ctx context.Context, text string) int {
	return notify.Post{Followers: e.Followers, Harnesses: e.Harnesses, Stderr: e.Stderr}.TellAll(ctx, text)
}

// post sends a rule's body to its service. A POST that timed out may have landed, so it counts as sent.
func (e *Executor) post(ctx context.Context, w rules.Want) Result {
	path, _ := w.Args["path"].(string)
	body, err := json.Marshal(w.Args["body"])
	if err != nil {
		return Result{Outcome: ledger.Refused, Detail: "the body is not JSON"}
	}
	if e.HTTP == nil {
		return failed("no services to call")
	}
	res, err := e.HTTP.Post(ctx, w.Subject, path, body)
	var unavailable *httpservice.Unavailable
	switch {
	case errors.As(err, &unavailable) && unavailable.Timeout:
		// Only a timeout after the request went out may have landed. A token_command that ran
		// out of time sent nothing, so that one stays Failed and is tried again.
		return Result{Outcome: ledger.Done, Detail: "timeout"}
	case errors.Is(err, httpservice.ErrUnknownService), errors.Is(err, httpservice.ErrPath):
		// The config changed since the rule queued it, and trying again can't fix that.
		return Result{Outcome: ledger.Refused, Detail: err.Error()}
	case err != nil:
		return failed("%v", err)
	}
	return Result{Outcome: ledger.Done, Detail: fmt.Sprintf("POST %s %s: %d", w.Subject, path, res.Status)}
}

// create files the ticket a rule drafted. A refusal of the store, such as an unknown repo or a link to a
// missing ticket, ends the receipt Refused, because asking again would be refused again.
func (e *Executor) create(w rules.Want) Result {
	if e.Systems.Local == nil {
		return Result{Outcome: ledger.Refused, Detail: "local tickets are off"}
	}
	var draft localticket.Draft
	if err := decodeArgs(w.Args["draft"], &draft); err != nil {
		return failed("while reading the draft: %v", err)
	}
	if job, ok := w.Args["draft"].(map[string]any)["status"].(string); ok {
		name, found := e.Systems.Local.Statuses().NameOf(ticket.Job(job))
		if !found {
			return Result{Outcome: ledger.Refused, Detail: "no status does the job " + job}
		}
		draft.Status = name
	}
	draft.FiledBy = w.Rule
	id, err := e.Systems.Local.Create(draft)
	if err != nil {
		return storeFailure(err)
	}
	return Result{Outcome: ledger.Done, Detail: id, Reread: world.FromLocalTickets}
}

// edit changes the local ticket a rule named.
func (e *Executor) edit(w rules.Want) Result {
	if e.Systems.Local == nil {
		return Result{Outcome: ledger.Refused, Detail: "local tickets are off"}
	}
	var changes localticket.Edit
	if err := decodeArgs(w.Args["changes"], &changes); err != nil {
		return failed("while reading the changes: %v", err)
	}
	if err := e.Systems.Local.Edit(w.Subject, changes); err != nil {
		return storeFailure(err)
	}
	return Result{Outcome: ledger.Done, Reread: world.FromLocalTickets}
}

// storeFailure ends a receipt for an error of the local store: Refused for a request that breaks an
// invariant, and Failed for anything else.
func storeFailure(err error) Result {
	if errors.Is(err, localticket.ErrRefused) {
		return Result{Outcome: ledger.Refused, Detail: err.Error()}
	}
	return failed("%v", err)
}

// decodeArgs turns an action's argument, plain values from a rule or from history, into the store's type.
func decodeArgs(in any, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}
