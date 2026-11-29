package dispatch_test

import (
	"path/filepath"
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

func TestARotationAndARestartFileNoSecondPeerReviewTicketForAPR(t *testing.T) {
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
