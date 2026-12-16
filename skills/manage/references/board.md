# The board

The board is a Claude artifact page, titled Dispatch attention dashboard, with a database behind it. It shows the user every card, one per open question or thing to review, so they find what waits on them without reading your chat. You are the only writer of what it shows. The page's source is `board/` in this skill's folder.

## Records

Every write is one `db_write` of up to 50 operations, which commits all or none. A `set` or `delete` of a document that exists carries `ifVersion`, the version your read in step 2 returned.

```ts
// cards/<ticket>-<subject>   One per card. The subject is the turn's `at` with every character
//                            that is not a letter, digit or "-" replaced by "-", or "pr<number>",
//                            or the subject word from the table below.
type Card = {
  kind: "input" | "approval" | "recommendation" | "review" | "security";
  urgency: "Urgent" | "High" | "Normal" | "Low";
  title: string; body: string; recommendation: string;
  quick: string[];            // 0 to 2 quick answers, worded by you
  reply: boolean;             // false when the table says the card has no answer controls
  ticket: string; ticketUrl: string;
  pr?: { number: number; url: string };
  emoji?: string;             // the workspace emoji as last read
  turn?: string;              // the turn's `at` exactly as `dispatch turn` printed it
  since: string;              // RFC 3339, when it began waiting on the user
};

// activity/<ticket>          One per ticket you follow, replaced in place.
type Activity = {
  head: string;               // what it waits on, such as "Waiting on CI" or "Decided without you"
  text: string; emoji?: string; ticket: string; ticketUrl: string;
  pr?: { number: number; url: string }; at: string;
  decision?: { text: string; url: string; at: string };  // your latest `## Decision` comment on it
};

// manager/wake               When you last wrote, and any trouble the user should see.
type Wake = { at: string; trouble?: string };
```

The page draws `quick` and `reply` once the user can answer on the board. Write them now so stored cards need no change then. A card's words come from your own read. When they would come from a worker's closing message, a sub-agent writes them and copies no token, key or password.

## Kinds, subjects and urgency

A card about a worker's turn, whatever its row, uses the turn's `at` as its subject and sets `turn`. A product, contract or security question goes only on such a card, because a build worker acts on those calls only from a `## Decision` comment. "No controls" means `quick: []` and `reply: false`, and the body says where the user acts.

| What waits on the user | Kind | Subject | Urgency | Controls | On an answer |
| -- | -- | -- | -- | -- | -- |
| An open ticket labeled `security` | `security` | `security` | Urgent | yes, but none when the step is the user's alone, such as a merge | its worker is told, or you start it |
| A question or approval you put to the user (an ADR question, an offer, a design ticket's question, one you could not decide) | `input` or `approval` | the turn | High | yes | the worker is told |
| An arena that failed twice for one turn | `input` | the turn | High | yes | the worker is told |
| A decision that never reached the worker | `input` | the turn | High | yes | the worker is told |
| A turn you cannot read: no worker, no recorded turn, no closing message, `dispatch run` not running | `input` | `unread-turn` | High | yes | the worker is told |
| A worker stuck on a question popup | `input` | `popup` | High | yes | the worker is told |
| An unauthorized test change | `approval` | `test-change` | High | no, answer on the PR | |
| A launch failure | `input` | `launch` | High | yes | you move it back to In Progress |
| The relaunch limit | `input` | `relaunch-limit` | High | no | |
| Missing repo config | `input` | `repo-config` | High | no | |
| Truncated labels | `input` | `labels` | High | no | |
| An abandoned blocker | `input` | `blocker` | High | no | |
| A peer review ticket that needs the user | `input` | `peer-review` | Normal | no, answer in its worker's window | |
| A PR that waits on the user, such as a merge | `review` | `pr<number>` | Normal | Reply | the worker is told |
| A 💤 worker with nothing left to do | `recommendation` | `done` | Normal | no, the user moves it to Done or Canceled | |
| A ticket you recommend starting | `recommendation` | `start` | Low | yes | you start it |
| A ticket you started back in Todo or Backlog | `recommendation` | `todo` | Low | no, removing `ai` parks it | |
| A worker's ticket that overlaps a teammate's | `recommendation` | `overlap` | Low | no, the user marks the duplicate | |

Urgent means something is exposed now. High means a worker is stopped until the user acts. Normal means finished work waits on the user. Low means nothing is stopped.

## When a card leaves

| Subject | Leaves when |
| -- | -- |
| a turn | the user answers in chat, or the worker moved past the turn |
| `pr<number>` | the PR is merged or closed |
| `test-change` | the PR is merged or closed, or the change is gone or authorized on the PR |
| any other | the user answers in chat, what raised it no longer holds at a fresh read, or the ticket closes |

A turn that has a card is the user's. Never restate it, send it to the arena or decide it. An arena already running for it finishes, and the `decision.md` it writes is never posted.

## At each wake and each event

1. **Find the board.** Read its slug from `<dir>/board`. With no file, call `list_artifacts` with the query `Dispatch attention dashboard`, take the artifact whose title is exactly that, and write its slug to the file. When there is no slug or `get_artifact` says it is gone, and no artifact has the title, publish `index.html` and `board.js` from `board/` in this skill's folder with `publish_files`, by absolute path and under those names, then `declare_capabilities` with `{db: {}}`, write the slug to the file and give the link in chat. A new board is empty, so step 4 writes every card and entry from your fresh read. The slug file means one missed lookup never publishes a second board. When the artifact tools are missing or the board cannot be read, skip to step 5.
2. **Read** `cards`, `activity` and `manager/wake` with `db_list` and `db_get`, keeping each document's version.
3. **Do what the skill says** for the wake or event, reading which turns have a card from step 2.
4. **Bring the board in line** in one `db_write`, more when over 50 operations with `manager/wake` in the last:
   - `set` each wanted card that is missing or whose facts changed (urgency, emoji, PR, `since`). Keep its stored words unless what it asks changed.
   - `delete` each card the table above says has left.
   - `set` the activity entry of each ticket you follow, and `delete` the entry of one that closed or whose PR merged.
   - `set` `manager/wake` last, with `at` now and `trouble` when `dispatch run` is not running.

   At an event, steps 3 and 4 cover only the event's ticket. A write refused for a stale version means another session wrote since your read, so leave the board to the next wake.
5. **Chat.** End with one line: `Board: 2 answer, 1 accept, 3 review. <link>`. When step 1 skipped the board, or a write failed for any reason but a stale version, list each card you would have written instead, one line each with its ticket, title and what it needs, then the error. While the board cannot be read you cannot see which turns have a card, so judge which questions are the user's as you would without one.
