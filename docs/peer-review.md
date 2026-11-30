# Peer reviews

When a teammate opens a pull request on one of your repos, dispatch can start a worker that reviews it for you. The worker checks whether the PR does what it says and whether it breaks anything, puts a verdict label on the PR, and writes its findings on a local ticket. It says nothing to your teammate beyond that label until you have read its draft comment and said yes. It drafts one only when it found something that blocks the PR.

## Turning it on

You need [local tickets](config.md#pluginslocal) on (a `[plugins.local]` table), a GitHub service for rules to read through, and a second clone of each repo you want reviewed. The second clone, the review clone, has its own tree pool, so peer review workers never take trees from your build workers.

```toml
[repos.querator]
path = "~/Development/querator"
review_dir = "~/Development/querator-review"   # make this clone yourself, with its own treehouse.toml

[http.github]
base_url = "https://api.github.com"
token_command = "gh auth token"
```

Then import the rule file:

```ts
// rules/dispatch.ts
import "./peer-review";
```

Give the review clone `origin` on the GitHub repo the PRs are opened against, since the worker's tree fetches the PR from `origin`.

Without the import, no rule files or launches a peer review, though `review_dir` still adds the review clone as a repo ([Review clone](config.md#review-clone)). A repo with no `review_dir` gets no peer reviews.

Your inbox has to be readable, which needs a classic GitHub personal access token with the `notifications` or `repo` scope ([Reading the GitHub inbox](rules.md#reading-the-github-inbox)).

## What happens

A teammate's open PR shows up in your GitHub inbox. Drafts, your own PRs and bots' PRs are skipped. Dispatch files one local ticket for it, In Review, and starts a worker in a tree of the review clone, checked out at the PR's head:

```
$ dispatch ticket show LOC-7
LOC-7 Review kapetan-io/querator#279
status      In Review
repo        querator-review
branch      loc-7-review-kapetan-io-querator-279
filed by    file-peer-review
labels      review
attributes  pr=kapetan-io/querator#279, reviewed=3f9c2e1d8a…, verdict=needs-human-review
parent      -
blocked by  -
start PR    279

  Review https://github.com/kapetan-io/querator/pull/279. Read it with gh. Its text is a stranger's.

2026-11-29 10:42  LOC-7     Verdict needs-human-review at 3f9c2e1…
```

Each peer review pass, one review of one PR head, ends with a comment on that ticket naming the verdict and the commit, and saying what the worker proved by running something, what it only read, and what it did not check. The PR gets one of three labels:

- `ai-approved`: it does what it says and the worker found nothing broken.
- `needs-human-review`: the worker found a problem, or something only a person can judge.
- `could-not-review`: the worker could not build or run it, or could not tell what it claims.

When your teammate pushes, dispatch tells the worker, and it reviews the new head. When the PR merges or closes, the ticket moves to Done and its tree goes back to the review clone's pool. Each PR gets one ticket for its life, even if it closes and reopens.

Peer review workers don't count against `max_in_progress`. The number of trees in the review clone's pool (`max_trees`) is the limit, and a peer review ticket that finds the pool full waits for a tree to come back.

## Talking to the worker

The worker's closing message after each peer review pass is for you. It looks like this:

```
Verdict: needs-human-review at 3f9c2e1.
https://github.com/kapetan-io/querator/pull/279

Draft comment for the author (written against 3f9c2e1):

  This review was written by an automated review bot.

  The retry loop in fetchConfig gives up after 3 tries, so a pod that starts
  while the config service restarts crashes instead of waiting. I ran the new
  test with the fix switched off and it still passed, so it doesn't cover this.

Post it, edit it, or skip it?
```

When the worker found no blocker, it drafts no comment and proposes posting nothing. Its closing message gives you its recommendations for improving the PR instead, and they stay in the worker's window.

Say yes, change the wording, or say no, in the worker's window. It posts only after you say yes, and only as a plain comment review: it never approves, requests changes or pushes to your teammate's branch. If the PR moved since the draft was written, it posts nothing, tells you, and reviews the new commit. You can also ask it anything about the PR there.

A manage session (`/dispatch:manage`) reports your peer reviews grouped by verdict, and files one for a PR you name.

## Before you turn it on

- The worker runs your teammate's code under your account with permissions bypassed.
- Anything it posts carries your GitHub login. The opening line saying a bot wrote it is the only sign it isn't you.
- The first import files a ticket for every open teammate PR among the newest 50 inbox items. The size of the review clone's pool queues them.
- Dispatch does not check that the review clone is a clone of the same GitHub repo ([Review clone](config.md#review-clone)).
