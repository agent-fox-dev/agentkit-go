# Releasing

What a release of AgentKit consists of and how to cut one. It is written for
maintainers.

## Contents

- [What is released](#what-is-released)
- [Cutting a release](#cutting-a-release)
- [The codebox image](#the-codebox-image)
- [The last release with sandboxes](#the-last-release-with-sandboxes)

## What is released

| Artifact | How it is published |
|---|---|
| The Go modules | Git tags. Go resolves the root module from `vX.Y.Z` and each nested module from a tag with its directory as prefix: `codesearch/vX.Y.Z`, `gittools/vX.Y.Z`, `mcpserve/vX.Y.Z` and `cmd/codebox/vX.Y.Z`, the tag `go install …/cmd/codebox@vX.Y.Z` resolves. `cmd/codebox` replaces `cmd/agentkit-tools`, which was never tagged: origin holds no `cmd/agentkit-tools/*` tag. |
| The codebox image | `ghcr.io/agent-fox-dev/codebox`, built from `containers/codebox/Containerfile` for linux/amd64 and linux/arm64 by `.github/workflows/build-codebox-image.yaml` when a `cmd/codebox/vX.Y.Z` tag is pushed, and tagged `X.Y.Z` and `latest`. |

Nothing else is published: no binaries, archives, formulae or charts.

## Cutting a release

1. Merge everything for the release into `main` and make sure CI is green.
   A maintainer runs `make check-release` on the release commit, and
   `make test-image`, which builds the codebox image with Podman and runs
   it.
2. Tag the release commit for the root module and the nested modules, and
   push the codebox tag on its own, after the others:

   ```bash
   git tag v0.10.0
   git tag codesearch/v0.10.0
   git tag mcpserve/v0.10.0
   git tag gittools/v0.10.0
   git tag cmd/codebox/v0.10.0
   git push origin v0.10.0 codesearch/v0.10.0 mcpserve/v0.10.0 gittools/v0.10.0
   git push origin cmd/codebox/v0.10.0
   ```

   The `cmd/codebox/v0.10.0` push starts the image build, which publishes
   `ghcr.io/agent-fox-dev/codebox:0.10.0` and moves `:latest` to it. It gets
   a push of its own because GitHub starts no workflow for the tags of a push
   that carries more than three. When a build did not start, run
   `build-codebox-image.yaml` by hand on the tag.

## The codebox image

`build-codebox-image.yaml` runs on a push of a `cmd/codebox/v*` tag and by
hand (`workflow_dispatch`), through the reusable `inc-build.yaml` with
`tag_prefix: cmd/codebox/`. `.github/scripts/image-version.sh` takes the
version from the `cmd/codebox/v*` tags alone, so the root's and the other
modules' tags on the same commit do not count: the tag on the commit is a
release (`0.10.0`), and any other commit gets `git describe` of the nearest
such tag (`0.10.0-3-gabc1234`), or its short SHA. Only a run on a release tag
moves `latest`; a manual run from a branch never does.

Before the first release, set in the repository's settings:

| Kind | Name | Value |
|---|---|---|
| Variable | `REGISTRY` | `ghcr.io` |
| Variable | `REGISTRY_ORG` | `agent-fox-dev` |
| Secret | `REGISTRY_USERNAME` | the account that pushes |
| Secret | `REGISTRY_TOKEN` | a token of that account with `write:packages` |

The image is `${REGISTRY}/${REGISTRY_ORG}/codebox`. The Containerfile pulls
its base images from `registry.access.redhat.com`, which needs no
credential.

## The last release with sandboxes

AgentKit no longer creates sandboxes
([ADR 08](adr/08-leave-sandboxes-to-the-platform-that-runs-them.md)).
`v0.9.1`, on commit `f421f0b`, is the last release whose tree holds the
sandbox module, its gateway and its image. That module was never tagged, so a
program that still needs it pins it by commit:
`go get github.com/agent-fox-dev/agentkit-go/sandbox@f421f0b`, which Go
resolves to a pseudo-version.
