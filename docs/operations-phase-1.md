# Operations phase 1

Date: 2026-11-11.

This phase adds the server-side foundation for production operations without
changing any legacy API contract.

## Contracts

All routes require the existing JWT. The response envelope remains
`{code,msg,data}`.

### `GET /api/tasks`

Returns one read-only snapshot that merges:

- persisted container update records;
- in-memory generic operation progress;
- recent Compose lifecycle jobs.

The task shape is:

```json
{
  "id": "stable-id",
  "type": "container-update | compose | operation",
  "name": "web",
  "status": "queued | running | succeeded | failed | canceled | interrupted",
  "source": "api | server",
  "canCancel": false,
  "createdAt": "2026-11-11T12:00:00Z",
  "updatedAt": "2026-11-11T12:00:01Z"
}
```

### `GET /api/events`

Returns `text/event-stream`. Clients receive:

- `ready` after connecting;
- `tasks` when the aggregate snapshot digest changes or at initial connect;
- `update` for task/audit events published in-process.

The stream includes a keepalive every five seconds. It remains intentionally
stateless; reconnecting clients should call `GET /api/tasks` first.

### `GET /api/audit?limit=100`

Returns the newest 100 audit entries (maximum retained: 500). Entries contain
time, actor/source, coarse action, method/path, HTTP status, and duration. They
never contain headers, query strings, tokens, or request/response bodies.

## Audited traffic

All non-read `/api/**` operations are audited except `/api/auth`. Authorized
API callers are recorded as `local-admin`, which reflects the current single-
administrator auth model. Authorized MCP calls are recorded with source `mcp`
and actor `mcp-client`; denied calls are recorded as unauthenticated.

## Known boundaries

- Audit persistence is a bounded JSON file, not an append-only external log.
- MCP now supports three tool policies: `all`, `read_only`, and `allowlist`.
  One access key still authenticates the endpoint, but `tools/list` and
  `tools/call` honor the selected policy.
- Compose executor does not yet emit granular phase events, so the event stream
  also compares task snapshots every five seconds.
- The actor model remains single-admin. Distinguishing users requires identity
  claims in JWT and a role model.
