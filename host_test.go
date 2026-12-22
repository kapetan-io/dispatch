package dispatch_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kapetan-io/dispatch/internal/herdr"
	"github.com/kapetan-io/dispatch/internal/herdrtest"
)

func TestConfigRejectsAHostThatIsNeitherTuiNorApp(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, host string
	}{
		{"Unknown", "x"},
		{"Empty", ""},
		{"WrongCase", "App"},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := newDispatch(t, dispatchOptions{Config: "[plugins.herdr]\nhost = \"" + test.host + "\"\n"})

			res := d.Run("cycle")

			require.ErrorContains(t, res.Err, `plugins.herdr.host must be "tui" or "app", not "`+test.host+`"`)
		})
	}
}

func TestLaunchReportsAlreadyRunningWhenHerdrFindsASessionOnTheTree(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Env: launchEnv, Launcher: builtinLauncher})
	d.Trees.Pooled()
	d.fakes().Multiplexer.Fail(herdrtest.OpStartTab, herdr.ErrSessionRunning)

	out := d.launch("ENG-1", "thrawn01/eng-1")

	assert.Equal(t, "already_running", out.result["status"])
	assert.Empty(t, d.fakes().Multiplexer.ClosedWorkspaces())
	assert.Empty(t, d.fakes().Calls("treehouse", "return"))
	assert.Empty(t, d.fakes().Multiplexer.Kicked())
}

func TestARefusedLaunchKeepsTheKickoffRecordAndDatesItFromItsOwnStart(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Env: launchEnv, Launcher: builtinLauncher})
	tree := d.Trees.Pooled()
	d.fakes().Treehouse.MoveLease(tree, "ENG-1")
	d.recordWorker("ENG-1", d.Repo, tree)
	d.markLaunch(tree, d.Clock.Now().Add(-10*time.Minute))
	d.fakes().Multiplexer.Fail(herdrtest.OpStartTab, herdr.ErrSessionRunning)

	out := d.launch("ENG-1", "thrawn01/eng-1")

	require.Equal(t, "already_running", out.result["status"])
	at, held := d.launchRecord(tree)
	assert.True(t, held)
	assert.Equal(t, d.Clock.Now().UnixMilli(), at.UnixMilli())
}

func TestARefusedLaunchLeavesNoKickoffRecordBesideAHealthyWorker(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Env: launchEnv, Launcher: builtinLauncher})
	tree := d.Trees.Pooled()
	d.fakes().Multiplexer.Fail(herdrtest.OpStartTab, herdr.ErrSessionRunning)

	out := d.launch("ENG-1", "thrawn01/eng-1")

	require.Equal(t, "already_running", out.result["status"])
	_, held := d.launchRecord(tree)
	assert.False(t, held)
}

func TestALaunchThatStartsClaudeReleasesARecordAnEarlierLaunchLeft(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Env: launchEnv, Launcher: builtinLauncher})
	tree := d.Trees.Pooled()
	d.fakes().Treehouse.MoveLease(tree, "ENG-1")
	d.recordWorker("ENG-1", d.Repo, tree)
	d.markLaunch(tree, d.Clock.Now().Add(-time.Second))

	out := d.launch("ENG-1", "thrawn01/eng-1")

	require.Equal(t, "ok", out.result["status"])
	_, held := d.launchRecord(tree)
	assert.False(t, held)
}

func TestLaunchFailsNamingTheTerminalThatHoldsTheTreeWithNoClaude(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Env: launchEnv, Launcher: builtinLauncher})
	d.Trees.Pooled()
	d.fakes().Multiplexer.Fail(herdrtest.OpStartTab, &herdr.TerminalWithoutAgent{Address: "t7"})

	out := d.launch("ENG-1", "thrawn01/eng-1")

	assert.Equal(t, "terminal_without_agent", out.result["status"])
	assert.Contains(t, out.result["detail"], "t7")
	assert.Empty(t, d.fakes().Multiplexer.ClosedWorkspaces())
	assert.Empty(t, d.fakes().Calls("treehouse", "return"))
	assert.Empty(t, d.fakes().Multiplexer.Kicked())
}

func TestLaunchStartsClaudeOnTheSessionItChose(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Env: launchEnv, Launcher: builtinLauncher})
	d.Trees.Pooled()

	out := d.launch("ENG-1", "thrawn01/eng-1")

	require.Equal(t, "ok", out.result["status"])
	program := d.fakes().Multiplexer.Started()[0].Program
	assert.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`, program.Session)
	assert.Equal(t, "--session-id", program.SessionFlag)
	assert.NotContains(t, program.Argv, "--session-id")
	assert.NotContains(t, program.Argv, program.Session)
}

func TestTellFailsForAWorkerThatReportsNoStatus(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{})
	d.Workers.Running("ENG-1", "unknown")

	res := d.Run("tell", "ENG-1", "keep going")

	require.ErrorContains(t, res.Err, "status unknown, nothing sent")
	assert.Empty(t, d.Workers.Received("ENG-1"))
}

func TestRecordStopLandsTheTurnEndOfASessionInAnAppTerminal(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Rules: rule(turnsRule), FakeHarness: true})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))
	d.Workers.Running("ENG-1", "")
	terminal := d.SessionOf("ENG-1", "fake", "idle")
	d.StartBeforeTheEvents()

	defer d.FromTerminal(terminal)()
	require.NoError(t, d.Hook("record-stop", fakeStop(d.worktreeOf("ENG-1"), 1)).Err)

	d.Tick()
	assert.Equal(t, []string{"ENG-1: turns  of 0", "ENG-1: turns running of 1"}, d.Linear.Comments())
	assert.Equal(t, []string{terminal}, d.fakes().Calls("herdr", "agent-at"))
}

func TestRecordStopLandsTheTurnEndOfASessionInARexBlock(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Rules: rule(turnsRule), FakeHarness: true})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))
	d.Workers.Running("ENG-1", "")
	d.tools.Multiplexer.AddTab(herdr.Tab{ID: "s1/w1", Label: "ENG-1", WorkspaceID: "w-ENG-1"})
	d.tools.Multiplexer.AddPane(herdr.Pane{ID: "s1/b1", TabID: "s1/w1", WorkspaceID: "w-ENG-1"})
	d.tools.Multiplexer.AddAgent(herdr.Agent{Kind: "fake", Status: "idle", Session: "worker", PaneID: "s1/b1", TabID: "s1/w1", WorkspaceID: "w-ENG-1"})
	d.StartBeforeTheEvents()

	defer d.FromRexBlock("s1", "b1")()
	require.NoError(t, d.Hook("record-stop", fakeStop(d.worktreeOf("ENG-1"), 1)).Err)

	d.Tick()
	assert.Equal(t, []string{"ENG-1: turns  of 0", "ENG-1: turns running of 1"}, d.Linear.Comments())
	assert.Equal(t, []string{"s1/b1"}, d.fakes().Calls("herdr", "agent-at"))
}

func TestRecordStopLandsTheTurnEndOfASessionInAnOrcaTerminal(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Rules: rule(turnsRule), FakeHarness: true})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))
	d.Workers.Running("ENG-1", "")
	d.tools.Multiplexer.AddTab(herdr.Tab{ID: "tab-1", Label: "ENG-1", WorkspaceID: "w-ENG-1"})
	d.tools.Multiplexer.AddPane(herdr.Pane{ID: "term_1", TabID: "tab-1", WorkspaceID: "w-ENG-1"})
	d.tools.Multiplexer.AddAgent(herdr.Agent{Kind: "fake", Status: "idle", Session: "worker", PaneID: "term_1", TabID: "tab-1", WorkspaceID: "w-ENG-1"})
	d.StartBeforeTheEvents()

	defer d.FromOrcaTerminal("term_1")()
	require.NoError(t, d.Hook("record-stop", fakeStop(d.worktreeOf("ENG-1"), 1)).Err)

	d.Tick()
	assert.Equal(t, []string{"ENG-1: turns  of 0", "ENG-1: turns running of 1"}, d.Linear.Comments())
	assert.Equal(t, []string{"term_1"}, d.fakes().Calls("herdr", "agent-at"))
}

// The Stop hook finds the worker through dispatch's own Orca adapter, from the terminal's worker
// record and Orca's agent list for its tree.
func TestRecordStopFindsAWorkerInAnOrcaTerminalThroughTheOrcaAdapter(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Rules: rule(turnsRule), FakeHarness: true})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))
	d.Workers.Running("ENG-1", "")
	d.tools.Multiplexer.AddTab(herdr.Tab{ID: "tab-1", Label: "ENG-1", WorkspaceID: "w-ENG-1"})
	d.tools.Multiplexer.AddPane(herdr.Pane{ID: "term_1", TabID: "tab-1", WorkspaceID: "w-ENG-1"})
	d.tools.Multiplexer.AddAgent(herdr.Agent{Kind: "fake", Status: "idle", Session: "worker", PaneID: "term_1", TabID: "tab-1", WorkspaceID: "w-ENG-1"})
	d.StartBeforeTheEvents()
	tree := d.worktreeOf("ENG-1")

	calls, restore := d.InOrcaTerminal("term_1", tree, "worker", `[{"orcaSessionId":"o1","agent":"fake","state":"done","paneKey":"tab-1:leaf-1"}]`)
	require.NoError(t, d.Hook("record-stop", fakeStop(tree, 1)).Err)
	restore()

	d.Tick()
	assert.Equal(t, []string{"ENG-1: turns  of 0", "ENG-1: turns running of 1"}, d.Linear.Comments())
	raw, err := os.ReadFile(calls)
	require.NoError(t, err)
	assert.Equal(t, "agent list --worktree path:"+tree+" --json\n", string(raw))
}

// A terminal dispatch never started has no worker record, so the hook makes no orca call and
// reports nothing.
func TestRecordStopIgnoresAnOrcaTerminalDispatchDidNotStart(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Rules: rule(turnsRule), FakeHarness: true})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))
	d.Workers.Running("ENG-1", "")
	d.tools.Multiplexer.AddTab(herdr.Tab{ID: "tab-1", Label: "ENG-1", WorkspaceID: "w-ENG-1"})
	d.tools.Multiplexer.AddPane(herdr.Pane{ID: "term_1", TabID: "tab-1", WorkspaceID: "w-ENG-1"})
	d.tools.Multiplexer.AddAgent(herdr.Agent{Kind: "fake", Status: "idle", Session: "worker", PaneID: "term_1", TabID: "tab-1", WorkspaceID: "w-ENG-1"})
	d.StartBeforeTheEvents()
	tree := d.worktreeOf("ENG-1")

	calls, restore := d.InOrcaTerminal("term_1", tree, "worker", `[{"orcaSessionId":"o1","agent":"fake","state":"done","paneKey":"tab-1:leaf-1"}]`)
	d.env = d.env.With("ORCA_TERMINAL_HANDLE", "term_2")
	require.NoError(t, d.Hook("record-stop", fakeStop(tree, 1)).Err)
	restore()

	d.Tick()
	assert.Equal(t, []string{"ENG-1: turns  of 0"}, d.Linear.Comments())
	assert.NoFileExists(t, calls)
}

func TestWakeRecordsACommandTypedIntoASessionInAnOrcaTerminal(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Rules: rule(commandsRule), FakeHarness: true})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))
	d.Workers.Running("ENG-1", "")
	d.tools.Multiplexer.AddTab(herdr.Tab{ID: "tab-1", Label: "ENG-1", WorkspaceID: "w-ENG-1"})
	d.tools.Multiplexer.AddPane(herdr.Pane{ID: "term_1", TabID: "tab-1", WorkspaceID: "w-ENG-1"})
	d.tools.Multiplexer.AddAgent(herdr.Agent{Kind: "fake", Status: "idle", Session: "worker", PaneID: "term_1", TabID: "tab-1", WorkspaceID: "w-ENG-1"})
	tree := d.worktreeOf("ENG-1")
	defer d.FromOrcaTerminal("term_1")()

	input := fmt.Sprintf(`{"sid":"worker","where":%q,"typed":"/dispatch:pr-respond"}`, tree)
	require.NoError(t, d.HookAndWaitForCommand("wake", input, tree, "worker", "/dispatch:pr-respond").Err)

	d.WaitForCommands(tree, "worker", 1)
	d.Tick()
	assert.Equal(t, "commands dispatch:pr-respond||false|person of 1", lastReading(t, d))
	assert.Equal(t, []string{"term_1"}, d.fakes().Calls("herdr", "agent-at"))
}

func TestRecordStopAsksTheAppFirstAndThePaneWhenTheAppDoesNotKnowTheTerminal(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Rules: rule(turnsRule), FakeHarness: true})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))
	d.Workers.Running("ENG-1", "")
	pane := d.SessionOf("ENG-1", "fake", "idle")
	d.StartBeforeTheEvents()

	defer d.FromPane(pane)()
	restore := d.FromTerminal("t404")
	defer restore()
	d.env = d.env.With("HERDR_PANE_ID", pane)
	require.NoError(t, d.Hook("record-stop", fakeStop(d.worktreeOf("ENG-1"), 1)).Err)

	d.Tick()
	assert.Equal(t, []string{"ENG-1: turns  of 0", "ENG-1: turns running of 1"}, d.Linear.Comments())
	assert.Equal(t, []string{"t404", pane}, d.fakes().Calls("herdr", "agent-at"))
}

func TestTickClosesAWorkerStuckAtAStartupDialogAfterItsLauncherDied(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))
	d.Workers.Running("ENG-1", "unknown")
	d.Workers.UnconfirmedLaunch("ENG-1", d.Clock.Now())

	d.Tick()
	d.Advance(6 * time.Minute)
	d.Tick()

	assert.Equal(t, []string{"w-ENG-1"}, d.Workers.Closed())
	assert.Empty(t, d.Workers.Received("ENG-1"))
}

func TestTickLeavesAWorkerThatReportsNoStatusAloneOnceItsKickoffRan(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))
	d.Workers.Running("ENG-1", "unknown")

	d.Tick()
	d.Advance(6 * time.Minute)
	d.Tick()

	assert.Empty(t, d.Workers.Closed())
}

func TestRuleTypesLeaveOutTheHost(t *testing.T) {
	t.Parallel()
	types, err := os.ReadFile("rules/types/dispatch.d.ts")
	require.NoError(t, err)

	assert.NotContains(t, string(types), "host")
}

func TestConfigAcceptsTheTuiAndAppHosts(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"tui", "app"} {
		t.Run(host, func(t *testing.T) {
			d := newDispatch(t, dispatchOptions{Config: "[plugins.herdr]\nhost = \"" + host + "\"\n"})

			res := d.Run("tick")

			require.NoError(t, res.Err)
		})
	}
}

func TestRecordStopWritesNothingFromATerminalTheAppDoesNotKnowAsAWorker(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Rules: rule(turnsRule), FakeHarness: true})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))
	d.Workers.Running("ENG-1", "")
	d.SessionOf("ENG-1", "fake", "idle")
	d.StartBeforeTheEvents()

	defer d.FromTerminal("t404")()
	require.NoError(t, d.Hook("record-stop", fakeStop(d.worktreeOf("ENG-1"), 1)).Err)

	d.Tick()
	assert.Equal(t, []string{"ENG-1: turns  of 0"}, d.Linear.Comments())
}

func TestTickLeavesAWorkingWorkerAloneWhileItsLaunchIsUnconfirmed(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"working", "blocked"} {
		t.Run(status, func(t *testing.T) {
			d := newDispatch(t, dispatchOptions{})
			d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))
			d.Workers.Running("ENG-1", status)
			d.Workers.UnconfirmedLaunch("ENG-1", d.Clock.Now())

			d.Tick()
			d.Advance(6 * time.Minute)
			d.Tick()

			assert.Empty(t, d.Workers.Closed())
		})
	}
}

func TestANudgeToAWorkerThatReportsNoStatusLeavesNoSendForAPersonsCommandToMatch(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Rules: rule(commandsRule)})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))
	d.Workers.CheckedOut("ENG-1", "unknown")
	require.Error(t, d.Run("tell", "ENG-1", "/merge-it 42").Err)
	require.Empty(t, d.Workers.Received("ENG-1"))

	d.Workers.Type("ENG-1", "/merge-it 42")
	d.Tick()

	assert.Equal(t, "commands merge-it|42|false|person of 1", lastReading(t, d))
}

// A Stop later than the open record shows its kickoff ran, so a refused launch leaves the
// record's time alone, and the worker does not read as waiting for a kickoff again.
func TestARefusedLaunchKeepsTheTimeOfAKickoffRecordAStopConfirmed(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{Env: launchEnv, Launcher: builtinLauncher})
	tree := d.Trees.Pooled()
	d.fakes().Treehouse.MoveLease(tree, "ENG-1")
	d.recordWorker("ENG-1", d.Repo, tree)
	began := d.Clock.Now().Add(-10 * time.Minute)
	d.markLaunch(tree, began)
	d.StartBeforeTheEvents()
	require.NoError(t, d.Hook("record-stop", `{"hook_event_name":"Stop","session_id":"s1","cwd":"`+tree+`"}`).Err)
	d.fakes().Multiplexer.Fail(herdrtest.OpStartTab, herdr.ErrSessionRunning)

	out := d.launch("ENG-1", "thrawn01/eng-1")

	require.Equal(t, "already_running", out.result["status"])
	at, _ := d.launchRecord(tree)
	assert.Equal(t, began.UnixMilli(), at.UnixMilli())
}
