//go:build tests_slow

package dispatch_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kapetan-io/dispatch/internal/config"
	"github.com/kapetan-io/dispatch/internal/httpservicetest"
)

// The tests here are slow because each runs a real launch into the review clone's pool, about 1.3s alone.

// peerReview is a dispatch running rules/peer-review.ts, with a review clone of acme/widgets whose
// origin holds PR 7, and a teammate's PR 7 in the inbox.
type peerReview struct {
	*Dispatch
	github *httpservicetest.Fake
	review string // the review clone
	tree   string // the one tree in the review clone's pool
	head   string // PR 7's head commit
}

func newPeerReview(t *testing.T) *peerReview {
	t.Helper()
	review := filepath.Join(t.TempDir(), "dispatch-review")
	// The inbox matches a clone by its chosen remote on github.com, and the launcher fetches a Start PR
	// from origin, so the main clone names GitHub under upstream.
	d := newDispatch(t, dispatchOptions{Env: launchEnv, Launcher: builtinLauncher, Config: localOn,
		Rules:        shippedRulesAnd(t, importPeerReview),
		RepoSettings: "review_dir = \"" + review + "\"\ngithub_remote = \"upstream\"\n"})
	d.config(d.extra + githubConfig)
	d.http = httpservicetest.New(map[string]config.HTTPService{"github": {BaseURL: "https://api.github.com"}})
	d.http.Token("github", "gho_peer_review")
	d.StartBeforeTheEvents()
	d.Trees.Pooled()
	hintGit(t, d.Repo, "remote", "add", "upstream", "git@github.com:acme/widgets.git")

	copyPlainRepo(t, review)
	require.NoError(t, os.WriteFile(filepath.Join(review, "treehouse.toml"), []byte("max_trees = 4\n"), 0o644))
	hintGit(t, review, "remote", "add", "upstream", "git@github.com:acme/widgets.git")
	head := pullHead(t, review, 7)
	tree := filepath.Join(d.dir, "review-tree")
	hintGit(t, review, "worktree", "add", "-q", "--detach", tree)
	d.tools.Treehouse.AddTree(review, tree)

	p := &peerReview{Dispatch: d, github: d.http, review: review, tree: tree, head: head}
	p.pull(`"state":"open","draft":false`)
	d.http.Respond("github", "GET", "/user", 200, `{"login":"me"}`)
	d.Tools().Inbox.Put("1", thread("subscribed", true, "2026-11-29T09:00:00Z", "acme/widgets", "Fix the widget"))
	return p
}

// pull sets GitHub's answer for PR 7, a teammate's PR at head, with fields such as state and draft.
func (p *peerReview) pull(fields string) {
	p.github.Respond("github", "GET", pull7, 200, `{`+fields+`,"head":{"sha":"`+p.head+`"},"user":{"login":"teammate","type":"User"}}`)
}

// pullHead gives the clone an origin whose refs/pull/<n>/head holds a commit no branch holds, as
// GitHub keeps a PR. It returns that commit.
func pullHead(t *testing.T, clone string, n int) string {
	t.Helper()
	remote := filepath.Join(filepath.Dir(clone), "review-remote.git")
	hintGit(t, filepath.Dir(clone), "init", "-q", "--bare", remote)
	hintGit(t, clone, "remote", "add", "origin", remote)
	hintGit(t, clone, "push", "-q", "origin", "main")
	hintGit(t, clone, "switch", "-q", "-c", "teammate-work")
	hintGit(t, clone, "-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "-q", "--allow-empty", "-m", "teammate work")
	head := revParse(t, clone, "HEAD")
	hintGit(t, clone, "switch", "-q", "main")
	hintGit(t, clone, "branch", "-q", "-D", "teammate-work")
	hintGit(t, clone, "push", "-q", "origin", head+":refs/heads/tmp")
	hintGit(t, remote, "update-ref", "refs/pull/"+strconv.Itoa(n)+"/head", head)
	hintGit(t, remote, "update-ref", "-d", "refs/heads/tmp")
	return head
}

func (p *peerReview) reviewTreeHolder() string {
	p.t.Helper()
	trees, err := p.tools.Treehouse.Trees(context.Background(), p.review)
	require.NoError(p.t, err)
	require.Len(p.t, trees, 1)
	return trees[0].LeaseHolder
}

func TestATeammatesPRInTheInboxGetsAPeerReviewWorkerInTheReviewCloneAtThePRsHead(t *testing.T) {
	t.Parallel()
	p := newPeerReview(t)

	p.Tick()
	p.Tick()

	assert.Equal(t, []string{"LOC-1"}, ids(p.ticketOut("list", "--label", "review", "--attr", "pr=acme/widgets#7", "--status", "In Review")))
	assert.Equal(t, "LOC-1", p.reviewTreeHolder())
	assert.Equal(t, p.head, revParse(t, p.tree, "HEAD"))
	// and took no tree from the build pool
	assert.Empty(t, p.leasedTo("LOC-1"))
	kicked := p.fakes().Multiplexer.Kicked()
	require.Len(t, kicked, 1)
	assert.True(t, strings.HasSuffix(kicked[0], "|/dispatch:peer-review LOC-1"), kicked[0])
}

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

// pushNewHead moves PR 7's head on origin to a new commit that no branch holds, as a teammate's push to
// a fork's branch does, and returns it.
func (p *peerReview) pushNewHead(t *testing.T) string {
	t.Helper()
	hintGit(t, p.review, "switch", "-q", "--detach", p.head)
	hintGit(t, p.review, "-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "-q", "--allow-empty", "-m", "teammate push")
	head := revParse(t, p.review, "HEAD")
	hintGit(t, p.review, "switch", "-q", "main")
	hintGit(t, p.review, "push", "-q", "origin", "+"+head+":refs/pull/7/head")
	return head
}

func TestAPeerReviewTreeAtALaterPRHeadIsReturnedWhenThePRMerges(t *testing.T) {
	t.Parallel()
	p := newPeerReview(t)
	p.ticketOut("create", "local", "--repo", "dispatch-review", "--title", "Review acme/widgets#7", "--label", "review",
		"--attr", "pr=acme/widgets#7", "--start-pr", "7", "--status", "In Review")
	p.Tick()
	require.Equal(t, "LOC-1", p.reviewTreeHolder())
	// The worker reviews the PR's later head by commit id, and no remote-tracking ref holds it.
	later := p.pushNewHead(t)
	hintGit(t, p.tree, "fetch", "-q", "origin", "refs/pull/7/head")
	hintGit(t, p.tree, "checkout", "-q", "--detach", later)

	p.pull(`"state":"closed","draft":false,"merged":true`)
	p.Tick()

	assert.Equal(t, "Done", p.statusOf("LOC-1"))
	assert.Empty(t, p.reviewTreeHolder())
}

func TestAPeerReviewTreeKeepsItsWorkersOwnCommitOnTopOfThePRHead(t *testing.T) {
	t.Parallel()
	p := newPeerReview(t)
	p.ticketOut("create", "local", "--repo", "dispatch-review", "--title", "Review acme/widgets#7", "--label", "review",
		"--attr", "pr=acme/widgets#7", "--start-pr", "7", "--status", "In Review")
	p.Tick()
	require.Equal(t, "LOC-1", p.reviewTreeHolder())
	later := p.pushNewHead(t)
	hintGit(t, p.tree, "fetch", "-q", "origin", "refs/pull/7/head")
	hintGit(t, p.tree, "checkout", "-q", "--detach", later)
	hintGit(t, p.tree, "-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "-q", "--allow-empty", "-m", "worker experiment")

	p.pull(`"state":"closed","draft":false,"merged":true`)
	res := p.Run("tick")

	require.ErrorContains(t, res.Err, "1 commit on a detached HEAD that no remote has")
	assert.Equal(t, "LOC-1", p.reviewTreeHolder())
}
