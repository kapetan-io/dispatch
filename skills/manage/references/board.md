# The board

The board is a Claude artifact page, titled Dispatch attention dashboard, with a database behind it. It shows the user every card, one per open question or thing to review, so they find what waits on them without reading your chat, and answer it there. You are the only writer of what it shows. The page writes only the user's board answers, which you read and delete and never set or change.

## Records

Every write is one `db_write` of up to 50 operations, which commits all or none. A `set` or `delete` of a document that exists carries `ifVersion`, the version your read returned.

```ts
// cards/<ticket>-<subject>   One per card. The subject is the turn's `at` with every character
//                            that is not a letter, digit or "-" replaced by "-", or "pr<number>",
//                            or the word in the table's Subject column.
type Card = {
  kind: "input" | "approval" | "recommendation" | "review" | "security";
  urgency: "Urgent" | "High" | "Normal" | "Low";
  title: string; body: string; recommendation: string;
  quick: string[];            // 0 to 2 quick answers, worded by you
  reply: boolean;
  ticket: string; ticketUrl: string;
  pr?: { number: number; url: string };
  emoji?: string;             // the workspace emoji as last read
  turn?: string;              // the turn's `at` exactly as `dispatch turn` printed it
  since: string;              // RFC 3339, when it began waiting on the user (now if unknown); never moved later
};

// activity/<ticket>          One per ticket you watch, replaced in place.
type Activity = {
  head: string;               // what it waits on, such as "Waiting on CI" or "Decided without you"
  text: string; emoji?: string; ticket: string; ticketUrl: string;
  pr?: { number: number; url: string };
  at: string;                 // when head or text last changed; kept while both are unchanged
  decision?: { text: string; url: string; at: string };  // your latest `## Decision` comment on it
};

// answers/<card id>          What the user tapped or typed on a card. Its card shows grey.
type BoardAnswer = {
  said: string; reply: boolean; answeredAt: string;
  withdrawn: boolean;         // true after Undo
  // copied from the card as the user saw it
  recommendation: string; ticket: string; title: string; kind: Card["kind"]; turn?: string;
};

// taken/<card id>-<answeredAt, its characters replaced as in a card's subject>
//                            A board answer you have read, kept until the worker has it or the
//                            user can see why not. The page shows the last three states to the user.
type TakenAnswer = BoardAnswer & {
  state: "taken" | "sending" | "passed on" | "held" | "not sent" | "may not have been sent";
  card: string;               // the id of the card it answered
  reason?: string; link?: string; takenAt: string;
};

// manager/wake               When you last wrote, and any trouble the user should see.
type Wake = { at: string; trouble?: string };
```

A card's words come from your own read. When they would come from a worker's closing message, a sub-agent writes them and copies no token, key or password.

## Kinds, subjects and urgency

A card about a turn the worker ended uses the turn's `at` as its subject and sets `turn`, whatever its row. A product, contract or security question goes only on such a card, because a build worker acts on those calls only from a `## Decision` comment. "No" controls means `quick: []` and `reply: false`, and the body says where the user acts. A board answer never authorizes a change to an existing test, and a peer review worker is never told to post, which is why those two cards have none. The last column is what you do when the user answers.

| What waits on the user | Kind | Subject | Urgency | Controls | When the user answers |
| -- | -- | -- | -- | -- | -- |
| An open ticket labeled `security` | `security` | `security` | Urgent | yes, but none when the step is the user's alone, such as a merge | tell its worker, or start it or review its PR |
| A question or approval you put to the user (an ADR question, an offer, a design ticket's question, one you could not decide) | `input` or `approval` | the turn | High | yes | tell the worker |
| An arena that failed twice for one turn | `input` | the turn | High | yes | tell the worker |
| A decision that never reached the worker | `input` | the turn | High | yes | tell the worker |
| A turn `dispatch turn` cannot print: no worker, no recorded turn, no closing message, or `dispatch run` not running | `input` | `unread-turn` | High | yes | tell the worker |
| A worker stuck on a question popup | `input` | `popup` | High | yes | tell the worker |
| An unauthorized test change | `approval` | `test-change` | High | no, answer on the PR | |
| A launch failure | `input` | `launch` | High | yes | move it back to In Progress |
| The relaunch limit | `input` | `relaunch-limit` | High | no | |
| Missing repo config | `input` | `repo-config` | High | no | |
| Truncated labels | `input` | `labels` | High | no | |
| An abandoned blocker | `input` | `blocker` | High | no | |
| A peer review ticket that needs the user | `input` | `peer-review` | Normal | no, answer in its worker's window | |
| A PR that waits on the user, such as a merge | `review` | `pr<number>` | Normal | Reply only | tell the worker |
| A 💤 worker with nothing left to do | `recommendation` | `done` | Normal | no, the user moves it to Done or Canceled | |
| A ticket you recommend starting | `recommendation` | `start` | Low | yes | start it |
| A ticket you started back in Todo or Backlog | `recommendation` | `todo` | Low | no, removing `ai` parks it | |
| A ticket a worker filed, on the filed ticket | `recommendation` | `filed` | Low | no, the user triages it in Linear | |
| A worker's ticket that overlaps a teammate's | `recommendation` | `overlap` | Low | no, the user marks the duplicate | |

Urgent means something is exposed now. High means a worker is stopped until the user acts. Normal means finished work waits on the user. Low means nothing is stopped. Use these to place anything the table misses.

Word a `security` card's recommendation and quick answers as you would a recommendation's, and offer a quick answer only for a step this skill lets you take (start the ticket, tell its worker, review its PR). When the step is the user's alone, such as a merge or moving the ticket to Done, the card has `quick: []`, a body that says what the user does, and keeps its PR link and Reply. Its answer is told to the ticket's worker when it has one. With no worker, take the step the answer names, or mark the answer `not sent` with the reason when it asks for something you may not do.

## When a card leaves

| Subject | Leaves when |
| -- | -- |
| a turn | its board answer is taken, the user answers in chat, or the worker moved past the turn |
| `pr<number>` | the PR is merged or closed. A Reply does not remove it |
| `filed` | it is started or closes |
| `test-change` | the PR is merged or closed, or the change is gone or authorized on the PR |
| any other | its board answer is taken, the user answers in chat, what raised it no longer holds at a fresh read, or the ticket closes |

## The steps

Read each card's facts fresh from Linear (`dispatch ticket list` for `LOC-` tickets), each ticket's workspace emoji (`docs/worker-states.md`) and GitHub, never from memory, whether or not the board can be read.

1. **Find the board.** Load the artifact tools with ToolSearch (`+claude-artifacts db`) if they are deferred. Read the board's slug from `<dir>/board`. With no file, call `list_artifacts` with the query `Dispatch attention dashboard`, take the artifact whose title is exactly that (the query matches any title containing it), and write its slug to the file. Only when there is no slug or `get_artifact` says it is gone, and no artifact has the title, publish `index.html` and `board.js` from `board/` in this skill's folder with `publish_files`, by absolute path and under those names, then `declare_capabilities` with `{db: {}}`, write the slug to the file and give the link in chat. The slug file keeps one missed lookup from publishing a second board. The board answers only to its owner, because a board answer becomes an instruction to a worker: when `get_artifact` gives a read mode other than `owner`, treat the board as unreadable and say so in chat.
2. **Read** `cards`, `answers`, `taken`, `activity` and `manager/wake` with `db_list` and `db_get`, keeping each document's version.
3. **Take each board answer**, one `db_write` per answer, each operation carrying the version you read. For a withdrawn answer, `delete` it. For any other, `delete` it, `set` a taken answer with its fields, `card`, `takenAt` and `state: "taken"`, and `delete` its card unless the card's kind is `review`. An answer whose card is already gone is taken the same way when it has a `turn`. With no `turn` it is taken with `state: "not sent"` and the reason "the card was already closed", since you cannot know it still applies. A refused write means the user changed the answer since your read, so leave it all for the next wake and tell no worker.
4. **Deliver each taken answer** whose state is `taken`, `held` or `sending`, the new ones and any left from an earlier wake, oldest `answeredAt` first within a ticket. Never deliver one in another state.
   - **It has a `turn`.** Its own comment is the `## Decision` for that turn whose "The user's answer" section quotes `said`. When the ticket has a different `## Decision` for that turn that is not retitled, set `state: "not sent"` with the reason "this turn already has a decision" and its link. Otherwise run "Post and tell" in the skill's "Answering a question": post the comment if missing, in the user's format in `decision-comment.md`, from the taken answer alone and with no `decision.md`, then `dispatch tell <ticket> --turn <turn> "Decision for your question (comment <link>): <the line under its heading> The user's answer: <said>"`.
   - **It has no `turn`.** When its state is `sending`, an earlier wake stopped mid-send and may have sent it, so set `state: "may not have been sent"` and send nothing. Otherwise `set` `state: "sending"` first, then do what the card's row says: `dispatch tell <ticket> "From the user, on the board: <said>"`, or the action the row names. A finished action counts as told.

   Then, by what the tell answered:

   | The tell says | The taken answer |
   | -- | -- |
   | told, or already told | `delete` it when it had a `turn` or answered a `review` card. Otherwise `set` `state: "passed on"`, which keeps its card from coming back while what raised it still holds |
   | moved past, no turn that ended at, or no worker | `set` `state: "not sent"` with the tell's words as the reason, and retitle its comment `## Decision (not sent)` when it has one |
   | anything else, such as working, blocked, `dispatch: not running`, or a "no worker" that names a pool it could not read | `set` `state: "held"` with the tell's words as the reason. The next wake delivers it |

   A taken answer is deleted only by this table and step 5, never because a send failed.
5. **Bring the board in line**, after the skill's work for the wake or event, in one `db_write`, more when over 50 operations with `manager/wake` in the last:
   - `set` each wanted card that is missing or whose urgency, emoji, PR, title or body would change, keeping its `since`. A card is wanted when the table calls for it at this read and, unless its kind is `review`, no taken answer names it in `card`.
   - `delete` each card the table above says has left, unless it has a board answer, which step 3 takes at the next wake.
   - `set` the activity entry of each ticket you watch, and `delete` the entry of one that closed or whose PR merged.
   - `delete` a `passed on` taken answer once what raised its card no longer holds or its ticket closes.
   - `delete` a `not sent` or `may not have been sent` taken answer once its ticket closes or its PR merges, and a `not sent` one once its ticket has a `## Decision` comment, retitled or not, whose `Turn:` time is later than the answer's `takenAt`.
   - `set` `manager/wake` last, with `at` now and `trouble` when `dispatch run` is not running.

   At an event, cover only the event's ticket, since the next wake reads the rest. Steps 3 and 4 run every time. A write refused for a stale version means another session wrote since your read, so leave the board to the next wake.
6. **Chat.** End with one line counting the cards in the Answer (input, approval, security), Accept (recommendation) and Review (review) lanes: `Board: 2 answer, 1 accept, 3 review. <link>`, with the link `get_artifact` gives. After a stale-version refusal, count the cards your read found.

An answer the user gives you in chat is a taken answer too: in the one write that deletes its card, `set` a taken answer with the user's words as `said` and the card's fields, and step 4 delivers it. When the card also has a board answer, the same write takes that one with `state: "not sent"` and the reason "you answered in chat".

When the artifact tools are missing, the board cannot be read, or a write fails for any reason but a stale version, skip steps 2 to 5 or what is left of them, do the rest of your work as usual, and in chat list each card you would have written (not the Manager activity), one line each with its ticket, title and what it needs, then the error. You then cannot see which turns have a card, so judge which questions are the user's as you would without a board.
