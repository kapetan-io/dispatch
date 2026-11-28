package world_test

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kapetan-io/dispatch/internal/world"
)

// Package exception: codec of saved history. A replay of the saved segment decides the same
// actions whatever its worker's tree, workspace, pane, tab and session read as, so only reading
// the world back shows that history main wrote keeps those fields.
func TestAWorldSavedByMainReadsBackItsWorker(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "..", "testdata", "main-6d04c44", "events-20261009T120000Z.jsonl"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	var read struct {
		Line  string      `json:"line"`
		World world.World `json:"world"`
	}
	for lines.Scan() {
		require.NoError(t, json.Unmarshal(lines.Bytes(), &read))
		if read.Line == "read" {
			break
		}
	}
	require.NoError(t, lines.Err())
	require.Equal(t, "read", read.Line)

	const root = "/private/var/folders/yj/mc5s1dgs4_59bc_q5j5wjp500000gn/T/TestZZGen2423996970/001"
	assert.Equal(t, world.Worker{
		State:       world.Idle,
		TreePath:    root + "/trees/ENG-1",
		RepoDir:     root + "/repo",
		WorkspaceID: "w-ENG-1",
		PaneID:      "w-ENG-1:p1",
		TabID:       "w-ENG-1:t1",
		Session:     "worker",
	}, read.World.Workers["ENG-1"])
}
