package herdr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// appOrca is where the Orca app keeps the orca command, which Orca puts on PATH only inside its own terminals.
const appOrca = "/Applications/Orca.app/Contents/Resources/bin/orca"

// ErrOrcaNotRunning means no Orca answered. Dispatch never starts it.
var ErrOrcaNotRunning = errors.New("Orca is not running, and dispatch never starts it: open Orca")

// orcaNotRunning is the code orca gives when it finds no running Orca to talk to.
const orcaNotRunning = "runtime_unavailable"

// orcaReply is the envelope every `orca ... --json` prints, on success and on failure.
type orcaReply struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// find is the orca command, found on PATH first and then in the Orca app.
func (o *Orca) find() (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.bin != "" {
		return o.bin, nil
	}
	for _, candidate := range []string{"orca", appOrca} {
		if path, err := o.env.LookPath(candidate); err == nil {
			o.bin = path
			return path, nil
		}
	}
	return "", fmt.Errorf("no orca command on PATH or at %s", appOrca)
}

// call runs `orca <args> --json` and decodes its result into out. A refusal comes back as a
// *Refusal with Orca's code, and a missing Orca as ErrOrcaNotRunning.
func (o *Orca) call(ctx context.Context, out any, args ...string) error {
	bin, err := o.find()
	if err != nil {
		return err
	}
	cmd := o.env.Command(ctx, bin, append(args, "--json")...)
	// An orca wrapped in a script leaves a child holding stdout after the timeout kills the script.
	cmd.WaitDelay = time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, runErr := cmd.Output()
	command := "orca:" + strings.Join(orcaWords(args), ":")
	var reply orcaReply
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &reply); err != nil {
		if runErr != nil {
			return fmt.Errorf("while running orca %s: %w: %s", strings.Join(orcaWords(args), " "), runErr, strings.TrimSpace(stderr.String()))
		}
		return fmt.Errorf("while reading orca %s output: %w", strings.Join(orcaWords(args), " "), err)
	}
	if reply.Error != nil || !reply.OK {
		refusal := &Refusal{Command: command}
		if reply.Error != nil {
			refusal.Code, refusal.Message = reply.Error.Code, reply.Error.Message
		}
		if refusal.Code == orcaNotRunning {
			return ErrOrcaNotRunning
		}
		return refusal
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(reply.Result, out); err != nil {
		return fmt.Errorf("while reading orca %s result: %w", strings.Join(orcaWords(args), " "), err)
	}
	return nil
}

// orcaWords is the subcommand of an orca command line, the words before its first flag.
func orcaWords(args []string) []string {
	for i, arg := range args {
		if strings.HasPrefix(arg, "-") {
			return args[:i]
		}
	}
	return args
}

// orcaGone reports whether err says the terminal, worktree or repo is not there.
func orcaGone(err error) bool {
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		return false
	}
	switch refusal.Code {
	case "terminal_handle_stale", "terminal_not_found", "worktree_not_found", "repo_not_found":
		return true
	}
	return false
}
