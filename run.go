package dispatch

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kapetan-io/dispatch/internal/clock"
	"github.com/kapetan-io/dispatch/internal/config"
	"github.com/kapetan-io/dispatch/internal/dispatchdb"
	"github.com/kapetan-io/dispatch/internal/executor"
	"github.com/kapetan-io/dispatch/internal/history"
	"github.com/kapetan-io/dispatch/internal/httpservice"
	"github.com/kapetan-io/dispatch/internal/linear"
	"github.com/kapetan-io/dispatch/internal/lock"
	"github.com/kapetan-io/dispatch/internal/loop"
	"github.com/kapetan-io/dispatch/internal/machine"
	"github.com/kapetan-io/dispatch/internal/prreview"
	"github.com/kapetan-io/dispatch/internal/rules"
	"github.com/kapetan-io/dispatch/internal/startscreen"
	"github.com/kapetan-io/dispatch/internal/ticketbranch"
	"github.com/kapetan-io/dispatch/internal/typed"
	"github.com/kapetan-io/dispatch/internal/workers"
)

// Clock is the loop's timers, the deadlines on the work dispatch starts, and the ingest time
// stamps. Tests swap in a fake to fire a resync or a timeout without waiting for one.
type Clock = clock.Clock

// Timer fires once on C unless stopped.
type Timer = clock.Timer

// lockName is the file whose lock allows one `dispatch run` per state directory.
const lockName = "dispatch.lock"

// startupDeadline bounds the one Linear read that runs before the loop starts.
const startupDeadline = 30 * time.Second

// exitError is a failure that ends the process with a code other than 1.
type exitError struct {
	code int
	err  error
}

func (e exitError) Error() string { return e.err.Error() }
func (e exitError) Unwrap() error { return e.err }

// ExitCode is the exit code a failed command ends the process with: 3 when a
// command that needs the running loop found none, and 1 otherwise.
func ExitCode(err error) int {
	var e exitError
	if errors.As(err, &e) {
		return e.code
	}
	return 1
}

func notRunning() error {
	return exitError{code: loop.CodeNotRunning, err: errors.New("not running")}
}

// servicesFor is the services a rule's ctx.http reaches: the ones the caller gave, or the
// [http.<name>] tables of the config.
func servicesFor(opts Options, cfg config.Config) httpservice.Services {
	if opts.HTTP != nil {
		return opts.HTTP
	}
	return httpservice.New(cfg.HTTP, nil).WithEnv(opts.Env, opts.Dir)
}

// runCommand starts the reconcile loop and runs it until ctx ends. It fails to start
// on a bad config key, rules that don't load, a lock another run holds, and a history
// that can't be written.
func runCommand(ctx context.Context, opts Options) error {
	screen := startscreen.New(opts.Stdout, opts.Env)
	screen.Begin(opts.ConfigPath)
	cfg, err := loadConfig(opts)
	if err != nil {
		return err
	}
	opts = withMultiplexer(opts, cfg, nil)
	if cfg.Dispatch.Resync <= 0 {
		return fmt.Errorf("[dispatch].resync must be positive, got %s", time.Duration(cfg.Dispatch.Resync))
	}
	loaded, err := loadRules(opts, cfg)
	if err != nil {
		return err
	}
	screen.Rules(len(loaded.Defs()))
	if err := os.MkdirAll(opts.StateDir, 0o700); err != nil {
		return fmt.Errorf("while creating state dir: %w", err)
	}
	l, err := lock.Acquire(filepath.Join(opts.StateDir, lockName))
	if errors.Is(err, lock.ErrHeld) {
		return fmt.Errorf("another dispatch run holds the lock on %s", opts.StateDir)
	}
	if err != nil {
		return err
	}
	defer func() { _ = l.Release() }()

	text, err := os.ReadFile(opts.ConfigPath)
	if err != nil {
		return err
	}
	screen.Reading(cfg)
	lin := linear.NewRotatingKey(func(ctx context.Context) (string, error) { return findLinearKey(ctx, opts, cfg) }, opts.Linear)
	// No key, or a key Linear rejects, can't be fixed by waiting. A network that is down at
	// boot can, and the loop reads Linear again at every resync.
	// Ctrl-C while the key is still being read is a clean stop, as it is once the loop runs.
	if _, err := lin.Workspace(ctx); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	// Linear can accept the connection and stop answering, and nothing else has started yet.
	viewCtx, cancelView := context.WithTimeout(ctx, startupDeadline)
	viewer, err := lin.Viewer(viewCtx)
	cancelView()
	if errors.Is(err, linear.ErrUnauthorized) {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		_, _ = fmt.Fprintf(opts.Stderr, "dispatch: while asking Linear who owns the key: %v\n", err)
	}
	// The database opens before anything acts, so a file dispatch cannot use stops the start.
	file, err := dispatchdb.Open(dispatchdb.Options{StateDir: opts.StateDir, LockTimeout: opts.LocalLockTimeout, Warn: opts.Stderr, Hooks: opts.Database})
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	rows := workers.New(file)
	reviews := prreview.New(file)
	branches := ticketbranch.New(file)
	services := servicesFor(opts, cfg)
	sent := &typed.Log{}
	local := localOptions(opts, cfg, file)
	exec := executor.New(executor.Env{
		Config: cfg, Systems: executor.Systems{Linear: linear.System{
			Workspace: func() linear.Workspace { return lin }, AILabel: cfg.Plugins.Linear.AILabel, Teams: cfg.Plugins.Linear.Teams, Statuses: cfg.Plugins.Linear.Statuses.Table(),
		}}, Local: &machine.Local{
			Multiplexer: opts.Multiplexer, Pool: opts.Treehouse, Repos: cfg.Repos,
			Launcher: launcherFor(opts, cfg.Plugins.PluginRoot(), rows, branches, sent), Harnesses: opts.Harnesses, PluginRoot: cfg.Plugins.PluginRoot(),
			Workers: rows, Env: opts.Env, StateDir: opts.StateDir, Typed: sent,
		},
		PullRequests: opts.PullRequests, Harnesses: opts.Harnesses, Followers: opts.Followers,
		Stderr: opts.Stderr, LaunchDeadline: opts.LaunchTimeout, Deadline: opts.ActionTimeout,
		HTTP: services, Clock: opts.Clock, Workers: rows, Branches: branches,
	})
	return loop.New(loop.Options{
		Config: cfg, ConfigText: string(text), StateDir: opts.StateDir, Rules: loaded, Clock: opts.Clock,
		Sources: sources(opts, cfg, lin, loaded, rows, branches), Workers: rows, Branches: branches, Reviews: reviews,
		Executor: exec, Typed: sent, HTTP: services, Usage: lin.Usage,
		Viewer: viewer.Name, Out: opts.Stdout, Err: opts.Stderr, Local: local, Screen: screen,
	}).Run(ctx)
}

// loadRules loads the rules the config points at. A rule that doesn't load stops the command,
// and each problem is printed first.
func loadRules(opts Options, cfg config.Config) (*rules.Rules, error) {
	dir, err := rulesDir(opts, "", &cfg)
	if err != nil {
		return nil, err
	}
	return loadRulesIn(opts, dir)
}

// loadRulesIn loads the rules under dir, printing each problem a rule has.
func loadRulesIn(opts Options, dir string) (*rules.Rules, error) {
	loaded, err := rules.Load(dir, rulesEntry, opts.ruleTimeouts())
	var lerr *rules.LoadError
	if errors.As(err, &lerr) {
		for _, p := range lerr.Problems {
			_, _ = fmt.Fprintln(opts.Stderr, "finding:", p)
		}
		return nil, fmt.Errorf("%d problems found in the rules, so none loaded", len(lerr.Problems))
	}
	return loaded, err
}

const defaultTickTimeout = 2 * time.Minute

// tickCommand asks the running loop to re-read every source and waits for it to
// settle. It never runs a cycle itself, which would make a second writer.
func tickCommand(ctx context.Context, opts Options, args []string) error {
	fs := flag.NewFlagSet("tick", flag.ContinueOnError)
	fs.SetOutput(opts.Stderr)
	timeout := fs.Duration("timeout", defaultTickTimeout, "how long to wait for the loop to settle")
	var ticket string
	var flags []string
	for i := 0; i < len(args); i++ {
		switch {
		case strings.HasPrefix(args[i], "-"):
			flags = append(flags, args[i])
			if !strings.Contains(args[i], "=") && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		case ticket == "":
			ticket = strings.ToUpper(args[i])
		default:
			_, _ = fmt.Fprintln(opts.Stderr, usage)
			return errors.New("tick takes at most one ticket")
		}
	}
	if err := fs.Parse(flags); err != nil {
		return err
	}
	tctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	resp, err := loop.Ask(tctx, opts.StateDir, loop.Request{Op: loop.OpTick, Ticket: ticket})
	switch {
	case errors.Is(err, loop.ErrNotRunning):
		return notRunning()
	case err != nil && ctx.Err() == nil && (tctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded)):
		askCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		pending, perr := loop.Ask(askCtx, opts.StateDir, loop.Request{Op: loop.OpPending})
		if perr == nil {
			for _, line := range pending.Lines {
				_, _ = fmt.Fprintln(opts.Stdout, line)
			}
		}
		return fmt.Errorf("timed out after %s waiting for the loop to settle. What is pending keeps going", *timeout)
	case err != nil:
		return err
	}
	for _, line := range resp.Lines {
		_, _ = fmt.Fprintln(opts.Stdout, line)
	}
	if resp.Code != loop.CodeSettled {
		return errors.New(resp.Error)
	}
	return nil
}

// tellCommand sends text to a ticket's worker through the running loop, as req says.
func tellCommand(ctx context.Context, opts Options, req loop.Request) error {
	resp, err := loop.Ask(ctx, opts.StateDir, req)
	if errors.Is(err, loop.ErrNotRunning) {
		return notRunning()
	}
	if err != nil {
		return err
	}
	if resp.Error != "" {
		return errors.New(resp.Error)
	}
	for _, line := range resp.Lines {
		_, _ = fmt.Fprintln(opts.Stdout, line)
	}
	return nil
}

// cycleCommand prints what the latest cycle wants and holds, from history.
func cycleCommand(opts Options) error {
	cfg, err := loadConfig(opts)
	if err != nil {
		return err
	}
	rows, err := history.LatestCycle(cfg.History.Dir)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(opts.Stdout, 0, 0, 2, ' ', 0)
	for _, r := range rows {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.State, r.Subject, r.Action, r.Rule, r.Detail)
	}
	return tw.Flush()
}
