# ADR-0040: One public repository

- **Status:** Accepted (2026-12-22). The project lead: "Let's move everything
  to public-pool and get rid of public-pool source."
- **Date:** 2026-12-22
- **Deciders:** project lead
- **Related:** ADR-0010 (chart), ADR-0027 §6 (releases), docs/releasing.md

## Context

The chart, examples and guides lived in Gin-G/public-pool, and everything else
in Gin-G/public-pool-src, which pinned the first as a git submodule. Most
changes touch the chart and the code together (values, the admission fence,
RBAC, CRD copies, guides), so they took two pull requests in a fixed order.

## Options

### Option A: two repositories, the source private

- **Pros:** the source isn't there to copy.
- **Cons:** little is hidden: the images are public, the launch pages are
  readable Python in theirs, and the source had already been public. Sites are
  asked to run an agent on their own cluster that they can't read. Releases
  need a key to the other repository, and every guide has to work without the
  source.

### Option B: two public repositories

- **Pros:** people who install see only the chart and guides.
- **Cons:** two pull requests per change, or a publishing step.

### Option C: one public repository

- **Pros:** one commit, one review, one CI run. Site admins can read what they
  run, and build it.
- **Cons:** people who install see the source beside the guides.

## Decision

**Option C**, in Gin-G/public-pool: the name people know, and its links to the
chart and guides keep working.

## Consequences

- The Go module is `github.com/Gin-G/public-pool`.
- Releases are signed as Gin-G/public-pool's `release.yaml`.
- The images that Gin-G/public-pool-src pushed to ghcr.io are linked to it.
  Gin-G/public-pool's workflows need write access to those packages before they
  can push (docs/releasing.md, Configuration).
- Older ADRs that say `public-pool-src` or `install/` mean this repository.
- Both repositories' histories are kept in this one.
