# ADR 11: Scrub only what the git tools say themselves

- **Status:** Accepted
- **Date:** 2026-12-19

## Context

The git tools send the operator's token to the allowed remotes, and the
model must never see it. The remotes' URLs may carry a credential too. The
plan for the tools said to remove the token and every allowed remote's URL
from every `Detail` and every `Text` a tool returns.

`Text` is mostly the repository's own content: a file `git_show` prints, a
patch, a commit message. A README that says `git clone
https://github.com/o/r.git` is common. Scrubbing `Text` turned that line into
`git clone origin` while `Data` kept the original, so the file the model read
was not the file in the repository. That breaks what `git_show` promises: a
file's content as `Text`. It also bought no secrecy. The same content reaches
the model through `Data`, which was never scrubbed, and a token committed to
the repository is already readable by anything that reads the repository.

## Decision

**`Detail` is scrubbed on every result.** Every refusal and every error
passes through it, go-git's errors included, and those are where a URL or a
request carrying the token would appear. Each allowed remote's URL becomes
the remote's name, and the token becomes `[token]`. Both URLs are scrubbed:
the one `New` read and the one configured now.

**`Text` is left as it is.** It holds the repository's content, or names and
SHAs the tools chose. No tool writes the token or a URL into it.

**The URL `New` reads is the only one contacted.** Every fetch, pull and push
uses the URL each allowed remote had when `New` ran, never the one the
configuration holds at call time. A remote rewritten later, to `http://` or
another host, never receives the token.

## Consequences

The model reads files, diffs and messages exactly as the repository holds
them. A secret is kept from the model by never writing it to the repository
and never putting it in a URL. Scrubbing output cannot do that job.
