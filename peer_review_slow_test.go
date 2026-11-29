//go:build tests_slow

package dispatch_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Slow because it needs a real launch to lease a tree, then a merge to return it: about 1.1s alone.
func TestAPeerReviewFinishesAndReturnsItsTreeWhenThePRMerges(t *testing.T) {
	t.Parallel()
	p := newPeerReview(t)
	// Filed by hand, as a manage session does, so the test needs no tick for the inbox rule.
	p.ticketOut("create", "local", "--repo", "dispatch-review", "--title", "Review acme/widgets#7", "--label", "review",
		"--attr", "pr=acme/widgets#7", "--start-pr", "7", "--status", "In Review")
	p.Tick()
	require.Equal(t, "LOC-1", p.reviewTreeHolder())

	p.pull(`"state":"closed","draft":false,"merged":true`)
	p.Tick()

	assert.Equal(t, "Done", p.statusOf("LOC-1"))
	assert.Empty(t, p.reviewTreeHolder())
}
