# Peer reviews

When a teammate opens a pull request on one of your repos, dispatch can start a worker that reviews it for you. The worker puts a verdict label on the PR and writes its findings on a local ticket. It says nothing to your teammate beyond that label until you have read a draft comment and said yes.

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
