package repocheck

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// quietHooks are the hook commands allowed to end in `exec dispatch <name>`, because each of those subcommands
// returns success on every path, so the exec cannot fail the session.
var quietHooks = []string{"record-stop", "ticket-hint"}

const hooksFile = "hooks/hooks.json"

// hooks reports a hook command that can fail the Claude Code session it runs in. Every hook runs in every session on
// the machine, so a command must exit 0 when dispatch is not installed and must swallow the failure of the dispatch
// subcommand it runs.
func hooks(_ context.Context, root string, _ bool) ([]string, error) {
	body, err := os.ReadFile(filepath.Join(root, hooksFile))
	if err != nil {
		return nil, err
	}
	var plugin struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(body, &plugin); err != nil {
		return nil, fmt.Errorf("%s: %w", hooksFile, err)
	}

	const guard = "command -v dispatch >/dev/null 2>&1 || exit 0; "
	var problems []string
	for event, groups := range plugin.Hooks {
		for _, group := range groups {
			for _, hook := range group.Hooks {
				command := hook.Command
				rest, guarded := strings.CutPrefix(command, guard)
				switch {
				case !guarded:
					problems = append(problems, fmt.Sprintf("%s: the %s command %q must start with %q, so a machine without dispatch gets no hook error", hooksFile, event, command, strings.TrimSuffix(guard, " ")))
				case strings.HasSuffix(rest, "2>/dev/null; exit 0"):
				case isQuietExec(rest):
				default:
					problems = append(problems, fmt.Sprintf("%s: the %s command %q can fail the session. End it with \"2>/dev/null; exit 0\", or exec one of %s, which never fail", hooksFile, event, command, strings.Join(quietHooks, ", ")))
				}
			}
		}
	}
	slices.Sort(problems)
	return problems, nil
}

func isQuietExec(command string) bool {
	name, ok := strings.CutPrefix(command, "exec dispatch ")
	return ok && slices.Contains(quietHooks, name)
}
