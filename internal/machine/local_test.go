package machine_test

// Package exception: these are the Machine port's contract scenarios, run against the local adapter.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kapetan-io/dispatch/internal/config"
	"github.com/kapetan-io/dispatch/internal/dispatchdb"
	"github.com/kapetan-io/dispatch/internal/environment"
	"github.com/kapetan-io/dispatch/internal/harness"
	"github.com/kapetan-io/dispatch/internal/harnesstest"
	"github.com/kapetan-io/dispatch/internal/herdrtest"
	"github.com/kapetan-io/dispatch/internal/journal"
	"github.com/kapetan-io/dispatch/internal/launcher"
	"github.com/kapetan-io/dispatch/internal/machine"
	"github.com/kapetan-io/dispatch/internal/machinetest"
	"github.com/kapetan-io/dispatch/internal/ticketbranch"
	"github.com/kapetan-io/dispatch/internal/treehousetest"
	"github.com/kapetan-io/dispatch/internal/typed"
	"github.com/kapetan-io/dispatch/internal/workers"
)

func TestLocalMachine(t *testing.T) {
	for _, sc := range machinetest.Scenarios {
		t.Run(sc.Name, func(t *testing.T) {
			t.Parallel()
			s, _ := localSubject(t)
			sc.Run(t, s)
		})
	}
}

const repoLabel = "dispatch"

// localSubject is the machine dispatch run is on, over the herdr, treehouse and harness fakes, with
// the real launcher and a real git repo whose pool holds two trees.
func localSubject(t *testing.T) (machinetest.Subject, *localParts) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	repo := filepath.Join(root, "repo")
	require.NoError(t, os.MkdirAll(repo, 0o755))
	git(t, repo, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "README.md"), []byte("contract\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "treehouse.toml"), []byte("max_trees = 4\n"), 0o644))
	git(t, repo, "add", ".")
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")

	j := &journal.Journal{}
	mux, pool, fake := herdrtest.New(j), treehousetest.New(j), harnesstest.New()
	for _, name := range []string{"tree1", "tree2"} {
		tree := filepath.Join(root, name)
		git(t, repo, "worktree", "add", "-q", "--detach", tree)
		pool.AddTree(repo, tree)
	}
	file, err := dispatchdb.Open(dispatchdb.Options{StateDir: filepath.Join(root, "state")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })
	rows, sent := workers.New(file), &typed.Log{}
	for _, ticket := range []string{"ENG-1", "ENG-2"} {
		require.NoError(t, rows.Ensure(ticket, repoLabel, time.Now()))
	}
	env := environment.Process().With("HOME", root)
	local := &machine.Local{
		Multiplexer: mux, Pool: pool, Repos: config.Repos{repoLabel: {Path: repo}},
		Launcher: launcher.New(launcher.Options{
			PluginRoot: "/plugin", Multiplexer: mux, Treehouse: pool, Workers: rows, Branches: ticketbranch.New(file),
			Typed: sent, Env: env, Pace: time.Millisecond, PreflightTimeout: time.Second,
		}),
		Harnesses: harness.Registry{harnesstest.Kind: fake}, PluginRoot: "/plugin",
		Workers: rows, Env: env, StateDir: filepath.Join(root, "state"), Typed: sent,
	}
	view := func() machine.View {
		reading := local.Read(context.Background())
		require.NoError(t, reading.MultiplexerErr)
		snap, err := rows.Snapshot()
		require.NoError(t, err)
		return machine.View{Snapshot: reading.Snapshot, Trees: reading.Trees, Rows: snap, Recorded: true}
	}
	workerOf := func(ticket string) machine.Worker {
		if all := view().WorkersOf(ticket); len(all) > 0 {
			return all[0]
		}
		return machine.Worker{State: machine.NoWorker}
	}
	sessions := map[string]string{}
	parts := &localParts{local: local, pool: pool, mux: mux, repo: repo, root: root, view: view}
	return machinetest.Subject{
		Repo: repoLabel,
		Read: func() machine.Machine { return local.As(view()) },
		Ref: func(ticket string) machine.Ref {
			v := view()
			for _, tree := range v.Trees {
				if tree.LeaseHolder == ticket {
					ref, ok := v.RefOn(tree.Path, local.RepoAt)
					require.True(t, ok)
					return ref
				}
			}
			require.Failf(t, "no tree", "%s holds no tree", ticket)
			return machine.Ref{}
		},
		Started: func(ticket string) {
			// The fake harness delivers only to a session it opened, as a real Claude opens its own.
			sessions[ticket] = fake.Open()
			mux.SetSession(workerOf(ticket).PaneID, sessions[ticket])
		},
		Delivered: func(ticket string) []string { return fake.Delivered(sessions[ticket]) },
		Labels: func(ticket string) machine.Labels {
			wk, v := workerOf(ticket), view()
			var got machine.Labels
			for _, ws := range v.Snapshot.Workspaces {
				if ws.ID == wk.WorkspaceID {
					got.Workspace = ws.Label
				}
			}
			for _, tab := range v.Snapshot.Tabs {
				if tab.ID == wk.TabID {
					got.Tab = tab.Label
				}
			}
			return got
		},
		Running: func(ticket string) bool { return workerOf(ticket).State != machine.NoWorker },
		Holds: func(ticket string) bool {
			for _, tree := range view().Trees {
				if tree.LeaseHolder == ticket {
					return true
				}
			}
			return false
		},
		Dirty: func(ticket string) {
			require.NoError(t, os.WriteFile(filepath.Join(workerOf(ticket).TreePath, "README.md"), []byte("changed\n"), 0o644))
		},
	}, parts
}

// localParts are the pieces of the local subject a test of the local adapter alone reaches for.
type localParts struct {
	local *machine.Local
	pool  *treehousetest.Pool
	mux   *herdrtest.Multiplexer
	repo  string
	root  string
	view  func() machine.View
}

// A ticket can hold a second tree in a repo that no worker row names, so the local machine names
// a worker by its tree, and a return acts on the tree the ref names and no other.
func TestLocalMachineActsOnTheTreeTheRefNames(t *testing.T) {
	t.Parallel()
	s, parts := localSubject(t)
	// The stray lease takes the pool's first tree, so a lookup by ticket and repo alone finds it first.
	first, err := parts.pool.Lease(context.Background(), parts.repo, "ENG-2")
	require.NoError(t, err)
	_, err = parts.local.As(parts.view()).Launch(context.Background(), machine.Launch{
		Repo: repoLabel, Ticket: "ENG-1", Branch: "thrawn01/ENG-1", Kind: harnesstest.Kind, Model: "haiku", Kickoff: "/dispatch:build ENG-1",
	})
	require.NoError(t, err)
	s.Started("ENG-1")
	require.NoError(t, parts.pool.Return(context.Background(), parts.repo, first.Path, "ENG-2"))
	stray, err := parts.pool.Lease(context.Background(), parts.repo, "ENG-1")
	require.NoError(t, err)
	var worked string
	for _, tree := range parts.view().Trees {
		if tree.LeaseHolder == "ENG-1" && tree.Path != stray.Path {
			worked = tree.Path
		}
	}
	require.NotEmpty(t, worked)
	require.Equal(t, first.Path, stray.Path)

	// A world whose worker rows were not read takes every lease for a worker, the stray one too.
	unread := parts.view()
	unread.Recorded = false

	got, err := parts.local.As(unread).Return(context.Background(), machine.Ref{Ticket: "ENG-1", Repo: repoLabel, Worker: worked}, false)

	require.NoError(t, err)
	assert.Equal(t, "returned "+worked, got.Detail)
	assert.Equal(t, "ENG-1", parts.pool.Holder(stray.Path))
	assert.Empty(t, parts.pool.Holder(worked))
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}
