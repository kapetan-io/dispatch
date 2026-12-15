---
name: principle-encode-lessons-in-structure
description: "Apply when you write, enforce or review an instruction or convention that code, text or files must follow, and when a correction has recurred or a rule that was written down has been broken and you are choosing the fix. Once that has happened, a rule a script can check becomes a linter, static check, runtime check or script that fails CI, instead of text."
---

# Encode Lessons in Structure

Encode rules in mechanisms (tools, code, metadata, automation) instead of textual instructions.

**Why:** Textual instructions are easy to miss. They require the reader to notice, remember, and comply. Structural mechanisms (lint rules, metadata flags, runtime checks, automation scripts) enforce the rule without cooperation.

**When to build one.** A correction has come a second time, or a rule that was written down has been broken. Quote the earlier correction or the broken rule, and name the mistake the check would have caught, in the ticket or the PR. Until then a convention gets a sentence in the relevant skill or CLAUDE.md, because every check costs upkeep.

**Sort the rule.** It is judgment-free when a script gives the same verdict every time for the same input without reading for meaning: a banned string, a required field, a forbidden path or reference.
1. Judgment-free: encode it as a lint rule, a static check, a runtime check or a script, and delete the instruction. A reviewer who can't edit asks for the check once the rule has been broken.
2. Needs judgment: write the instruction with an example of the failure.

**A check blocks.** It fails CI or the command that runs it, and its error says what is wrong and what to do instead. A warning gets ignored the way text does. Fix the existing violations in the same change. If the pattern is already common, fail only when a change adds more, since a check that fails every change gets switched off, and file a ticket for the rest.

**Pick the strongest mechanism.** When more than one would work, choose the strongest the situation allows (an unrepresentable state that cannot compile, then a linter or banned API that fails CI, then a canonical helper backed by a check that fails when code bypasses it, then a runtime check), because agents copy whatever the surrounding code already does and a weaker guard becomes the next template.

**Feedback loop:**
- **Route to the right layer.** When the human intervenes or a check fails, a one-off is fixed in place. A recurring mistake gets a check when a script can decide it, and a line in the relevant skill or CLAUDE.md when it needs judgment. A systemic issue becomes a principle.
- **Close the loop.** Apply the fix now, or file a ticket for one that can't land in this change. "I'll keep that in mind" does not persist, and fixing one instance while leaving the pattern intact guarantees a repeat.

Adapted from pstack by Lauren Tan (MIT). Notice in `../principles/LICENSE-pstack`.
