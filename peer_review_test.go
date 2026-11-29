package dispatch_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kapetan-io/dispatch/internal/config"
	"github.com/kapetan-io/dispatch/internal/httpservicetest"
)

const (
	importPeerReview = `import "./peer-review";`
	githubConfig     = "\n[http.github]\nbase_url = \"https://api.github.com\"\ntoken_command = \"gh auth token\"\n"
	pull7            = "/repos/acme/widgets/pulls/7"
)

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

// pull sets GitHub's answer for PR 7, a teammate's PR at head.
func (p *peerReview) pull(state string) {
	p.github.Respond("github", "GET", pull7, 200, `{`+state+`,"head":{"sha":"`+p.head+`"},"user":{"login":"teammate","type":"User"}}`)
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

func TestATeammatesPRInTheInboxGetsAReviewWorkerInTheReviewCloneAtThePRsHead(t *testing.T) {
	t.Parallel()
	p := newPeerReview(t)

	p.Tick()
	p.Tick()

	assert.Equal(t, []string{"LOC-1"}, ids(p.ticketOut("list", "--label", "review", "--attr", "pr=acme/widgets#7", "--status", "In Review")))
	assert.Equal(t, "LOC-1", p.reviewTreeHolder())
	assert.Equal(t, p.head, revParse(t, p.tree, "HEAD"))
	assert.Empty(t, p.leasedTo("LOC-1"))
	kicked := p.fakes().Multiplexer.Kicked()
	require.Len(t, kicked, 1)
	assert.True(t, strings.HasSuffix(kicked[0], "|/dispatch:peer-review LOC-1"), kicked[0])
}

func TestAPeerReviewTicketSurvivesARotationAndARestartAlone(t *testing.T) {
	t.Parallel()
	// No launcher, so the ticket keeps no tree and the test reads only the filing rule.
	review := filepath.Join(t.TempDir(), "dispatch-review")
	cloneAt(t, review, map[string]string{"upstream": "git@github.com:acme/widgets.git"})
	d := newDispatch(t, dispatchOptions{Config: localOn, Rules: shippedRulesAnd(t, importPeerReview),
		RepoSettings: "review_dir = \"" + review + "\"\ngithub_remote = \"upstream\"\n"})
	d.config(d.extra + githubConfig)
	d.http = httpservicetest.New(map[string]config.HTTPService{"github": {BaseURL: "https://api.github.com"}})
	d.http.Token("github", "gho_peer_review")
	d.http.Respond("github", "GET", pull7, 200, `{"state":"open","draft":false,"head":{"sha":"h1"},"user":{"login":"teammate","type":"User"}}`)
	d.http.Respond("github", "GET", "/user", 200, `{"login":"me"}`)
	d.StartBeforeTheEvents()
	cloneAt(t, d.Repo, map[string]string{"upstream": "git@github.com:acme/widgets.git"})
	d.Tools().Inbox.Put("1", thread("subscribed", true, "2026-11-29T09:00:00Z", "acme/widgets", "Fix the widget"))
	d.Tick()
	require.Equal(t, []string{"LOC-1"}, ids(d.ticketOut("list", "--label", "review")))

	// The new history segment drops the create's receipt, so only the search keeps a second ticket away.
	d.Advance(7 * time.Hour)
	d.Restart()
	d.Tools().Inbox.Put("1", thread("mention", true, "2026-11-29T15:00:00Z", "acme/widgets", "Fix the widget"))
	d.Tick()

	assert.Equal(t, []string{"LOC-1"}, ids(d.ticketOut("list", "--label", "review", "--all")))
}
