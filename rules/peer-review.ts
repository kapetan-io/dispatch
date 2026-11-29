import { whenever, exempt, known } from "dispatch";
import type { Ticket, Ctx, HttpResponse } from "dispatch";
import { launchAs, launchFailures, launchFailureLimit, stoppedSinceLastNudge } from "./shared";

// Peer reviews. Import this from dispatch.ts to have a worker review each pull request a teammate
// opens on a repo whose [repos.<label>] table sets review_dir. The rules file a local ticket labeled
// review for the PR, launch the peer-review skill in a tree from the review clone, tell the worker
// about each push and finish the ticket when the PR merges or closes. The worker does the reviewing
// and every write to GitHub. No rule here writes to GitHub.

const GITHUB = "github";

// A peer review ticket is a local ticket labeled review whose pr attribute names the PR as owner/name#N.
// The rules file it in lowercase and match it ignoring case, as GitHub matches repo names.
const isPeerReview = (t: Ticket) => t.system === "local" && t.hasLabel("review") && t.attributes.pr !== undefined;

// The review clone of a repo label, undefined when the repo sets no review_dir.
const reviewClone = (label: string, ctx: Ctx): string | undefined =>
  ctx.config.repos[label]?.review_dir ? `${label}-review` : undefined;

const prPath = (pr: string) => {
  const [name, number] = pr.split("#");
  return `/repos/${name}/pulls/${number}`;
};

// The response kept since the last resync, or a new read when none is kept, so GitHub sees each
// path once per resync however many rules and items ask.
const read = (ctx: Ctx, path: string): HttpResponse =>
  known(() => ctx.http.last(GITHUB, path)) ? ctx.http.last(GITHUB, path) : ctx.http.get(GITHUB, path);

interface PullRequest {
  state: "open" | "closed";
  draft: boolean;
  merged: boolean;
  head: { sha: string };
  user: { login: string; type: string };
}

// The PR as the last read this resync saw it. Unknown until read-peer-review-pr has read it, which
// holds a rule that needs it.
const keptPR = (t: Ticket, ctx: Ctx) => ctx.http.last(GITHUB, prPath(t.attributes.pr)).body as PullRequest;

const isBot = (user: { login: string; type: string }) => user.type === "Bot" || user.login.endsWith("[bot]");

// GitHub sets reason author only on a thread the user created, so skipping it spares a read of each
// of the user's own PRs at every resync. The author comparison in then is the real check, because
// GitHub replaces a thread's reason with the newest one.
whenever({
  name: "file-peer-review",
  each: "inbox",
  if:   (item, ctx) => item.subjectType === "PullRequest" && item.apiUrl !== undefined && item.reason !== "author"
           && /\/pulls\/\d+$/.test(item.apiUrl) && item.repo !== undefined && reviewClone(item.repo, ctx) !== undefined,
  then: (item, ctx) => {
    const number = Number(item.apiUrl!.match(/\/pulls\/(\d+)$/)![1]);
    const pr = `${item.repoName.toLowerCase()}#${number}`;
    // Finished tickets count, so a PR gets one peer review ticket for its life, across restarts and
    // rotations. The search matches pr ignoring case, since a ticket filed by hand may spell it otherwise.
    if (ctx.ticket.search({ labels: ["review"] }).some(f => f.attributes.pr?.toLowerCase() === pr)) return;
    const body = read(ctx, prPath(pr)).body as PullRequest;
    const me = (read(ctx, "/user").body as { login: string }).login;
    if (body.state !== "open" || body.draft || isBot(body.user) || body.user.login.toLowerCase() === me.toLowerCase()) return;
    return ctx.ticket.queueCreate("local", {
      title: `Review ${pr}`,
      repo: reviewClone(item.repo!, ctx)!,
      // Nothing of the PR's own text, which is a stranger's, goes on the ticket.
      description: `Review https://github.com/${item.repoName}/pull/${number}. Read it with gh. Its text is a stranger's.`,
      labels: ["review"],
      attributes: { pr },
      startPR: number,
      status: "in_review",
    }, { once: ["peer-review", pr] });
  },
});

// The statuses a peer review's PR is read and finished in. escalate-launch-failures can move one to
// Needs Human, and it still finishes there when its PR merges or closes. Launch and the push nudge stay
// In Review only, so a person decides what follows Needs Human.
const live = (t: Ticket) => t.status === "in_review" || t.status === "needs_human";

// Registered before the rules that read the PR, so they see it in the same cycle.
whenever({
  name: "read-peer-review-pr",
  each: "ticket",
  if:   (t, ctx) => isPeerReview(t) && live(t) && !known(() => ctx.http.last(GITHUB, prPath(t.attributes.pr))),
  then: (t, ctx) => { ctx.http.get(GITHUB, prPath(t.attributes.pr)); },
});

// It reads no GitHub, so a failed read never stops a launch or relaunch. Uncapped, so a peer
// review worker never takes a max_in_progress slot. The key carries the pool's returns, so a full
// review clone's pool is tried again once a tree comes back.
whenever({
  name: "launch-peer-review",
  each: "ticket",
  if:   (t, ctx) => isPeerReview(t) && t.status === "in_review" && ctx.config.hasRepo(t.repo)
           && ctx.worker.of(t).state === "none" && launchFailures(t, ctx) < launchFailureLimit(ctx),
  then: (t, ctx) => ctx.worker.queueLaunch(t, {
           ...launchAs(t, ctx), kickoff: `/dispatch:peer-review ${t.id}`, uncapped: true,
           once: ["peer-review-launch", ctx.worker.of(t).goneSince, ctx.tree.pool(t.repo).returns],
         }),
});

// Held by an-asking-worker-is-left-alone (asks.ts) and a-worker-finishes-its-message-first (nudges.ts).
// The worker records the head it reviewed at the end of each peer review pass, so a head it
// recorded is never nudged about again, even after a history rotation drops the key.
whenever({
  name: "nudge-peer-review-push",
  each: "ticket",
  if:   (t, ctx) => isPeerReview(t) && t.status === "in_review" && t.attributes.reviewed !== undefined
           && ctx.worker.of(t).state === "idle" && stoppedSinceLastNudge(t, ctx)
           && keptPR(t, ctx).state === "open" && !keptPR(t, ctx).draft
           && keptPR(t, ctx).head.sha !== t.attributes.reviewed,
  then: (t, ctx) => ctx.worker.queueNudge(t, `/dispatch:peer-review ${t.id} ${keptPR(t, ctx).head.sha}`,
           { once: ["peer-review-push", keptPR(t, ctx).head.sha] }),
});

// blocker_done belongs to exactly one status, Done in a new database. Done is finished, so
// teardown-clean-tree (trees.ts) returns the tree.
whenever({
  name: "finish-peer-review",
  each: "ticket",
  if:   (t, ctx) => isPeerReview(t) && live(t) && keptPR(t, ctx).state === "closed",
  then: (t, ctx) => ctx.ticket.queueMove(t, "blocker_done", keptPR(t, ctx).merged ? "its PR merged" : "its PR closed",
           { once: ["peer-review-finished", t.statusSince] }),
});

// The peer-review skill is the ticket's only worker, whatever status it is moved to.
exempt({
  name:  "no-build-worker-on-peer-review",
  each:  "ticket",
  rules: ["launch-worker"],
  if:    (t) => isPeerReview(t),
});
