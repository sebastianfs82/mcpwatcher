# Changelog

## v0.1.2

- `metamcp.scheme` accepts `http` and `https` (case-insensitive) and rejects
  anything else; documented https use.

## v0.1.1

- File provider: when inotify cannot be used (for example "too many open
  files" because the host's `fs.inotify.max_user_instances` is used up), log
  one warning and poll the files every `WATCH_POLL_INTERVAL` (default `5s`)
  instead of logging an error every 30 seconds.

## v0.1.0

First release.

- Registers MCP servers in MetaMCP from Docker labels (`metamcp.*`) and from
  configuration files (file or directory of YAML/JSON, Go templates, live reload).
- STREAMABLE_HTTP and SSE servers from containers; STDIO, SSE and
  STREAMABLE_HTTP servers from files.
- Attaches servers to namespaces (`metamcp.namespaces`, `DEFAULT_NAMESPACES`),
  creating missing ones; restores the server statuses and tool overrides that
  MetaMCP resets when a namespace's server list changes.
- Stopped containers: server set `INACTIVE` (or deleted with `DELETE_ON_STOP`).
  Servers removed from a file are deleted.
- Ownership marker in the description; adopts existing servers with the same
  name (`ADOPT_EXISTING`). `DRY_RUN` mode.
- Signs in with email and password and renews the session on expiry; works
  against MetaMCP's internal http address with a Secure session cookie.
- `/healthz` endpoint and Docker `HEALTHCHECK`.
