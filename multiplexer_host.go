package dispatch

import (
	"context"
	"io"
	"os"

	"github.com/kapetan-io/dispatch/internal/config"
	"github.com/kapetan-io/dispatch/internal/harness"
	"github.com/kapetan-io/dispatch/internal/herdr"
)

// multiplexerFor is the multiplexer that hosts the workers of host: Options.Multiplexer when a test or caller
// set one, and otherwise the real adapter for that host. progress, when given, receives the
// adapter's launch progress.
func multiplexerFor(opts Options, host string, progress io.Writer) herdr.Multiplexer {
	if opts.Multiplexer != nil {
		return opts.Multiplexer
	}
	// DISPATCH_LAUNCH_TRACE=<file> records each status read and screen the kickoff step sees, and the program exiting.
	trace := opts.Env.Get("DISPATCH_LAUNCH_TRACE")
	exe, _ := os.Executable()
	kinds := opts.Harnesses.AgentKinds()
	if host == config.HostRex {
		return herdr.NewRex(opts.StateDir).WithSocket(opts.RexSocket).WithKinds(kinds...).WithEnv(opts.Env).WithPace(opts.LaunchPace).
			WithTrace(trace).WithDispatchBin(exe)
	}
	if host == config.HostOrca {
		return herdr.NewOrca(opts.StateDir).WithKinds(kinds...).WithEnv(opts.Env).WithPace(opts.LaunchPace).
			WithTrace(trace).WithDispatchBin(exe).WithProgress(progress)
	}
	if host == config.HostApp {
		return herdr.NewCore("hc").WithKinds(kinds...).WithEnv(opts.Env).WithPace(opts.LaunchPace).
			WithTrace(trace).WithDispatchBin(exe).WithProgress(progress)
	}
	return herdr.NewCLI("herdr").WithKinds(kinds...).WithEnv(opts.Env).WithPace(opts.LaunchPace).
		WithTrace(trace).WithDispatchBin(exe).WithProgress(progress)
}

// withMultiplexer is opts with the multiplexer of the host cfg names, for the commands that drive or read workers.
func withMultiplexer(opts Options, cfg config.Config, progress io.Writer) Options {
	opts.Multiplexer = multiplexerFor(opts, cfg.Plugins.Host(), progress)
	withRexSettings(opts.Multiplexer, cfg.Plugins.Rex)
	return opts
}

// withRexSettings passes the [plugins.rex] settings that only a close needs to h when h is the Rex adapter.
func withRexSettings(h herdr.Multiplexer, table config.Rex) {
	if rex, ok := h.(*herdr.Rex); ok {
		rex.WithDeleteEmptySessions(table.DeleteEmptySessions)
	}
}

// reportingHarness finds the harness of the session whose hook is running, from the session's
// own environment (HC_TERMINAL_ID, then HERDR_PANE_ID, then REX_SESSION with REX_BLOCK, then
// ORCA_TERMINAL_HANDLE) and not from the config. The Herdr app's terminal comes first, because a
// herdr TUI started from an app terminal can hand its panes both variables. A Rex or Orca worker carries
// neither of the first two. A session outside herdr, Rex and Orca has none of these and is dropped before any
// multiplexer call, because the hook runs in every session on the machine. An Orca terminal
// that dispatch did not start is dropped before any orca call too, since its worker record is missing.
func reportingHarness(ctx context.Context, opts Options) (harness.Harness, bool) {
	hosts := []struct{ place, host string }{
		{opts.Env.Get("HC_TERMINAL_ID"), config.HostApp},
		{opts.Env.Get("HERDR_PANE_ID"), config.HostTUI},
	}
	if session, block := opts.Env.Get("REX_SESSION"), opts.Env.Get("REX_BLOCK"); session != "" && block != "" {
		hosts = append(hosts, struct{ place, host string }{session + "/" + block, config.HostRex})
	}
	hosts = append(hosts, struct{ place, host string }{opts.Env.Get("ORCA_TERMINAL_HANDLE"), config.HostOrca})
	for _, h := range hosts {
		if h.place == "" {
			continue
		}
		agent, found, err := multiplexerFor(opts, h.host, nil).AgentAt(ctx, h.place)
		if err != nil || !found {
			continue
		}
		return opts.Harnesses.ForAgent(agent.Kind)
	}
	return nil, false
}
