# The board

The board is a Claude artifact page, titled Dispatch attention dashboard, with a database behind it. It shows the user every card, one per open question or thing to review, so they find what waits on them without reading your chat. You are the only writer of what it shows.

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

// manager/wake               When you last wrote, and any trouble the user should see.
type Wake = { at: string; trouble?: string };
```

The page does not draw `quick` or `reply` yet, so the user answers you in chat or where the card's body says. Fill them in anyway. A card's words come from your own read. When they would come from a worker's closing message, a sub-agent writes them and copies no token, key or password.

## Kinds, subjects and urgency

A card about a turn the worker ended uses the turn's `at` as its subject and sets `turn`, whatever its row. A product, contract or security question goes only on such a card, because a build worker acts on those calls only from a `## Decision` comment. "No" controls means `quick: []` and `reply: false`, and the body says where the user acts. The last column is what you do when the user answers.

| What waits on the user | Kind | Subject | Urgency | Controls | When the user answers |
| -- | -- | -- | -- | -- | -- |
| An open ticket labeled `security` | `security` | `security` | Urgent | yes, but none when the step is the user's alone, such as a merge | tell its worker, or start it or review its PR |
| A question or approval you put to the user (an ADR question, an offer, a design ticket's question, one you could not decide) | `input` or `approval` | the turn | High | yes | tell the worker |
| An arena that failed twice for one turn | `input` | the turn | High | yes | tell the worker |
| A decision that never reached the worker | `input` | the turn | High | yes | tell the worker |
| A turn with no closing message, or `dispatch run` not running | `input` | the turn | High | yes | tell the worker |
| A question with no worker or no recorded turn | `input` | `unread-turn` | High | yes | tell the worker |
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

## When a card leaves

| Subject | Leaves when |
| -- | -- |
| a turn | the user answers in chat, the worker moved past the turn, or for a card that only reports trouble, the trouble cleared at a fresh read |
| `pr<number>` | the PR is merged or closed |
| `filed` | the user changes its status or labels, or it closes |
| `test-change` | the PR is merged or closed, or the change is gone or authorized on the PR |
| any other | the user answers in chat, what raised it no longer holds at a fresh read, or the ticket closes |

## The steps

Read each card's facts fresh from Linear (`dispatch ticket list` for `LOC-` tickets), each ticket's workspace emoji (`docs/worker-states.md`) and GitHub, never from memory, whether or not the board can be read.

1. **Find the board.** Load the artifact tools with ToolSearch (`+claude-artifacts db`) if they are deferred. Read the board's slug from `<dir>/board`. With no file, call `list_artifacts` with the query `Dispatch attention dashboard`, take the artifact whose title is exactly that (the query matches any title containing it), and write its slug to the file. Only when there is no slug or `get_artifact` says it is gone, and no artifact has the title, publish `index.html` and `board.js` from `board/` in this skill's folder with `publish_files`, by absolute path and under those names, then `declare_capabilities` with `{db: {}}`, write the slug to the file and give the link in chat. The slug file keeps one missed lookup from publishing a second board.
2. **Read** `cards`, `activity` and `manager/wake` with `db_list` and `db_get`, keeping each document's version.
3. **Bring the board in line**, after the skill's work for the wake or event, in one `db_write`, more when over 50 operations with `manager/wake` in the last:
   - `set` each card the table calls for at this read that is missing or whose urgency, emoji, PR or question changed, keeping its `since`.
   - `delete` each card the table above says has left.
   - `set` the activity entry of each ticket you watch, and `delete` the entry of one that closed or whose PR merged.
   - `set` `manager/wake` last, with `at` now and `trouble` when `dispatch run` is not running.

   At an event, cover only the event's ticket, since the next wake reads the rest. A write refused for a stale version means another session wrote since your read, so leave the board to the next wake.
4. **Chat.** End with one line counting the cards in the Answer (input, approval, security), Accept (recommendation) and Review (review) lanes: `Board: 2 answer, 1 accept, 3 review. <link>`, with the link `get_artifact` gives. After a stale-version refusal, count the cards your read found.

When the artifact tools are missing, the board cannot be read, or a write fails for any reason but a stale version, skip steps 2 and 3 or what is left of them, do the rest of your work as usual, and in chat list each card you would have written (not the Manager activity), one line each with its ticket, title and what it needs, then the error. You then cannot see which turns have a card, so judge which questions are the user's as you would without a board.
