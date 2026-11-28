## What

What this PR changes, in a sentence or two. Link the issue it closes
(`Closes #N`) if there is one.

## Verification

How you verified it works — the project's bar is end-to-end, not just
unit tests. For backend changes, the checklist:

- [ ] `go test -p 1 ./...` green (needs `docker compose up -d db`)
- [ ] New routes added to the `TestSecurityAudit` inventory (auth + tenant
      isolation are verified for you — see `docs/security/audit-2026-11-21.md`)
- [ ] Touched the live API or browser to confirm the behavior

For web-only changes: `npm run build` green + what you clicked.

## Notes

Design decisions, trade-offs, anything a reviewer should look at twice.
