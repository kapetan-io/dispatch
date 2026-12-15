package repocheck

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/kapetan-io/dispatch"
	"github.com/kapetan-io/dispatch/internal/environment"
)

// generatedFiles are the files under rules/ that `dispatch rules init` generates from the Go types.
var generatedFiles = []string{"types/dispatch.d.ts", "types/testing.d.ts", "config.schema.json"}

// generated reports each committed generated file that differs from what `dispatch rules init` writes with no
// config, which is what a change to a Go type, an action, an event or a config key leaves stale. With update it
// rewrites them.
func generated(ctx context.Context, root string, update bool) ([]string, error) {
	scratch, err := os.MkdirTemp("", "repocheck")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()

	out := filepath.Join(scratch, "rules")
	var stderr bytes.Buffer
	err = dispatch.Run(ctx, []string{"rules", "init", out}, dispatch.Options{
		ConfigPath: filepath.Join(scratch, "no-config.toml"),
		StateDir:   filepath.Join(scratch, "state"),
		Dir:        scratch,
		Env:        environment.Environment{"HOME=" + scratch, "PATH=" + os.Getenv("PATH")},
		Stdout:     io.Discard,
		Stderr:     &stderr,
	})
	if err != nil {
		return nil, fmt.Errorf("dispatch rules init: %w: %s", err, stderr.String())
	}

	var problems []string
	for _, name := range generatedFiles {
		want, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			return nil, err
		}
		path := filepath.Join(root, "rules", name)
		if update {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(path, want, 0o644); err != nil {
				return nil, err
			}
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			problems = append(problems, fmt.Sprintf("rules/%s is stale or missing. Run `go run ./cmd/repocheck -update generated` and commit it", name))
		}
	}
	return problems, nil
}
