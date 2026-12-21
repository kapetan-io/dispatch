package herdr

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/kapetan-io/dispatch/internal/lock"
)

// orcaWorker is what dispatch keeps of a worker terminal it started in Orca. Orca has no labels on
// a terminal, and its own agent id is not the harness session, so the record is the only place
// that says a terminal is a worker's. Its file in the state dir is named for the terminal's handle.
type orcaWorker struct {
	// Tree is the path as the launcher spelled it.
	Tree string `json:"tree"`
	// Session is the harness session the worker was launched on, "" when the harness can't choose one.
	Session string `json:"session,omitempty"`
	// PaneKey is Orca's key of the terminal's pane, which `orca agent list` names an agent by.
	PaneKey string `json:"pane_key"`
	// Tab is Orca's id of the terminal's tab.
	Tab string `json:"tab"`
	// Resumed is true when the worker was started on the session of an earlier one.
	Resumed bool `json:"resumed,omitempty"`
	// Ended is true once dispatch saw the terminal's program end. A reboot makes a pane whose
	// program ended look like one whose program it took, and only this keeps it from a resume.
	Ended bool `json:"ended,omitempty"`
}

// orcaHandle is the shape of a handle a record may be named for. A hook reads the handle from its
// environment, so nothing else may become a path.
var orcaHandle = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func (o *Orca) recordDir() string { return filepath.Join(o.stateDir, "orca-workers") }

// worker is the record of the worker started in the terminal handle, false when dispatch started none there.
func (o *Orca) worker(handle string) (orcaWorker, bool) {
	if !orcaHandle.MatchString(handle) {
		return orcaWorker{}, false
	}
	raw, err := os.ReadFile(filepath.Join(o.recordDir(), handle+".json"))
	if err != nil {
		return orcaWorker{}, false
	}
	var w orcaWorker
	if json.Unmarshal(raw, &w) != nil || w.Tree == "" {
		return orcaWorker{}, false
	}
	return w, true
}

// workers is every worker record, by handle.
func (o *Orca) workers() (map[string]orcaWorker, error) {
	entries, err := os.ReadDir(o.recordDir())
	if errors.Is(err, os.ErrNotExist) {
		return map[string]orcaWorker{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("while reading the Orca worker records: %w", err)
	}
	out := map[string]orcaWorker{}
	for _, e := range entries {
		handle, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		if w, ok := o.worker(handle); ok {
			out[handle] = w
		}
	}
	return out, nil
}

// keepWorker writes the record of the worker in handle, replacing the file whole so a hook never reads half of one.
func (o *Orca) keepWorker(handle string, w orcaWorker) error {
	if !orcaHandle.MatchString(handle) {
		return fmt.Errorf("orca returned the terminal handle %q, which can't name a worker record", handle)
	}
	if err := os.MkdirAll(o.recordDir(), 0o755); err != nil {
		return fmt.Errorf("while creating the Orca worker records directory: %w", err)
	}
	raw, err := json.Marshal(w)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(o.recordDir(), ".record-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(o.recordDir(), handle+".json"))
}

// forgetWorker removes the record of the worker in handle. A record already gone is not an error.
// markEnded marks the record of handle Ended, holding the structure lock so a start or close that
// forgets the record in the meantime doesn't get it written back. When a start or close holds the
// lock it leaves the mark to the next read rather than wait.
func (o *Orca) markEnded(handle string) {
	held, err := lock.Acquire(o.lockPath())
	if err != nil {
		return
	}
	defer func() { _ = held.Release() }()
	if w, ok := o.worker(handle); ok && !w.Ended {
		w.Ended = true
		_ = o.keepWorker(handle, w)
	}
}

func (o *Orca) forgetWorker(handle string) error {
	err := os.Remove(filepath.Join(o.recordDir(), handle+".json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("while removing the Orca worker record of %s: %w", handle, err)
	}
	return nil
}
