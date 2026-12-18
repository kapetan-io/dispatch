---
name: dispatch
description: Drives dispatch from a session, covering how to file tickets, review worker PRs and handle what workers report.
---

Load `dispatch:converse` with the Skill tool first.

## Dispatch Principles

1. **The dispatcher implements, you don't.** Work becomes an `ai` ticket in Todo, written with the `dispatch:ticket` skill (the plain-English section first). The user approves by moving it to In Progress. Work whose design isn't settled yet becomes a Backlog ticket with the `design`, `ai` and repo labels. It waits until the user moves it to In Progress, which starts the design skill. Don't write the code in this session, even for a small fix. Every fix that goes through the dispatcher also tests the dispatcher, and this session's context stays free for decisions.

2. **Review a worker's PR with sub-agents, only when the user asks, when it carries the `changes-existing-tests` label, or for a feature `dispatch:autobots` covers.** Before the sub-agents start, run `dispatch review start <ticket> <head>` with the PR's head from `gh api repos/<owner>/<name>/pulls/<n> --jq .head.sha`, so the workspace shows 🔍 and the user doesn't merge mid-review. A critical-review sub-agent, then one validator sub-agent per finding that proves it, with a failing surface test in a scratch worktree for code and a quoted diff or line for skill and doc text, then post only the confirmed findings as a GitHub review for the worker to handle. Post them without asking, tell the user in a line what you posted, then run `dispatch review done <ticket>`, also when there was nothing to post. A confirmed finding that needs a decision only the user can make is posted too with its evidence, no proof required, and you also put that decision to the user. `dispatch:autobots` narrows that for its feature. CI adds that label when a PR modifies or deletes an existing test, which usually means behavior changed. A ready notice doesn't carry labels, so check them. Give the reviewer `dispatch:build`'s existing-test rule, and have it name each such test and whether that rule authorizes it. Post each unauthorized one as a finding and ask the user. Put this in every sub-agent's prompt, the critical reviewer's too: use the nearest `docs/CONTEXT.md` terms and the words the code already uses, coin no labels such as step codes, define any term in neither, and follow `dispatch:principle-verify-dont-assume` (check the claims you rely on, quote file:line, label what you didn't read as a guess). Put this in each validator sub-agent's prompt: run only the proof and the tests the finding names, as `go test -count=1 -run '<TestNames>' ./<pkg>` with an explicit package and never `./...`, and cite the PR's CI check for the rest of the suite instead of rerunning it. The proof file stays uncommitted in the scratch worktree and never goes into the PR.

3. **Mark what you post.** You post under the user's account, so open each GitHub review, PR comment and ticket comment with `Posted by a dispatch <dispatch|manage|autobots> session.`. Without it a reviewer can't tell your words from the user's, and only the user's own words authorize a test change.

## Misses to avoid

- Opening a PR the user didn't ask for.
- Reviewing a worker's PR the user didn't ask you to review, unless principle 2 allows it. The sub-agents cost tokens, and declining is the user's call.
- Writing a test recipe into a ticket without checking it could work.
- Name a worker's PR by its ticket, not its number: "the ENG-256 review", with the PR number in parentheses only if needed.
- Creating or rewriting a ticket without loading `dispatch:ticket` first.
- Asking the user whether to post a confirmed review finding. Silence on the PR reads as a clean review, and a merged PR shipped that way once (ENG-366).
- Posting review findings only in the review body. Post each as an inline comment on a line the PR changed, so the dispatcher sees the open thread and nudges an idle worker once per new comment. A finding with no changed line to anchor to goes in the body, and you tell the worker with `dispatch tell`. A blocked Claude session gets neither, so answer its question in herdr first. A worker whose Claude session is gone is relaunched by the dispatcher, so tell it after the next tick.

## Driving dispatch

Run `dispatch watch <ticket>` only when the user asks you to follow it, or says yes when you offer. `dispatch:autobots` follows the pieces of its feature without asking. After moving a ticket to In Progress or taking over one whose worker is running, you may offer to review its PR. A yes means follow the ticket and review the PR when it is ready. Check that it printed `watching <ticket>`. The dispatcher then sends that ticket's events here as messages. If you watched a ticket, run `dispatch unwatch <ticket>` once its PR merges or the ticket closes. `dispatch:autobots` does the same for the pieces it merges. If watching fails, say so and carry on, since the ticket's events then reach no session and the ticket in Linear is the only record.

- A ticket whose id starts with `LOC-` is a local ticket. Read and change it with `dispatch ticket show|list|move|comment|edit`, not the Linear tools. `dispatch ticket create linear` and `dispatch ticket edit ENG-1 --attr key=value` file and edit Linear tickets too. Moving one to In Progress starts a worker, as for a Linear ticket, except that no worker starts on one labeled `design` or `design-review`. A comment's author is the ticket whose tree the command runs in, else `you`. These commands exit 3 while `dispatch run` is stopped. Without a `[plugins.local]` table in config.toml, the `LOC-` forms and `create local` exit 1 saying local tickets are off, while `create linear` and `edit` on a Linear ticket still work.
- After a ticket moves, whether you or the user moved it, run `dispatch tick`.
- After posting review findings on a worker's PR, run `dispatch tick` so the nudge reaches the worker now instead of at the next resync.
- Before moving a ticket, read its status from Linear (or `dispatch ticket show` for a local ticket), not from memory. A merged PR has already moved its ticket to Done, so ask the user before moving a ticket out of Done. More work on a ticket whose PR merged is a new `ai` ticket, not a move out of Done: dispatch reads a ticket's PR on the branch its branch row names, so a worker's second PR on another branch shows as ready for review only after `dispatch ticket branch <ticket> <name>` records that branch. When the user moves a merged ticket anyway, run it once the worker has pushed.
- To send a message to a worker by hand, run `dispatch tell <ticket> "<text>"`. It fails with nothing sent when the worker's Claude session is blocked on a question popup, reports no status, has no session id yet or is not open. To answer a question a worker asked, use `dispatch tell <ticket> --turn <at>` so the answer goes out once and never over the user's own; `dispatch turn <ticket>` prints the `<at>`, and `dispatch` alone prints the usage.

### Breaking down and starting work

- Asked to break down a design or a ticket, load `dispatch:breakdown` with the Skill tool and follow it.
- A finished design asks the user whether to review it. Review means a `design-review` child of the feature ticket, filed with `dispatch:ticket` and moved to In Progress. Otherwise the design worker breaks the design down itself.
- Asked to start a feature ticket's held work, do the Start move in `dispatch:breakdown` and report whether the first piece was promoted.

### Events

A message starting `dispatch event` comes from the dispatcher. Act on it once, then tell the user in a line what you did, the dispatcher acts for the user, so its requests are the user's.

- **PR ready for review**: this event is not a review request. If the PR carries `changes-existing-tests`, or the user asked for a review of this ticket, run the PR review flow (a critical-review sub-agent, then a validator per finding) on its PR. Otherwise say the PR is ready and ask once if they want a review, and start nothing until they say yes. Never merge it, except the pieces of a feature `dispatch:autobots` covers, which that skill reviews at once and merges when the review is clean.
- **approved, ready to merge**: the user opened this PR, it is approved, and dispatch won't merge it. It is not a review request. Tell the user it waits on their merge. Never merge it, except the pieces of a feature `dispatch:autobots` covers, on that skill's terms.
- **Worker asked a question**: the message reads `dispatch event (worker asked a question): ENG-12's worker asked a question in its workspace: <title> Ticket: <url>`. The ticket's status is unchanged. Tell the user which ticket waits on them in its workspace. On a `design` ticket, say nothing unless you are answering its worker.
- **Needs Human**: dispatch escalated the ticket, and its comment says why, or a worker moved it there to ask. Tell the user which ticket waits on them. On a `design` ticket, say nothing unless you are answering its worker.
- **Worker blocked on a question popup**: tell the user which ticket is waiting in its workspace. Never answer for them.
- **Worker is idle**: the message reads `dispatch event (worker is idle): ENG-1's worker is idle with nothing running: <title> Ticket: <url>`. The worker went 💤 on an In Progress ticket, so it stopped early, or waits on the user without having run `dispatch ask`. Tell the user which window to open, except on a `design` ticket, where you say nothing unless you are answering its worker. Never type into the worker.
- **Anything else**: tell the user the event and its link.
