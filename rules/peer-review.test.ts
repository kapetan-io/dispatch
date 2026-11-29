import { scenario, ticket, worker, pool, inbox, rulesFrom } from "dispatch/testing";
import type { Scenario } from "dispatch/testing";

const rules = rulesFrom("./dispatch", "./peer-review");
const shipped = rulesFrom("./dispatch");

const PR = "/repos/acme/widgets/pulls/7";
const item = { reason: "subscribed", repoName: "acme/widgets", subjectType: "PullRequest", title: "Fix the widget",
               apiUrl: "https://api.github.com/repos/acme/widgets/pulls/7" };
const open = { state: "open", draft: false, head: { sha: "h1" }, user: { login: "teammate", type: "User" } };
const review = { status: "in_review", repo: "dispatch-review", labels: ["review"], attributes: { pr: "acme/widgets#7" } };

// The repo dispatch has a review clone, and GitHub answers PR 7 as a teammate's open PR and /user as me. A scenario
// that reads the inbox also gives pool("dispatch", { github: "acme/widgets" }).
const github = (s: Scenario, pull: object = open) => {
  s.config({ http: { github: { baseUrl: "https://api.github.com" } }, repos: { dispatch: { reviewDir: "/work/dispatch-review" } } });
  s.http("github", PR, pull);
  s.http("github", "/user", { login: "me" });
};

scenario(rules, "a teammate's open PR in the inbox files one peer review ticket", s => {
  github(s);
  s.given(pool("dispatch", { github: "acme/widgets" }), inbox("t1", item));
  s.expect([["file-peer-review", "create", "local"]]);
});

scenario(rules, "a peer review ticket launches the peer-review skill uncapped in the review clone", s => {
  github(s);
  s.config({ maxInProgress: 0 });
  s.given(ticket("LOC-1", review));
  s.expect([["launch-peer-review", "launch", "LOC-1"]]);
});

scenario(rules, "a peer review worker leaves its slot to a build ticket under max_in_progress 1", s => {
  github(s);
  s.config({ maxInProgress: 1 });
  s.given(ticket("LOC-1", review), worker("LOC-1", "working"),
          ticket("ENG-1", { status: "in_progress", optedIn: true, repo: "dispatch" }));
  s.expect([["launch-worker", "launch", "ENG-1"]]);
});

for (const [name, pull] of [
  ["a draft", { ...open, draft: true }],
  ["a closed PR", { ...open, state: "closed" }],
  ["a merged PR", { ...open, state: "closed", merged: true }],
  ["the user's own PR", { ...open, user: { login: "Me", type: "User" } }],
  ["a bot's PR", { ...open, user: { login: "renovate[bot]", type: "Bot" } }],
] as const) {
  scenario(rules, `no ticket is filed for ${name}`, s => {
    github(s, pull);
    s.given(pool("dispatch", { github: "acme/widgets" }), inbox("t1", item));
    s.expect([]);
  });
}

scenario(rules, "no ticket is filed for the user's own PR whatever reason the item shows", s => {
  github(s, { ...open, user: { login: "me", type: "User" } });
  s.given(pool("dispatch", { github: "acme/widgets" }), inbox("t1", { ...item, reason: "mention" }));
  s.expect([]);
});

scenario(rules, "no ticket is filed for an item whose reason is author", s => {
  github(s);
  s.given(pool("dispatch", { github: "acme/widgets" }), inbox("t1", { ...item, reason: "author" }));
  s.expect([]);
});

scenario(rules, "no ticket is filed for a repo with no review_dir", s => {
  s.config({ http: { github: { baseUrl: "https://api.github.com" } } });
  s.http("github", PR, open);
  s.http("github", "/user", { login: "me" });
  s.given(pool("dispatch", { github: "acme/widgets" }), inbox("t1", item));
  s.expect([]);
});

scenario(rules, "no ticket is filed for a PR that has a finished peer review ticket", s => {
  github(s);
  s.given(pool("dispatch", { github: "acme/widgets" }), inbox("t1", item), inbox("t2", { ...item, reason: "mention" }),
          ticket("LOC-1", { ...review, status: "Done" }));
  s.expect([]);
});

scenario(rules, "more inbox activity and a restart file no second ticket before the created ticket appears", s => {
  github(s);
  s.given(pool("dispatch", { github: "acme/widgets" }), inbox("t1", item));
  s.expect([["file-peer-review", "create", "local"]]);
  s.land("create", "local");
  s.see(inbox("t1", { updatedAt: "2026-11-29T10:00:00Z" }));
  s.expect([]);
  s.restart();
  s.expect([]);
});

scenario(rules, "a push nudges the idle peer review worker once for the new head", s => {
  github(s, { ...open, head: { sha: "h2" } });
  s.given(ticket("LOC-1", { ...review, attributes: { pr: "acme/widgets#7", reviewed: "h1" } }), worker("LOC-1", "idle"));
  s.expect([["nudge-peer-review-push", "nudge", "LOC-1"]]);
  s.land("nudge", "LOC-1");
  s.see(worker("LOC-1", "idle", { lastStop: 5000 }));
  s.expect([]);
});

scenario(rules, "a head the worker recorded is never nudged about", s => {
  github(s);
  s.given(ticket("LOC-1", { ...review, attributes: { pr: "acme/widgets#7", reviewed: "h1" } }), worker("LOC-1", "idle"));
  s.expect([]);
});

scenario(rules, "a worker that has not finished its first peer review pass is not nudged", s => {
  github(s, { ...open, head: { sha: "h2" } });
  s.given(ticket("LOC-1", review), worker("LOC-1", "idle"));
  s.expect([]);
});

scenario(rules, "a merged PR finishes its peer review ticket", s => {
  github(s, { ...open, state: "closed", merged: true });
  s.given(ticket("LOC-1", review), worker("LOC-1", "idle"));
  s.expect([["finish-peer-review", "move", "LOC-1", "blocker_done"]]);
});

scenario(rules, "a peer review ticket that launch failures sent to Needs Human still finishes when its PR merges", s => {
  github(s, { ...open, state: "closed", merged: true });
  s.given(ticket("LOC-1", { ...review, status: "needs_human" }), worker("LOC-1", "none"));
  s.expect([["finish-peer-review", "move", "LOC-1", "blocker_done"], ["notify-needs-human", "notify", "LOC-1"]]);
});

scenario(rules, "a PR closed without merging finishes its peer review ticket", s => {
  github(s, { ...open, state: "closed" });
  s.given(ticket("LOC-1", review), worker("LOC-1", "idle"));
  s.expect([["finish-peer-review", "move", "LOC-1", "blocker_done"]]);
});

scenario(rules, "a peer review ticket whose pool is full waits for a tree to come back", s => {
  github(s);
  s.given(pool("dispatch-review", { returns: 0 }), ticket("LOC-1", review));
  s.expect([["launch-peer-review", "launch", "LOC-1"]]);
  // More full-pool refusals than launch_failure_limit, and none sends the ticket to Needs Human.
  for (const returns of [1, 2, 3, 4]) {
    s.land("launch", "LOC-1", { outcome: "refused", detail: "pool_exhausted" });
    s.expect([]);
    s.see(pool("dispatch-review", { returns }));
    s.expect([["launch-peer-review", "launch", "LOC-1"]]);
  }
});

scenario(rules, "a failed GitHub read holds the nudge and the finish and stops no launch", s => {
  github(s);
  s.http("github", PR, {}, { status: 502 });
  s.given(ticket("LOC-1", { ...review, attributes: { pr: "acme/widgets#7", reviewed: "h1" } }), worker("LOC-1", "idle"),
          ticket("LOC-2", { ...review, attributes: { pr: "acme/widgets#7" } }));
  s.expect([["launch-peer-review", "launch", "LOC-2"]]);
  s.expectHeld("nudge-peer-review-push", "LOC-1");
  s.expectHeld("finish-peer-review", "LOC-1");
});

scenario(rules, "a peer review ticket moved to In Progress gets no build worker", s => {
  github(s);
  s.given(ticket("LOC-1", { ...review, status: "in_progress" }));
  s.expect([]);
  s.expectExempt("launch-worker", "LOC-1", "no-build-worker-on-peer-review");
});

scenario(shipped, "without the rule file, a review_dir and a teammate's PR in the inbox file and launch nothing", s => {
  github(s);
  s.given(pool("dispatch", { github: "acme/widgets" }), inbox("t1", item), ticket("LOC-1", review));
  s.expect([]);
});

scenario(rules, "a review launch takes no slot from a build launch in the same cycle under max_in_progress 1", s => {
  github(s);
  s.config({ maxInProgress: 1 });
  s.given(ticket("LOC-1", review), ticket("ENG-1", { status: "in_progress", optedIn: true, repo: "dispatch" }));
  s.expect([["launch-worker", "launch", "ENG-1"], ["launch-peer-review", "launch", "LOC-1"]]);
});

scenario(rules, "two inbox items about one PR file one ticket", s => {
  github(s);
  s.given(pool("dispatch", { github: "acme/widgets" }), inbox("t1", item), inbox("t2", { ...item, reason: "mention" }));
  s.expect([["file-peer-review", "create", "local"]]);
});

scenario(rules, "a push to a working peer review worker waits until it stops, then nudges", s => {
  github(s, { ...open, head: { sha: "h2" } });
  s.given(ticket("LOC-1", { ...review, attributes: { pr: "acme/widgets#7", reviewed: "h1" } }), worker("LOC-1", "working"));
  s.expect([]);
  s.see(worker("LOC-1", "idle", { lastStop: 1000 }));
  s.expect([["nudge-peer-review-push", "nudge", "LOC-1"]]);
});

scenario(rules, "no ticket is filed for a PR whose peer review ticket spells the repo in another case", s => {
  github(s);
  s.http("github", "/repos/Acme/Widgets/pulls/7", open);
  s.given(pool("dispatch", { github: "Acme/Widgets" }), inbox("t1", { ...item, repoName: "Acme/Widgets" }),
          ticket("LOC-1", review), worker("LOC-1", "idle"));
  s.expect([]);
});

scenario(rules, "no ticket is filed for a PR whose hand-filed peer review ticket spells pr in another case", s => {
  github(s);
  s.http("github", "/repos/Acme/Widgets/pulls/7", open);
  s.given(pool("dispatch", { github: "acme/widgets" }), inbox("t1", item),
          ticket("LOC-1", { ...review, attributes: { pr: "Acme/Widgets#7" } }), worker("LOC-1", "idle"));
  s.expect([]);
});

scenario(rules, "a second push waits for the worker to stop after the first push's nudge", s => {
  github(s, { ...open, head: { sha: "h2" } });
  s.given(ticket("LOC-1", { ...review, attributes: { pr: "acme/widgets#7", reviewed: "h1" } }), worker("LOC-1", "idle"));
  s.land("nudge", "LOC-1");
  github(s, { ...open, head: { sha: "h3" } });
  s.resync();
  s.expect([]);
  s.see(worker("LOC-1", "working"));
  s.see(worker("LOC-1", "idle"));
  s.expect([["nudge-peer-review-push", "nudge", "LOC-1"]]);
});

scenario(rules, "a PR turned back to draft is not nudged about its new head", s => {
  github(s, { ...open, draft: true, head: { sha: "h2" } });
  s.given(ticket("LOC-1", { ...review, attributes: { pr: "acme/widgets#7", reviewed: "h1" } }), worker("LOC-1", "idle"));
  s.expect([]);
});

scenario(rules, "a failed GitHub read stops no relaunch of a peer review worker that went away", s => {
  github(s);
  s.http("github", PR, {}, { status: 502 });
  s.given(ticket("LOC-1", review));
  s.expect([["launch-peer-review", "launch", "LOC-1"]]);
  s.land("launch", "LOC-1");
  s.see(worker("LOC-1", "working"));
  s.expect([]);
  s.see(worker("LOC-1", "none"));
  s.expect([["launch-peer-review", "launch", "LOC-1"]]);
});

scenario(shipped, "without the rule file, a push to a teammate's PR nudges no idle worker on a review ticket", s => {
  github(s, { ...open, head: { sha: "h2" } });
  s.given(pool("dispatch", { github: "acme/widgets" }), inbox("t1", item),
          ticket("LOC-1", { ...review, attributes: { pr: "acme/widgets#7", reviewed: "h1" } }), worker("LOC-1", "idle"));
  s.expect([]);
});
