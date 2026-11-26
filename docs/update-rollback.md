# Container update rollback

Date: 2026-11-11.

## Contract

`POST /api/container/:id/update/rollback` accepts the same `id` used by update
cancel. It rolls the most recent successful update back to the old container
that was preserved as `<container>-<update-timestamp>`.

The server performs this sequence:

1. stop the updated container;
2. rename it to `<container>-rollback-<timestamp>`;
3. rename the preserved old container back to the original name;
4. start the old container when the update record says it was running.

The quarantined updated container is retained for diagnosis. Rollback is not
automatically chained: a failed rollback attempts to restore the updated
container instead of half-switching the workload.

`GET /api/container/updates` now returns `canRollback` and `rolledBackAt`.
`canRollback` is true only for a succeeded update whose old container backup was
preserved.

## Boundary

This endpoint cannot restore an update whose backup container was removed by
the legacy `DelOldContainer=false` opt-out. Those records return a clear
business error instead of attempting to recreate an incomplete container.
