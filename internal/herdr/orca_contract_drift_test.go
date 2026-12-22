//go:build drift

package herdr_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kapetan-io/dispatch/internal/environment"
	"github.com/kapetan-io/dispatch/internal/harness"
	"github.com/kapetan-io/dispatch/internal/herdr"
	"github.com/kapetan-io/dispatch/internal/herdrtest"
)

// appOrca is where the Orca app installs its command, the same path the adapter falls back to.
const appOrca = "/Applications/Orca.app/Contents/Resources/bin/orca"

// stopOrcaOn stops every process that runs on the Orca user data at data: the app first, so it
// starts no daemon again, then the daemon and its terminal host.
func stopOrcaOn(data string) {
	name := filepath.Base(data)
	_ = exec.Command("pkill", "-f", "--user-data-dir=.*"+name).Run()
	for range 20 {
		time.Sleep(250 * time.Millisecond)
		_ = exec.Command("pkill", "-f", name).Run()
		if exec.Command("pgrep", "-f", name).Run() != nil {
			return
		}
	}
	fmt.Fprintf(os.Stderr, "the scratch Orca on %s still runs: pkill -f %s\n", data, name)
}

// scratchOrca is a headless Orca on its own user data, so nothing the run registers reaches the
// user's Orca, which can't remove a registered repo.
type scratchOrca struct {
	bin string
	env environment.Environment
}

var (
	orcaOnce   sync.Once
	orcaShared *scratchOrca
	orcaErr    string
)

// startScratchOrca starts one scratch Orca for the package's drift run, and fails the test when
// the orca command or the app is missing.
func startScratchOrca(t *testing.T) *scratchOrca {
	t.Helper()
	orcaOnce.Do(func() {
		bin, err := exec.LookPath("orca")
		if err != nil {
			bin = appOrca
		}
		if _, err := os.Stat(bin); err != nil {
			orcaErr = "no orca on PATH or at " + appOrca + ": install Orca"
			return
		}
		data, err := os.MkdirTemp("/tmp", "orca-drift-")
		if err != nil {
			orcaErr = err.Error()
			return
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			orcaErr = err.Error()
			return
		}
		port := listener.Addr().(*net.TCPAddr).Port
		_ = listener.Close()
		env := herdrtest.CleanEnv().
			With("PATH", herdrtest.StandInClaude(t)+string(os.PathListSeparator)+os.Getenv("PATH")).
			With("ORCA_USER_DATA_PATH", data)
		cmd := env.Command(context.Background(), bin, "serve", "--json", "--port", strconv.Itoa(port), "--bind", "127.0.0.1", "--no-pairing")
		out, err := cmd.StdoutPipe()
		if err != nil {
			orcaErr = err.Error()
			return
		}
		if err := cmd.Start(); err != nil {
			orcaErr = err.Error()
			return
		}
		ready := make(chan bool, 1)
		go func() {
			lines := bufio.NewScanner(out)
			for lines.Scan() {
				if strings.Contains(lines.Text(), "orca_server_ready") {
					ready <- true
				}
			}
			ready <- false
		}()
		select {
		case ok := <-ready:
			if !ok {
				orcaErr = "the scratch Orca exited before it was ready"
				return
			}
		case <-time.After(90 * time.Second):
			_ = cmd.Process.Kill()
			orcaErr = "the scratch Orca was not ready after 90s"
			return
		}
		orcaShared = &scratchOrca{bin: bin, env: env}
		// The scratch Orca serves every test in the package. Its app process and the terminal daemon
		// it starts outlive the orca command, and the daemon outlives the app by design, so each is
		// stopped by its scratch user data, which no other process names.
		afterTests = append(afterTests, func() {
			stopOrcaOn(data)
			_ = os.RemoveAll(data)
		})
	})
	if orcaErr != "" {
		t.Fatal(orcaErr)
	}
	return orcaShared
}

func (o *scratchOrca) call(t *testing.T, out any, args ...string) {
	t.Helper()
	raw, err := o.env.Command(context.Background(), o.bin, append(args, "--json")...).Output()
	require.NoError(t, err)
	var reply struct {
		Result json.RawMessage `json:"result"`
	}
	require.NoError(t, json.Unmarshal(raw, &reply))
	if out != nil {
		require.NoError(t, json.Unmarshal(reply.Result, out))
	}
}

// orcaDriftRig is the Orca adapter over a scratch Orca, with its own state dir.
type orcaDriftRig struct {
	server   *scratchOrca
	orca     *herdr.Orca
	stateDir string
	plugin   string
	program  herdr.Program
	started  map[string]bool
}

func newOrcaDriftRig(t *testing.T) *orcaDriftRig {
	t.Helper()
	server := startScratchOrca(t)
	plugin, err := filepath.Abs("../..")
	require.NoError(t, err)
	stateDir := t.TempDir()
	rig := &orcaDriftRig{
		server:   server,
		stateDir: stateDir,
		plugin:   plugin,
		orca:     herdr.NewOrca(stateDir).WithEnv(server.env).WithKinds("claude").WithDispatchBin(dispatchBinary(t)).WithPace(100 * time.Millisecond),
		program:  harness.ClaudeCode{}.Program(harness.Start{Model: "sonnet", PluginRoot: plugin, Session: orcaSession}),
		started:  map[string]bool{},
	}
	t.Cleanup(func() {
		records, _ := os.ReadDir(filepath.Join(stateDir, "orca-workers"))
		for _, r := range records {
			if handle, ok := strings.CutSuffix(r.Name(), ".json"); ok {
				_ = server.env.Command(context.Background(), server.bin, "terminal", "close", "--terminal", handle, "--tab", "--json").Run()
			}
		}
	})
	return rig
}

// terminal opens a shell terminal in tree and keeps a worker record for it, as dispatch does for
// a worker it starts.
func (r *orcaDriftRig) terminal(t *testing.T, tree, label string) herdrtest.Layout {
	t.Helper()
	var made struct {
		Terminal struct {
			Handle  string `json:"handle"`
			TabID   string `json:"tabId"`
			PaneKey string `json:"paneKey"`
		} `json:"terminal"`
	}
	r.server.call(t, &made, "terminal", "create", "--worktree", "path:"+tree, "--title", label)
	dir := filepath.Join(r.stateDir, "orca-workers")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	raw, err := json.Marshal(map[string]string{"tree": tree, "pane_key": made.Terminal.PaneKey, "tab": made.Terminal.TabID})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, made.Terminal.Handle+".json"), raw, 0o644))
	return herdrtest.Layout{Workspace: tree, Tab: made.Terminal.TabID, Pane: made.Terminal.Handle}
}

func (r *orcaDriftRig) workspace(t *testing.T, label string) herdrtest.Layout {
	t.Helper()
	repo, tree := herdrtest.NewShortCheckout(t)
	r.server.call(t, nil, "repo", "add", "--path", repo)
	r.server.call(t, nil, "worktree", "set", "--worktree", "path:"+tree, "--display-name", label)
	return r.terminal(t, tree, label)
}

func (r *orcaDriftRig) send(t *testing.T, pane, text string) {
	t.Helper()
	r.server.call(t, nil, "terminal", "send", "--terminal", pane, "--text", text, "--enter")
}

// agent has the shell in pane become the stand-in Claude on first use, and moves it to status.
func (r *orcaDriftRig) agent(t *testing.T, pane, status string) {
	t.Helper()
	if !r.started[pane] {
		r.started[pane] = true
		r.await(t, pane, "")
		r.send(t, pane, "exec env STANDIN_NO_DIALOGS=1 "+filepath.Join(herdrtest.StandInClaude(t), "claude"))
		r.await(t, pane, "idle")
		if status == "idle" {
			return
		}
		r.send(t, pane, "kickoff")
		r.await(t, pane, "working")
	}
	if status == "working" && !r.started[pane+"/moved"] {
		r.started[pane+"/moved"] = true
		r.await(t, pane, status)
		return
	}
	r.started[pane+"/moved"] = true
	// Orca now and then drops one hook report from the stand-in, so the line is typed again
	// until Orca shows the status. A repeated report of the same status changes nothing.
	require.Eventually(t, func() bool {
		r.send(t, pane, "!"+status)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			agent, ok, err := r.orca.AgentAt(context.Background(), pane)
			require.NoError(t, err)
			if ok && agent.Status == status {
				return true
			}
			time.Sleep(200 * time.Millisecond)
		}
		return false
	}, 30*time.Second, 100*time.Millisecond)
}

// await waits for the agent in pane to read status, or with status "" for the pane's shell to
// take input, since Orca types nothing the shell reads before its prompt shows.
func (r *orcaDriftRig) await(t *testing.T, pane, status string) {
	t.Helper()
	require.Eventually(t, func() bool {
		if status == "" {
			var read struct {
				Terminal struct {
					Tail []string `json:"tail"`
				} `json:"terminal"`
			}
			r.server.call(t, &read, "terminal", "read", "--terminal", pane, "--screen")
			return strings.TrimSpace(strings.Join(read.Terminal.Tail, "")) != ""
		}
		agent, ok, err := r.orca.AgentAt(context.Background(), pane)
		require.NoError(t, err)
		return ok && agent.Status == status
	}, 30*time.Second, 200*time.Millisecond)
}

func TestOrcaKeepsTheHostNeutralHerdrContractAgainstARealOrca(t *testing.T) {
	for _, scenario := range herdrtest.Scenarios {
		if scenario.TUIOnly {
			continue
		}
		t.Run(scenario.Name, func(t *testing.T) {
			rig := newOrcaDriftRig(t)
			scenario.Run(t, herdrtest.Subject{
				Multiplexer: rig.orca,
				PluginRoot:  rig.plugin,
				Program:     rig.program,
				Checkout:    func() (string, string) { return herdrtest.NewShortCheckout(t) },
				Workspace:   func(label string) herdrtest.Layout { return rig.workspace(t, label) },
				Tab: func(workspace, label string) herdrtest.Layout {
					return rig.terminal(t, workspace, label)
				},
				Agent: func(pane, status string) { rig.agent(t, pane, status) },
			})
		})
	}
}

// A real Orca shows the worker's labels where the loop reads them back.
func TestOrcaShowsTheWorkerLabelsAgainstARealOrca(t *testing.T) {
	rig := newOrcaDriftRig(t)
	repo, tree := herdrtest.NewShortCheckout(t)
	id, err := rig.orca.OpenWorkspace(context.Background(), herdr.NewWorkspace{Repo: repo, Path: tree})
	require.NoError(t, err)
	started, err := rig.orca.StartWorker(context.Background(), herdr.Worker{Workspace: id, Dir: tree, Label: "ENG-1 title", Name: "eng-1", PluginRoot: rig.plugin, Program: rig.program})
	require.NoError(t, err)
	snap, err := rig.orca.Read(context.Background())
	require.NoError(t, err)
	require.Len(t, snap.Tabs, 1)

	require.NoError(t, rig.orca.RenameWorkspace(context.Background(), id, "🔴 ENG-1"))
	require.NoError(t, rig.orca.RenameTab(context.Background(), snap.Tabs[0].ID, "ENG-1 renamed"))

	snap, err = rig.orca.Read(context.Background())
	require.NoError(t, err)
	require.Len(t, snap.Workspaces, 1)
	assert.Equal(t, "🔴 ENG-1", snap.Workspaces[0].Label)
	assert.Equal(t, "ENG-1 renamed", snap.Tabs[0].Label)
	assert.Equal(t, started.Pane, snap.Panes[0].ID)

	require.NoError(t, rig.orca.CloseWorkspace(context.Background(), id))

	snap, err = rig.orca.Read(context.Background())
	require.NoError(t, err)
	assert.Empty(t, snap.Workspaces)
	var shown struct {
		Worktree struct {
			DisplayName string `json:"displayName"`
		} `json:"worktree"`
	}
	rig.server.call(t, &shown, "worktree", "show", "--worktree", "path:"+tree)
	assert.NotEqual(t, "🔴 ENG-1", shown.Worktree.DisplayName)
}

// Orca not running is what the adapter reports when the orca command finds no runtime.
func TestOrcaReportsNotRunningWhenNoOrcaAnswers(t *testing.T) {
	// The scratch Orca only fails the run when Orca is not installed. Empty user data names no
	// running Orca, so the orca command finds no runtime.
	startScratchOrca(t)
	env := herdrtest.CleanEnv().With("ORCA_USER_DATA_PATH", t.TempDir())
	orca := herdr.NewOrca(t.TempDir()).WithEnv(env).WithKinds("claude")

	_, err := orca.OpenWorkspace(context.Background(), herdr.NewWorkspace{Repo: t.TempDir(), Path: t.TempDir()})

	require.ErrorIs(t, err, herdr.ErrOrcaNotRunning)
}
