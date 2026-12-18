# Hand check for answering on the board

No automated test reaches the artifact database or a browser, so `board_page_test.go` proves only `boardView` and `answerFor`. Run this after changing how the page writes an answer or how the manager takes one, and record the result in the PR. You play the manager with `db_write`, and the user in a browser.

Publish `skills/manage/board/` under a scratch title, never Dispatch attention dashboard, which a manager session would take for the real board. Declare `{db: {}}`, `set` a card with a `turn` and two quick answers and a `review` card with `reply: true`, and open the page in two tabs.

| Step | What must happen |
| -- | -- |
| Tap a quick answer in one tab | The card turns grey in place in both tabs with no reload. `answers/<card id>` is version 1 |
| `set` the grey card with a new title | Both tabs show the new title, still grey. The answer is unchanged, still version 1 |
| Press Undo | The card is restored in both tabs. The answer is version 2 with `withdrawn: true` |
| Send the taking write (`delete` the answer, `set` a taken answer, `delete` the card) with the answer's `ifVersion: 1`, as a manager that read before the Undo | Refused with `version_mismatch`, and nothing is written |
| Tap the other quick answer, then send the taking write with `ifVersion: 2` | The card is grey with the new answer, at version 3. The write is refused |
| Read again and send the taking write with `ifVersion: 3`. Until it commits, a crashed manager has changed nothing | The card leaves both tabs and one taken answer exists with `state: "taken"`. A turn's answer is then told with `dispatch tell --turn`, which sends once per turn |
| Send a Reply on the `review` card and take it, without deleting the card | The card stays, no longer grey |
| `set` that taken answer to `sending`, as a manager that crashed mid-send, then to `may not have been sent`, as the next wake does | Nothing extra shows for `sending`. Then the Manager activity lane shows "Your answer may not have been sent" with the reply's words |
| Publish a page that runs `db.doc('answers/<an id with no document>').update({withdrawn: true})` and shows the result, which is what Undo does after the manager took the answer | The update is rejected with `invalid_argument` and no document is created |
