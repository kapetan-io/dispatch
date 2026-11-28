// Package machinetest holds the scenarios every machine.Machine adapter must pass.
package machinetest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kapetan-io/dispatch/internal/launcher"
	"github.com/kapetan-io/dispatch/internal/machine"
)

// Subject is a machine under test and the means to see what it did. Tickets ENG-1 and ENG-2 can
// each be launched on it in Repo.
type Subject struct {
	// Repo is the label of the repo the tickets launch in.
	Repo string
	// Read is the machine as it shows now. A machine acts on what its last read showed.
	Read func() machine.Machine
	// Ref names the ticket's launched worker as the laptop's worker row for it would.
	Ref func(ticket string) machine.Ref
	// Started finishes what a launched worker does on its own once its program runs, such as
	// opening its session.
	Started func(ticket string)
	// Delivered lists the text that reached the ticket's session, in order.
	Delivered func(ticket string) []string
	// Labels are what the ticket's workspace and tab show.
	Labels func(ticket string) machine.Labels
	// Running reports whether a session runs for the ticket.
	Running func(ticket string) bool
	// Holds reports whether the ticket still holds a tree, a tree being whatever the machine runs a worker in.
	Holds func(ticket string) bool
	// Dirty leaves an uncommitted change in the ticket's work.
	Dirty func(ticket string)
}

// Scenario is one situation with the outcome every machine must give.
type Scenario struct {
	Name string
	Run  func(t *testing.T, s Subject)
}

// launch starts the ticket's worker and waits for it to start.
func launch(t *testing.T, s Subject, ticket string) machine.Ref {
	t.Helper()
	r, err := s.Read().Launch(context.Background(), machine.Launch{
		Repo: s.Repo, Ticket: ticket, Title: "contract", Branch: "thrawn01/" + ticket, Kind: "fake", Model: "haiku", Kickoff: "/dispatch:build " + ticket,
	})
	require.NoError(t, err)
	require.Equal(t, launcher.StatusOK, r.Status, r.Detail)
	s.Started(ticket)
	return s.Ref(ticket)
}

// unheld is a worker name no machine holds.
const unheld = "no-such-worker"

// Scenarios is the contract for machine.Machine.
var Scenarios = []Scenario{
	{Name: "LaunchedWorkerTakesDelivery", Run: func(t *testing.T, s Subject) {
		ref := launch(t, s, "ENG-1")

		require.NoError(t, s.Read().Deliver(context.Background(), ref, "/dispatch:pr-respond"))

		assert.True(t, s.Running("ENG-1"))
		assert.Equal(t, []string{"/dispatch:pr-respond"}, s.Delivered("ENG-1"))
	}},
	{Name: "DeliverToNoWorkerSendsNothing", Run: func(t *testing.T, s Subject) {
		launch(t, s, "ENG-1")

		err := s.Read().Deliver(context.Background(), machine.Ref{Ticket: "ENG-2", Repo: s.Repo, Worker: unheld}, "hello")

		require.ErrorIs(t, err, machine.ErrNoWorker)
		assert.Empty(t, s.Delivered("ENG-1"))
	}},
	{Name: "LabelShowsOnWorkspaceAndTab", Run: func(t *testing.T, s Subject) {
		ref := launch(t, s, "ENG-1")

		require.NoError(t, s.Read().Label(context.Background(), ref, machine.Labels{Workspace: "ENG-1 🟢", Tab: "build"}))

		assert.Equal(t, machine.Labels{Workspace: "ENG-1 🟢", Tab: "build"}, s.Labels("ENG-1"))
	}},
	{Name: "EmptyLabelLeavesThatOneAsItIs", Run: func(t *testing.T, s Subject) {
		ref := launch(t, s, "ENG-1")
		require.NoError(t, s.Read().Label(context.Background(), ref, machine.Labels{Workspace: "ENG-1 🟢", Tab: "build"}))

		require.NoError(t, s.Read().Label(context.Background(), ref, machine.Labels{Workspace: "ENG-1 🔴"}))
		assert.Equal(t, machine.Labels{Workspace: "ENG-1 🔴", Tab: "build"}, s.Labels("ENG-1"))

		require.NoError(t, s.Read().Label(context.Background(), ref, machine.Labels{Tab: "respond"}))
		assert.Equal(t, machine.Labels{Workspace: "ENG-1 🔴", Tab: "respond"}, s.Labels("ENG-1"))
	}},
	{Name: "LabelOfNoWorkerFails", Run: func(t *testing.T, s Subject) {
		launch(t, s, "ENG-1")
		before := s.Labels("ENG-1")

		err := s.Read().Label(context.Background(), machine.Ref{Ticket: "ENG-2", Repo: s.Repo, Worker: unheld}, machine.Labels{Workspace: "ENG-2", Tab: "ENG-2"})

		require.ErrorIs(t, err, machine.ErrNoWorker)
		assert.Equal(t, before, s.Labels("ENG-1"))
	}},
	{Name: "LabelShowsOnlyOnItsTicketsWorker", Run: func(t *testing.T, s Subject) {
		launch(t, s, "ENG-1")
		two := launch(t, s, "ENG-2")
		before := s.Labels("ENG-1")

		require.NoError(t, s.Read().Label(context.Background(), two, machine.Labels{Workspace: "ENG-2 🟢", Tab: "build"}))

		assert.Equal(t, machine.Labels{Workspace: "ENG-2 🟢", Tab: "build"}, s.Labels("ENG-2"))
		assert.Equal(t, before, s.Labels("ENG-1"))
	}},
	{Name: "CloseEndsTheSessionAndKeepsTheWork", Run: func(t *testing.T, s Subject) {
		ref := launch(t, s, "ENG-1")

		closed, err := s.Read().Close(context.Background(), ref)

		require.NoError(t, err)
		assert.NotEmpty(t, closed)
		assert.False(t, s.Running("ENG-1"))
		assert.True(t, s.Holds("ENG-1"))
	}},
	{Name: "CloseOfNoWorkerClosesNothing", Run: func(t *testing.T, s Subject) {
		launch(t, s, "ENG-1")

		closed, err := s.Read().Close(context.Background(), machine.Ref{Ticket: "ENG-2", Repo: s.Repo, Worker: unheld})

		require.NoError(t, err)
		assert.Empty(t, closed)
		assert.True(t, s.Running("ENG-1"))
	}},
	{Name: "ReturnGivesTheTreeBack", Run: func(t *testing.T, s Subject) {
		ref := launch(t, s, "ENG-1")

		got, err := s.Read().Return(context.Background(), ref, false)

		require.NoError(t, err)
		assert.False(t, got.Refused, got.Detail)
		assert.False(t, s.Running("ENG-1"))
		assert.False(t, s.Holds("ENG-1"))
	}},
	{Name: "ReturnRefusesToLoseUncommittedWork", Run: func(t *testing.T, s Subject) {
		ref := launch(t, s, "ENG-1")
		s.Dirty("ENG-1")

		got, err := s.Read().Return(context.Background(), ref, false)

		require.NoError(t, err)
		assert.True(t, got.Refused)
		assert.Contains(t, got.Detail, "uncommitted changes")
		assert.True(t, s.Holds("ENG-1"))
	}},
	{Name: "ReturnWithDiscardDropsUncommittedWork", Run: func(t *testing.T, s Subject) {
		ref := launch(t, s, "ENG-1")
		s.Dirty("ENG-1")

		got, err := s.Read().Return(context.Background(), ref, true)

		require.NoError(t, err)
		assert.False(t, got.Refused, got.Detail)
		assert.Contains(t, got.Detail, "discarded uncommitted changes")
		assert.False(t, s.Holds("ENG-1"))
	}},
	{Name: "ReturnGivesBackOnlyItsTicketsTree", Run: func(t *testing.T, s Subject) {
		launch(t, s, "ENG-1")
		two := launch(t, s, "ENG-2")

		got, err := s.Read().Return(context.Background(), two, false)

		require.NoError(t, err)
		assert.False(t, got.Refused, got.Detail)
		assert.False(t, s.Holds("ENG-2"))
		assert.True(t, s.Holds("ENG-1"))
		assert.True(t, s.Running("ENG-1"))
	}},
	{Name: "WorkersOfTwoTicketsStayApart", Run: func(t *testing.T, s Subject) {
		one := launch(t, s, "ENG-1")
		two := launch(t, s, "ENG-2")

		require.NoError(t, s.Read().Deliver(context.Background(), two, "to two"))
		_, err := s.Read().Close(context.Background(), one)
		require.NoError(t, err)

		assert.Empty(t, s.Delivered("ENG-1"))
		assert.Equal(t, []string{"to two"}, s.Delivered("ENG-2"))
		assert.False(t, s.Running("ENG-1"))
		assert.True(t, s.Running("ENG-2"))
	}},
}
