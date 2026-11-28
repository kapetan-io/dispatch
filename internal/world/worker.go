package world

import (
	"github.com/kapetan-io/dispatch/internal/herdr"
	"github.com/kapetan-io/dispatch/internal/machine"
)

// A worker is found by its machine's join, which for the machine dispatch run is on is machine.View.

// WorkerState and Worker are the machine's, named here too because every rule fact about a
// worker is read from the world.
type (
	WorkerState = machine.WorkerState
	Worker      = machine.Worker
)

const (
	NoWorker = machine.NoWorker
	Working  = machine.Working
	Idle     = machine.Idle
	Blocked  = machine.Blocked
)

// LocalView is this read of the machine dispatch run is on, joined to the worker rows.
func (w World) LocalView() machine.View { return w.viewWith(w.Snapshot) }

func (w World) viewWith(snap herdr.Snapshot) machine.View {
	return machine.View{Snapshot: snap, Trees: w.Trees, Rows: w.Rows, Recorded: w.Recorded}
}

// WorkerOf is the worker on the first tree the ticket's worker rows name. WorkersOf returns one
// for every such tree.
func (w World) WorkerOf(ticket string) Worker {
	if all := w.WorkersOf(ticket); len(all) > 0 {
		return all[0]
	}
	return Worker{State: NoWorker}
}

// WorkersOf looks up one worker for each tree a worker row of the ticket names and the ticket
// holds the lease on. A ticket has several when its design includes a library in another repo.
func (w World) WorkersOf(ticket string) []Worker { return w.LocalView().WorkersOf(ticket) }

// workersIn is WorkersOf against a snapshot of the caller's choosing.
func (w World) workersIn(ticket string, snap herdr.Snapshot) []Worker {
	return w.viewWith(snap).WorkersOf(ticket)
}
