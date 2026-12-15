// Package repocheck holds the checks on files the repo commits that no dispatch command exercises:
// the generated declarations and schema against the Go types, the config reference in docs/config.md against
// the config struct, the plugin manifest against the marketplace file, the hook commands against the rule
// that a hook never fails the session it runs in, and the Go tests against the rule that a test reads
// no repo file that is not Go source, test data or shipped product.
package repocheck

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Options carries the command's output streams.
type Options struct {
	Stdout io.Writer
	Stderr io.Writer
}

// check is one named check. It returns one line per problem, each naming the file at fault.
type check struct {
	name string
	run  func(ctx context.Context, root string, update bool) ([]string, error)
}

var checks = []check{
	{"generated", generated},
	{"config-reference", configReference},
	{"plugin-manifest", pluginManifest},
	{"hooks", hooks},
	{"test-reads", testReads},
}

// Run runs the named checks, or every check when none is named, against the repo at -root. With
// -update, the generated check rewrites the generated files instead of reporting them. It returns 0
// when nothing is wrong, 1 when a check reported a problem and 2 when a check could not run.
func Run(ctx context.Context, args []string, opts Options) int {
	flags := flag.NewFlagSet("repocheck", flag.ContinueOnError)
	flags.SetOutput(opts.Stderr)
	root := flags.String("root", ".", "the repo to check")
	update := flags.Bool("update", false, "rewrite the generated files instead of reporting the ones that are stale")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if _, err := os.Stat(filepath.Join(*root, "go.mod")); err != nil {
		fmt.Fprintf(opts.Stderr, "repocheck: -root %q has no go.mod, so it is not the repo root\n", *root)
		return 2
	}
	var names []string
	for _, c := range checks {
		names = append(names, c.name)
	}
	selected := flags.Args()
	for _, name := range selected {
		if !slices.Contains(names, name) {
			fmt.Fprintf(opts.Stderr, "repocheck: no check named %q, the checks are %s\n", name, strings.Join(names, ", "))
			return 2
		}
	}

	code := 0
	for _, c := range checks {
		if len(selected) > 0 && !slices.Contains(selected, c.name) {
			continue
		}
		problems, err := c.run(ctx, *root, *update)
		if err != nil {
			fmt.Fprintf(opts.Stderr, "repocheck %s: %v\n", c.name, err)
			return 2
		}
		for _, p := range problems {
			fmt.Fprintf(opts.Stdout, "%s: %s\n", c.name, p)
		}
		if len(problems) > 0 {
			code = 1
		}
	}
	if code == 1 {
		fmt.Fprintln(opts.Stderr, "repocheck: the repo has problems, listed above")
	}
	return code
}
