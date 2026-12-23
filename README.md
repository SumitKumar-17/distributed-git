# Halyard (distributed-git)

**Halyard** is a research implementation of a distributed Git storage engine: Git repositories whose source of truth is a write-ahead log in S3-compatible object storage, served by disposable local replicas. Inspired by the architecture described in "Git at any scale" (https://cursor.com/blog/git-at-any-scale). This is an independent study, not Cursor's code.

Status: early research. See `docs/implementation-roadmap.md` for what exists and what does not.

## Docs

- `docs/research-notes.md`: what the article states vs. leaves open
- `docs/architecture.md`: system overview
- `docs/design-decisions.md`: our independent design choices and tradeoffs
- `docs/protocol.md`: WAL, index and gossip formats
- `docs/implementation-roadmap.md`: milestones and known gaps
- `AGENTS.md`: contributor and agent guidelines
