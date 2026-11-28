package dispatch_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigRefusesAReviewDirThatWouldShareAClonePoolOrLabel(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		config  string
		wantErr string
	}{
		{
			name:    "OwnPath",
			config:  "[repos.api]\npath = \"/src/api\"\nreview_dir = \"/src/api/\"\n",
			wantErr: "repos.api.review_dir and repos.api.path are the same directory /src/api",
		},
		{
			name:    "OtherRepoPath",
			config:  "[repos.api]\npath = \"/src/api\"\nreview_dir = \"/src/web\"\n[repos.web]\npath = \"/src/web\"\n",
			wantErr: "repos.api.review_dir and repos.web.path are the same directory /src/web",
		},
		{
			name: "OtherReviewDir",
			config: "[repos.api]\npath = \"/src/api\"\nreview_dir = \"/src/shared-review\"\n" +
				"[repos.web]\npath = \"/src/web\"\nreview_dir = \"/src/shared-review\"\n",
			wantErr: "repos.web.review_dir and repos.api.review_dir are the same directory /src/shared-review",
		},
		{
			name:    "SameDirectoryName",
			config:  "[repos.api]\npath = \"/src/api\"\nreview_dir = \"/reviews/api\"\n",
			wantErr: "repos.api.review_dir /reviews/api has the same directory name as repos.api.path",
		},
		{
			name:    "LabelHeldByATable",
			config:  "[repos.api]\npath = \"/src/api\"\nreview_dir = \"/src/api-review\"\n[repos.API-Review]\npath = \"/src/other\"\n",
			wantErr: "repos.api.review_dir names a review clone labeled api-review, and [repos.API-Review] already holds that label",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			d := newDispatch(t, dispatchOptions{OwnRepos: true, Config: test.config})

			res := d.Run("cycle")

			require.ErrorContains(t, res.Err, "while reading config "+d.ConfigPath()+": ")
			require.ErrorContains(t, res.Err, test.wantErr)
		})
	}
}

func TestConfigComparesAReviewDirToAPathAfterHomeExpansion(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	d := newDispatch(t, dispatchOptions{
		OwnRepos: true,
		Env:      map[string]string{"HOME": home},
		Config:   "[repos.api]\npath = \"" + home + "/src/api\"\nreview_dir = \"~/src/web\"\n[repos.web]\npath = \"" + home + "/src/web\"\n",
	})

	res := d.Run("cycle")

	require.ErrorContains(t, res.Err, "repos.api.review_dir and repos.web.path are the same directory "+home+"/src/web")
}

const peekReviewClone = `whenever({ name: "peek", each: "ticket", if: () => true,
  then: (t, ctx) => ctx.notify.queueSend(t, [
    String(ctx.config.hasRepo("dispatch-review")),
    String(ctx.config.repos["dispatch"]?.review_dir),
    String(ctx.config.repos["dispatch-review"]?.path),
    String(ctx.config.repos["dispatch-review"]?.review_dir),
    String(ctx.config.repos["dispatch-review"]?.auto_merge),
  ].join(" "), { once: ["peek", t.id] }) });`

func TestRulesSeeAReviewCloneAsARepoWithItsReposSettings(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	d := newDispatch(t, dispatchOptions{
		Env:          map[string]string{"HOME": home},
		Rules:        rule(peekReviewClone),
		RepoSettings: "auto_merge = true\nreview_dir = \"~/dispatch-review\"\n",
	})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))

	d.Tick()

	assert.Equal(t, []string{"true " + home + "/dispatch-review " + home + "/dispatch-review  true"}, d.Followed.Told())
}

func TestRulesSeeNoReviewCloneWhenReviewDirIsUnsetOrEmpty(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		settings string
		want     string
	}{
		{name: "unset", settings: "", want: "false  undefined undefined undefined"},
		{name: "empty", settings: "review_dir = \"\"\n", want: "false  undefined undefined undefined"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			d := newDispatch(t, dispatchOptions{Rules: rule(peekReviewClone), RepoSettings: test.settings})
			d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))

			d.Tick()

			assert.Equal(t, []string{test.want}, d.Followed.Told())
		})
	}
}

func TestAnInboxItemOfARepoWithAReviewCloneCarriesTheRepoLabel(t *testing.T) {
	t.Parallel()
	review := filepath.Join(t.TempDir(), "dispatch-review")
	d := newDispatch(t, dispatchOptions{Rules: rule(tellRepo), RepoSettings: "review_dir = \"" + review + "\"\n"})
	sentry := d.Services.Sentry()
	sentry.Respond("sentry", "POST", "/repo", 200, "{}")
	cloneAt(t, d.Repo, map[string]string{"origin": "git@github.com:acme/widgets.git"})
	cloneAt(t, review, map[string]string{"origin": "git@github.com:acme/widgets.git"})
	d.Tools().Inbox.Put("1", thread("mention", true, "2026-10-31T09:00:00Z", "acme/widgets", "Fix"))

	d.Tick()

	assert.Equal(t, []string{`{"id":"1","repo":"dispatch"}`}, postBodies(sentry, "/repo"))
}

func TestReplayOfARunWithAReviewCloneReportsEveryCycleTheSameAsLive(t *testing.T) {
	t.Parallel()
	review := filepath.Join(t.TempDir(), "dispatch-review")
	d := newDispatch(t, dispatchOptions{Rules: rule(tellRepo + peekReviewClone), RepoSettings: "review_dir = \"" + review + "\"\n"})
	sentry := d.Services.Sentry()
	sentry.Respond("sentry", "POST", "/repo", 200, "{}")
	cloneAt(t, d.Repo, map[string]string{"origin": "git@github.com:acme/widgets.git"})
	cloneAt(t, review, map[string]string{"origin": "git@github.com:acme/widgets.git"})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))
	d.Tools().Inbox.Put("1", thread("mention", true, "2026-10-31T09:00:00Z", "acme/widgets", "Fix"))
	d.Tick()
	d.Tools().Inbox.Put("2", thread("mention", true, "2026-10-31T09:05:00Z", "acme/widgets", "Other"))
	d.Advance(5 * time.Minute)
	d.Tick()
	d.Stop()
	require.Equal(t, []string{`{"id":"1","repo":"dispatch"}`, `{"id":"2","repo":"dispatch"}`}, postBodies(sentry, "/repo"))

	cycles, matched := replayOf(t, d)

	assert.Greater(t, cycles, 1)
	assert.Equal(t, cycles, matched)
}

func TestRepoSettingsInAReviewClonePrintsTheTableOfItsRepo(t *testing.T) {
	t.Parallel()
	clone := newHintRepo(t)
	review := newHintRepo(t)
	d := newDispatch(t, dispatchOptions{OwnRepos: true, Config: "[repos.dispatch]\npath = \"" + clone + "\"\nauto_merge = true\nreview_dir = \"" + review + "\"\n"})

	res := d.RunIn(review, "repo-settings")

	require.NoError(t, res.Err)
	assert.Equal(t, "[repos.dispatch]\n"+
		"path = \""+clone+"\"\n"+
		"open_pr_as = \"open\"\n"+
		"ignore_comment_authors = []\n"+
		"ignore_optional_checks = false\n"+
		"approval_checks = []\n"+
		"auto_merge = true\n"+
		"review_dir = \""+review+"\"\n", res.Stdout)
}

func TestALocalTicketForAReviewCloneLeasesATreeFromTheReviewClonesPool(t *testing.T) {
	t.Parallel()
	review := filepath.Join(t.TempDir(), "dispatch-review")
	d := newDispatch(t, dispatchOptions{Env: launchEnv, Launcher: builtinLauncher, Config: localOn, RepoSettings: "review_dir = \"" + review + "\"\n"})
	d.StartBeforeTheEvents()
	buildTree := d.Trees.Pooled()
	copyPlainRepo(t, review)
	require.NoError(t, os.WriteFile(filepath.Join(review, "treehouse.toml"), []byte("max_trees = 4\n"), 0o644))
	reviewTree := filepath.Join(d.dir, "review-tree")
	hintGit(t, review, "worktree", "add", "-q", "--detach", reviewTree)
	d.tools.Treehouse.AddTree(review, reviewTree)
	id := d.ticketOut("create", "local", "--repo", "dispatch-review", "--title", "review", "--status", "In Progress")
	require.Equal(t, "LOC-1\n", id)

	d.Tick()

	trees, err := d.tools.Treehouse.Trees(context.Background(), review)
	require.NoError(t, err)
	require.Len(t, trees, 1)
	assert.Equal(t, "LOC-1", trees[0].LeaseHolder)
	assert.Equal(t, "loc-1-review", branchIn(t, reviewTree))
	assert.Empty(t, d.leasedTo("LOC-1"))
	assert.NotEqual(t, "loc-1-review", branchIn(t, buildTree))
}

func TestARuleScenarioThatSetsReviewDirGetsTheReviewClone(t *testing.T) {
	t.Parallel()
	files := rule(tellRepo + `
whenever({ name: "clone", each: "dispatch", if: (_, ctx) => ctx.config.hasRepo("dispatch-review"),
  then: (_, ctx) => ctx.http.queuePost("sentry", "/clone", { path: ctx.config.repos["dispatch-review"]?.path }, { once: ["clone"] }) });`)
	files["clone.test.ts"] = `import { scenario, pool, inbox, rulesFrom } from "dispatch/testing";
const rules = rulesFrom("./dispatch");

scenario(rules, "a review clone is a repo whose inbox items carry its repo's label", s => {
  s.config({ http: { sentry: { baseUrl: "https://sentry.test/api/0" } }, repos: { dispatch: { reviewDir: "/work/dispatch-review" } } });
  s.given(pool("dispatch", { github: "acme/widgets" }), pool("dispatch-review", { github: "acme/widgets" }), inbox("t1", { repoName: "acme/widgets" }));
  s.start();
  s.expect([["repo", "post", "sentry"], ["clone", "post", "sentry"]]);
});

scenario(rules, "without reviewDir there is no review clone", s => {
  s.config({ http: { sentry: { baseUrl: "https://sentry.test/api/0" } } });
  s.given(pool("dispatch", { github: "acme/widgets" }), inbox("t1", { repoName: "acme/widgets" }));
  s.start();
  s.expect([["repo", "post", "sentry"]]);
});
`
	d := newDispatch(t, dispatchOptions{Rules: files})
	d.Services.Sentry()

	res := d.Run("rules", "test")

	require.NoError(t, res.Err, res.Stdout)
	assert.Contains(t, res.Stdout, "ok   clone.test.ts: a review clone is a repo whose inbox items carry its repo's label")
	assert.Contains(t, res.Stdout, "ok   clone.test.ts: without reviewDir there is no review clone")
}

func TestRulesSeeNoMarkThatAReviewCloneIsDerived(t *testing.T) {
	t.Parallel()
	review := filepath.Join(t.TempDir(), "dispatch-review")
	d := newDispatch(t, dispatchOptions{
		Rules: rule(`whenever({ name: "keys", each: "ticket", if: () => true,
  then: (t, ctx) => ctx.notify.queueSend(t, [
    Object.keys(ctx.config.repos["dispatch"] ?? {}).sort().join(","),
    Object.keys(ctx.config.repos["dispatch-review"] ?? {}).sort().join(","),
  ].join(" "), { once: ["keys", t.id] }) });`),
		RepoSettings: "review_dir = \"" + review + "\"\n",
	})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))

	d.Tick()

	const keys = "approval_checks,auto_merge,design,github_remote,ignore_comment_authors,ignore_optional_checks,open_pr_as,path,review_dir,worker"
	assert.Equal(t, []string{keys + " " + keys}, d.Followed.Told())
}

func TestReplayDerivesAReviewCloneFromARecordedConfigThatLoadWouldRefuse(t *testing.T) {
	t.Parallel()
	review := filepath.Join(t.TempDir(), "dispatch-review")
	d := newDispatch(t, dispatchOptions{RepoSettings: "review_dir = \"" + review + "\"\n"})
	d.Linear.Tickets(ticket("ENG-1", "In Progress", "dispatch"))
	d.Tick()
	d.Stop()
	// A review_dir equal to its repo's path, which Load refuses and Parse must still read.
	d.EditHistory(`review_dir = \"`+review+`\"`, `review_dir = \"`+d.Repo+`\"`)

	cycles, matched := replayOf(t, d)

	assert.Positive(t, cycles)
	assert.Equal(t, cycles, matched)
}

func TestARuleScenarioThatSetsReviewDirGetsItsReposSettingsAtTheReviewDir(t *testing.T) {
	t.Parallel()
	files := rule(`
whenever({ name: "clone", each: "dispatch",
  if: (_, ctx) => ctx.config.repos["dispatch-review"]?.path === "/work/dispatch-review" && ctx.config.repos["dispatch-review"]?.auto_merge === true && ctx.config.repos["dispatch-review"]?.review_dir === "",
  then: (_, ctx) => ctx.http.queuePost("sentry", "/clone", {}, { once: ["clone"] }) });`)
	files["clone.test.ts"] = `import { scenario, rulesFrom } from "dispatch/testing";
const rules = rulesFrom("./dispatch");

scenario(rules, "the review clone has its repo's settings at the review dir", s => {
  s.config({ http: { sentry: { baseUrl: "https://sentry.test/api/0" } }, repos: { dispatch: { autoMerge: true, reviewDir: "/work/dispatch-review" } } });
  s.start();
  s.expect([["clone", "post", "sentry"]]);
});
`
	d := newDispatch(t, dispatchOptions{Rules: files})
	d.Services.Sentry()

	res := d.Run("rules", "test")

	require.NoError(t, res.Err)
	assert.Contains(t, res.Stdout, "ok   clone.test.ts: the review clone has its repo's settings at the review dir")
}

func TestARuleScenarioThatUnsetsReviewDirLosesTheReviewClone(t *testing.T) {
	t.Parallel()
	files := rule(`
whenever({ name: "clone", each: "dispatch", if: (_, ctx) => ctx.config.hasRepo("dispatch-review"),
  then: (_, ctx) => ctx.http.queuePost("sentry", "/clone", {}, { once: ["clone"] }) });`)
	files["clone.test.ts"] = `import { scenario, rulesFrom } from "dispatch/testing";
const rules = rulesFrom("./dispatch");

scenario(rules, "a later config without reviewDir has no review clone", s => {
  s.config({ http: { sentry: { baseUrl: "https://sentry.test/api/0" } }, repos: { dispatch: { reviewDir: "/work/dispatch-review" } } });
  s.config({ repos: { dispatch: { autoMerge: true } } });
  s.start();
  s.expect([]);
});
`
	d := newDispatch(t, dispatchOptions{Rules: files})
	d.Services.Sentry()

	res := d.Run("rules", "test")

	require.NoError(t, res.Err, res.Stdout)
	assert.Contains(t, res.Stdout, "ok   clone.test.ts: a later config without reviewDir has no review clone")
}

func TestARuleScenarioWithATableUnderTheReviewCloneLabelKeepsTheTable(t *testing.T) {
	t.Parallel()
	files := rule(`
whenever({ name: "table", each: "dispatch", if: (_, ctx) => ctx.config.repos["dispatch-review"]?.path === "/work/dispatch-review" && ctx.config.repos["dispatch-review"]?.auto_merge === true,
  then: (_, ctx) => ctx.http.queuePost("sentry", "/table", {}, { once: ["table"] }) });`)
	files["clone.test.ts"] = `import { scenario, rulesFrom } from "dispatch/testing";
const rules = rulesFrom("./dispatch");

scenario(rules, "a table under the review clone's label wins over the review clone", s => {
  s.config({ http: { sentry: { baseUrl: "https://sentry.test/api/0" } }, repos: { dispatch: { reviewDir: "/elsewhere/clone" }, "dispatch-review": { autoMerge: true } } });
  s.start();
  s.expect([["table", "post", "sentry"]]);
});
`
	d := newDispatch(t, dispatchOptions{Rules: files})
	d.Services.Sentry()

	res := d.Run("rules", "test")

	require.NoError(t, res.Err, res.Stdout)
	assert.Contains(t, res.Stdout, "ok   clone.test.ts: a table under the review clone's label wins over the review clone")
}
