package dispatch_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The segment was written by main at commit 6d04c44, before workers moved behind the Machine
// port. Its own rules use record kinds that no longer exist, so it replays with today's.
func TestReplayOfHistorySavedByMainMatchesWithTodaysRules(t *testing.T) {
	t.Parallel()
	d := newDispatch(t, dispatchOptions{RepoSettings: autoMergeSetting})
	d.SavedFromMain("main-6d04c44")

	cycles, matched := replayOf(t, d, "--rules", shippedRules(t))

	assert.Equal(t, 2, cycles)
	assert.Equal(t, cycles, matched)
}
