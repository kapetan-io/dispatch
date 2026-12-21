// Package herdrtest is an in-process stand-in for herdr that tracks
// workspaces, tabs, panes and agents and refuses what the real herdr refuses.
package herdrtest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/kapetan-io/dispatch/internal/herdr"
	"github.com/kapetan-io/dispatch/internal/journal"
)

// The operations Fail can break.
const (
	OpRenameWorkspace = "rename-workspace"
	OpRenameTab       = "rename-tab"
	OpCloseWorkspace  = "close-workspace"
	OpCloseTab        = "close-tab"
	// OpTabList makes Read return no tabs, as the adapter does when herdr can't
	// list them.
	OpTabList = "tab-list"
	// OpRead makes Read fail, as it does when the herdr server is down.
	OpRead = "read"
	// OpAgentAt makes AgentAt fail, as it does when the herdr server is down.
	OpAgentAt       = "agent-at"
	OpOpenWorkspace = "open-workspace"
	// OpStartTab fails StartWorker before any tab exists. OpStartAgent fails it
	// after the tab came up, with the program not running in it.
	OpStartTab   = "start-tab"
	OpStartAgent = "start-agent"
	// OpKickoff fails Kickoff with the error given, such as
	// herdr.ErrKickoffUnconfirmed.
	OpKickoff = "kickoff"
	// OpStream makes Changes end at once with the error given, as a stream does when the multiplexer is down.
	OpStream = "stream"
)

// Multiplexer is a herdr.Multiplexer backed by memory. Its refusals come only from its
// state, such as a blocked agent or an unknown workspace. Failures that don't
// come from state go through Fail, and never change what it accepts.
type Multiplexer struct {
	journal *journal.Journal

	mu          sync.Mutex
	workspaces  []herdr.Workspace
	tabs        []herdr.Tab
	panes       []herdr.Pane
	agents      []herdr.Agent
	failures    map[string]error
	renamed     []string
	tabRenamed  []string
	closed      []string
	opened      []herdr.NewWorkspace
	workers     []herdr.Worker
	kicked      []string
	startups    []herdr.Startup
	names       map[string]string // pane to the name of its agent
	beforeClose func(workspace string)
	beforeWrite func() error
	slowRename  time.Duration     // how long the next RenameWorkspace waits before it lands
	kinds       []string          // the agent kinds Read keeps, or every kind when unset
	sinks       []*sink           // the streams Changes holds open
	live        int               // how many streams have named their first panes
	multiplexer string            // what Multiplexer returns, "herdr" when unset
	later       map[string]string // pane to the status Read applies, and streams, after it took its snapshot
	resumable   map[string]string // tree to the session LoseTerminals ended there, which the next StartWorker resumes
}

// sink is one stream Changes holds open.
type sink struct {
	changed func(pane string)
	drop    chan error
}

// BeforeWrite runs f at the start of every OpenWorkspace, StartWorker, Kickoff and CloseWorkspace,
// which fails with the error f returns. The kill switch of tooltest uses it to end an action
// between two of its steps.
func (h *Multiplexer) BeforeWrite(f func() error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beforeWrite = f
}

func (h *Multiplexer) killed() error {
	h.mu.Lock()
	f := h.beforeWrite
	h.mu.Unlock()
	if f == nil {
		return nil
	}
	return f()
}

// New returns an empty Multiplexer that records its calls in j.
func New(j *journal.Journal) *Multiplexer {
	return &Multiplexer{journal: j, failures: map[string]error{}, names: map[string]string{}, later: map[string]string{}, resumable: map[string]string{}}
}

// NameMultiplexer sets the name Multiplexer returns, so a test sees the messages built for Rex.
func (h *Multiplexer) NameMultiplexer(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.multiplexer = name
}

// Multiplexer is "herdr" until NameMultiplexer sets another.
func (h *Multiplexer) Name() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.multiplexer == "" {
		return "herdr"
	}
	return h.multiplexer
}

// AcceptKinds makes Read leave out agents of every other kind, as the real adapter does
// when the root builds it with the kinds of the registered harnesses.
func (h *Multiplexer) AcceptKinds(kinds ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.kinds = kinds
}

// AddWorkspace puts a workspace in herdr exactly as given.
func (h *Multiplexer) AddWorkspace(w herdr.Workspace) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.workspaces = append(h.workspaces, w)
}

// AddTab puts a tab in herdr exactly as given.
func (h *Multiplexer) AddTab(t herdr.Tab) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tabs = append(h.tabs, t)
}

// AddPane puts a pane in herdr exactly as given.
func (h *Multiplexer) AddPane(p herdr.Pane) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.panes = append(h.panes, p)
}

// AddAgent puts an agent in herdr exactly as given.
func (h *Multiplexer) AddAgent(a herdr.Agent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.agents = append(h.agents, a)
}

// NameAgent gives the agent in pane the name herdr lists it under, which
// StartWorker avoids when it names a new agent.
func (h *Multiplexer) NameAgent(pane, name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.names[pane] = name
}

// NameOf is the name the agent in pane was started or named with, empty when it has none.
func (h *Multiplexer) NameOf(pane string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.names[pane]
}

// SetStatus changes the status of the agent in pane, which Read reports from
// then on.
func (h *Multiplexer) SetStatus(pane, status string) {
	h.mu.Lock()
	h.agent(pane, func(a *herdr.Agent) { a.Status = status })
	h.mu.Unlock()
	h.notify(pane)
}

// SetStatusAfterSnapshot changes the status of the agent in pane right after the next Read took its
// snapshot, so that Read reports the old status while the stream names the pane and AgentAt answers with the new.
func (h *Multiplexer) SetStatusAfterSnapshot(pane, status string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.later[pane] = status
}

// ExitAgent removes the agent in pane and keeps the pane, as a Claude that exits leaves its block.
func (h *Multiplexer) ExitAgent(pane string) {
	h.mu.Lock()
	h.agents = slices.DeleteFunc(h.agents, func(a herdr.Agent) bool { return a.PaneID == pane })
	h.mu.Unlock()
	h.notify(pane)
}

// LoseTerminals ends every worker's program as a multiplexer restart does, keeping its pane. The
// next StartWorker on a tree that held one resumes its session unless the lease is fresh, as the
// Rex, Herdr app and Orca adapters do.
func (h *Multiplexer) LoseTerminals() {
	h.mu.Lock()
	lost := make([]string, 0, len(h.agents))
	for _, a := range h.agents {
		for i := len(h.workers) - 1; i >= 0; i-- {
			if h.workers[i].Workspace == a.WorkspaceID && a.Session != "" {
				h.resumable[h.workers[i].Dir] = a.Session
				break
			}
		}
		lost = append(lost, a.PaneID)
	}
	h.agents = nil
	h.mu.Unlock()
	for _, pane := range lost {
		h.notify(pane)
	}
}

// Changed makes the stream name pane, whether or not it holds a worker or exists.
func (h *Multiplexer) Changed(pane string) { h.notify(pane) }

// DropStream ends every open stream, as a multiplexer that disconnects does.
func (h *Multiplexer) DropStream(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, sk := range h.sinks {
		select {
		case sk.drop <- err:
		default:
		}
	}
}

// Streams is how many times a stream went live: it named the panes of the agents then in herdr and
// started to report changes.
func (h *Multiplexer) Streams() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.live
}

// notify names pane to every open stream, before the call that changed it returns.
func (h *Multiplexer) notify(pane string) {
	h.mu.Lock()
	sinks := slices.Clone(h.sinks)
	h.mu.Unlock()
	for _, sk := range sinks {
		sk.changed(pane)
	}
}

// Streaming is a Herdr that also reports its changes, as the Rex adapter does.
type Streaming struct{ *Multiplexer }

var _ herdr.Stream = (*Streaming)(nil)

// Streaming returns h as a multiplexer with a stream. A test that wants none uses h itself.
func (h *Multiplexer) Streaming() *Streaming { return &Streaming{h} }

// Changes names the pane of every later status change, agent exit and closed tab or workspace, in
// the order they happen, and first names each pane that holds an agent, as a live Rex stream does.
func (s *Streaming) Changes(ctx context.Context, changed func(pane string)) error {
	h := s.Multiplexer
	h.journal.Record("herdr", "changes")
	h.mu.Lock()
	if err := h.failures[OpStream]; err != nil {
		h.mu.Unlock()
		return err
	}
	sk := &sink{changed: changed, drop: make(chan error, 1)}
	h.sinks = append(h.sinks, sk)
	var panes []string
	for _, a := range h.agents {
		panes = append(panes, a.PaneID)
	}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.sinks = slices.DeleteFunc(h.sinks, func(x *sink) bool { return x == sk })
	}()
	for _, pane := range panes {
		changed(pane)
	}
	h.mu.Lock()
	h.live++
	h.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil
	case err := <-sk.drop:
		return err
	}
}

// SetSession changes the Claude session id of the agent in pane, as a relaunch
// does.
func (h *Multiplexer) SetSession(pane, session string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.agent(pane, func(a *herdr.Agent) { a.Session = session })
}

// SetWorkspaceLabel changes the label Read reports for a workspace.
func (h *Multiplexer) SetWorkspaceLabel(id, label string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if i := h.workspaceAt(id); i >= 0 {
		h.workspaces[i].Label = label
	}
}

// SetTabLabel changes the label Read reports for a tab.
func (h *Multiplexer) SetTabLabel(id, label string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if i := h.tabAt(id); i >= 0 {
		h.tabs[i].Label = label
	}
}

// Fail makes every call to op fail with err until Fail(op, nil).
func (h *Multiplexer) Fail(op string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil {
		delete(h.failures, op)
		return
	}
	h.failures[op] = err
}

// BeforeCloseWorkspace runs f with the workspace id at the start of every
// accepted CloseWorkspace, so a test can act while the worker is still running.
func (h *Multiplexer) BeforeCloseWorkspace(f func(workspace string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beforeClose = f
}

// Opened lists the workspaces OpenWorkspace was asked to open, one for each
// call that opened a new one.
func (h *Multiplexer) Opened() []herdr.NewWorkspace { return logged(h, &h.opened) }

// Started lists the workers StartWorker brought up, as it was asked to.
func (h *Multiplexer) Started() []herdr.Worker { return logged(h, &h.workers) }

// Kicked lists what Kickoff typed into agents, as "<pane>|<text>".
func (h *Multiplexer) Kicked() []string { return h.log(&h.kicked) }

// KickedWith lists the startup screens each Kickoff was given, in the order of Kicked.
func (h *Multiplexer) KickedWith() []herdr.Startup { return logged(h, &h.startups) }

// HasWorkspace says whether herdr still shows the workspace.
func (h *Multiplexer) HasWorkspace(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.workspaceAt(id) >= 0
}

// WorkspaceRenames lists the accepted workspace renames, as "<workspace>|<label>".
func (h *Multiplexer) WorkspaceRenames() []string { return h.log(&h.renamed) }

// TabRenames lists the accepted tab renames, as "<tab>|<label>".
func (h *Multiplexer) TabRenames() []string { return h.log(&h.tabRenamed) }

// ClosedWorkspaces lists the workspaces that were closed.
func (h *Multiplexer) ClosedWorkspaces() []string { return h.log(&h.closed) }

func (h *Multiplexer) Read(ctx context.Context) (herdr.Snapshot, error) {
	h.journal.Record("herdr", "read")
	if err := ctx.Err(); err != nil {
		return herdr.Snapshot{}, err
	}
	h.mu.Lock()
	if err := h.failures[OpRead]; err != nil {
		h.mu.Unlock()
		return herdr.Snapshot{}, err
	}
	s := herdr.Snapshot{
		Workspaces: slices.Clone(h.workspaces),
		Panes:      slices.Clone(h.panes),
		Agents:     slices.Clone(h.agents),
	}
	if h.failures[OpTabList] == nil {
		s.Tabs = slices.Clone(h.tabs)
	}
	if h.kinds != nil {
		s.Agents = slices.DeleteFunc(s.Agents, func(a herdr.Agent) bool { return !slices.Contains(h.kinds, a.Kind) })
	}
	later := h.later
	h.later = map[string]string{}
	for pane, status := range later {
		h.agent(pane, func(a *herdr.Agent) { a.Status = status })
	}
	h.mu.Unlock()
	for pane := range later {
		h.notify(pane)
	}
	return s, nil
}

func (h *Multiplexer) AgentAt(ctx context.Context, pane string) (herdr.Agent, bool, error) {
	h.journal.Record("herdr", "agent-at", pane)
	if err := ctx.Err(); err != nil {
		return herdr.Agent{}, false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.failures[OpAgentAt]; err != nil {
		return herdr.Agent{}, false, err
	}
	i := slices.IndexFunc(h.agents, func(a herdr.Agent) bool { return a.PaneID == pane })
	if i < 0 {
		return herdr.Agent{}, false, nil
	}
	return h.agents[i], true, nil
}

// SlowNextRename delays the next RenameWorkspace so a test can finish a cycle while a
// rename is still in flight. The call is journaled when it starts and listed by
// WorkspaceRenames only once it lands.
func (h *Multiplexer) SlowNextRename(delay time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.slowRename = delay
}

func (h *Multiplexer) RenameWorkspace(ctx context.Context, id, label string) error {
	h.journal.Record("herdr", "rename-workspace", id, label)
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	delay := h.slowRename
	h.slowRename = 0
	h.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.failures[OpRenameWorkspace]; err != nil {
		return err
	}
	i := h.workspaceAt(id)
	if i < 0 {
		return notFound("workspace", id, "cli:workspace:rename")
	}
	h.workspaces[i].Label = label
	h.renamed = append(h.renamed, id+"|"+label)
	return nil
}

func (h *Multiplexer) RenameTab(ctx context.Context, id, label string) error {
	h.journal.Record("herdr", "rename-tab", id, label)
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.failures[OpRenameTab]; err != nil {
		return err
	}
	i := h.tabAt(id)
	if i < 0 {
		return notFound("tab", id, "cli:tab:rename")
	}
	h.tabs[i].Label = label
	h.tabRenamed = append(h.tabRenamed, id+"|"+label)
	return nil
}

func (h *Multiplexer) CloseWorkspace(ctx context.Context, id string) error {
	h.journal.Record("herdr", "close-workspace", id)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := h.killed(); err != nil {
		return err
	}
	h.mu.Lock()
	hook := h.beforeClose
	h.mu.Unlock()
	if hook != nil {
		hook(id)
	}

	h.mu.Lock()
	if err := h.failures[OpCloseWorkspace]; err != nil {
		h.mu.Unlock()
		return err
	}
	i := h.workspaceAt(id)
	if i < 0 {
		h.mu.Unlock()
		return notFound("workspace", id, "cli:workspace:close")
	}
	var gone []string
	for _, p := range h.panes {
		if p.WorkspaceID == id {
			gone = append(gone, p.ID)
		}
	}
	// Closing removes the terminals, so nothing is left there to resume.
	delete(h.resumable, h.workspaces[i].CheckoutPath)
	h.workspaces = slices.Delete(h.workspaces, i, i+1)
	h.tabs = slices.DeleteFunc(h.tabs, func(t herdr.Tab) bool { return t.WorkspaceID == id })
	h.panes = slices.DeleteFunc(h.panes, func(p herdr.Pane) bool { return p.WorkspaceID == id })
	h.agents = slices.DeleteFunc(h.agents, func(a herdr.Agent) bool { return a.WorkspaceID == id })
	h.closed = append(h.closed, id)
	h.mu.Unlock()
	for _, pane := range gone {
		h.notify(pane)
	}
	return nil
}

func (h *Multiplexer) CloseTab(ctx context.Context, id string) error {
	h.journal.Record("herdr", "close-tab", id)
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	if err := h.failures[OpCloseTab]; err != nil {
		h.mu.Unlock()
		return err
	}
	i := h.tabAt(id)
	if i < 0 {
		h.mu.Unlock()
		return notFound("tab", id, "cli:tab:close")
	}
	var gone []string
	for _, p := range h.panes {
		if p.TabID == id {
			gone = append(gone, p.ID)
		}
	}
	h.tabs = slices.Delete(h.tabs, i, i+1)
	h.panes = slices.DeleteFunc(h.panes, func(p herdr.Pane) bool { return p.TabID == id })
	h.agents = slices.DeleteFunc(h.agents, func(a herdr.Agent) bool { return a.TabID == id })
	h.mu.Unlock()
	for _, pane := range gone {
		h.notify(pane)
	}
	return nil
}

func notFound(kind, id, command string) error {
	return &herdr.Refusal{Code: kind + "_not_found", Message: fmt.Sprintf("%s %s not found", kind, id), Command: command}
}

func (h *Multiplexer) log(entries *[]string) []string { return logged(h, entries) }

func logged[T any](h *Multiplexer, entries *[]T) []T {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(*entries)
}

func (h *Multiplexer) workspaceAt(id string) int {
	return slices.IndexFunc(h.workspaces, func(w herdr.Workspace) bool { return w.ID == id })
}

func (h *Multiplexer) tabAt(id string) int {
	return slices.IndexFunc(h.tabs, func(t herdr.Tab) bool { return t.ID == id })
}

func (h *Multiplexer) agent(pane string, change func(*herdr.Agent)) {
	for i := range h.agents {
		if h.agents[i].PaneID == pane {
			change(&h.agents[i])
		}
	}
}

var _ herdr.Multiplexer = (*Multiplexer)(nil)
