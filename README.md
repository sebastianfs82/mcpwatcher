# mcpwatcher

A lightweight Go daemon that registers MCP servers in
[MetaMCP](https://github.com/metatool-ai/metamcp) — from Docker labels for
servers that run in containers, and from configuration files (like Traefik's
file provider) for everything else.

It creates and updates the servers, attaches them to namespaces, and sets them
`INACTIVE` while their container is stopped.

---

## How it works

1. On startup and every `RECONCILE_INTERVAL`, mcpwatcher reads all running
   containers that carry `metamcp.enabled=true` plus all configuration files,
   and makes MetaMCP match them.
2. When a labelled container **starts**, **stops** or is **removed**, or a
   configuration file changes, it reconciles again (bursts are debounced).
3. A server whose **container stops** is set `INACTIVE` in its namespaces and
   comes back `ACTIVE` when the container starts again (`DELETE_ON_STOP=true`
   deletes it instead). A server **removed from a file** is deleted.

mcpwatcher marks every server it manages by ending its description with
`[mcpwatcher:docker]` or `[mcpwatcher:file]`. It never changes or deletes other
servers, and it leaves their namespace membership and status alone. A server
that already exists with the same name (created in the UI or by Terraform) is
taken over unless `ADOPT_EXISTING=false`.

If a source cannot be read (Docker unreachable, a file that does not parse), its
servers are left exactly as they are — an error never reads as "everything was
removed".

---

## Quick start

```yaml
services:
  mcpwatcher:
    image: ghcr.io/sebastianfs82/mcpwatcher:latest
    environment:
      METAMCP_URL: http://metamcp:12008
      METAMCP_EMAIL: admin@example.com
      METAMCP_PASSWORD: ${METAMCP_PASSWORD}
      DEFAULT_NAMESPACES: home
      CONFIG_PATH: /config          # optional: file provider
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
      - ./mcpwatcher:/config:ro
    restart: unless-stopped

  immich-mcp:
    image: ghcr.io/example/immich-mcp:1.0.0
    labels:
      metamcp.enabled: "true"
      metamcp.name: immich          # → STREAMABLE_HTTP http://immich-mcp:3000/mcp
```

MetaMCP's admin API only accepts a browser session, so mcpwatcher signs in with
the **email and password of a MetaMCP user** (an OIDC-only user cannot sign in
this way). The servers and namespaces it creates belong to that user, and it can
only change objects that user owns or that are public.

`METAMCP_URL` can be MetaMCP's internal address: the session cookie is sent even
when MetaMCP marks it `Secure` behind an `https` `APP_URL`.

---

## Docker labels

| Label | Default | Description |
| --- | --- | --- |
| `metamcp.enabled` | — | Must be `true` to register the container |
| `metamcp.name` | container name | Server name in MetaMCP (letters, digits, `_`, `-`). Agents see it as the tool prefix |
| `metamcp.type` | `STREAMABLE_HTTP` | `STREAMABLE_HTTP` (also `http`, `streamable-http`) or `SSE`. STDIO servers run inside MetaMCP and belong in a file |
| `metamcp.url` | built from the next four | Full URL as MetaMCP reaches the server. Exclusive with `host`, `port`, `path`, `scheme` |
| `metamcp.scheme` | `http` | `http` or `https`. For https, MetaMCP (Node.js) must trust the server's certificate: a self-signed or private-CA certificate needs `NODE_EXTRA_CA_CERTS` on the MetaMCP container. Set `metamcp.port` too, since the default port stays `DEFAULT_PORT` |
| `metamcp.host` | container name | Resolves when MetaMCP and the container share a Docker network |
| `metamcp.port` | `DEFAULT_PORT` (`3000`) | |
| `metamcp.path` | `DEFAULT_PATH` (`/mcp`) | Set `/` for servers that answer on the root |
| `metamcp.description` | — | Shown in MetaMCP (the ownership marker is appended) |
| `metamcp.bearer-token` | — | Sent as `Authorization: Bearer …`. **Without this label a token entered in the MetaMCP UI is kept**; an empty value clears it |
| `metamcp.headers.<Name>` | — | Extra request header, e.g. `metamcp.headers.X-Api-Key=…` |
| `metamcp.namespaces` | `DEFAULT_NAMESPACES` | Comma-separated namespaces; an empty value attaches the server to none |
| `metamcp.public` | `false` | `true` makes the server visible to all MetaMCP users |

The prefix is configurable with `LABEL_PREFIX`. Containers with invalid labels
are logged and skipped.

---

## Configuration files

`CONFIG_PATH` is a file or a directory; in a directory every `*.yml`, `*.yaml`
and `*.json` file is read (not recursively, dotfiles skipped). Files are
reloaded on change (`WATCH_CONFIG`) and on every reconciliation. A server name
may only be defined once across all files and labels.

```yaml
servers:
  tibber:
    description: Tibber electricity prices
    type: STDIO                      # default: STDIO with a command, else STREAMABLE_HTTP
    command: uv
    args: [run, --with, "mcp[cli]~=1.5", server.py]
    env:
      # Kept literally: MetaMCP resolves ${...} in a STDIO server's env from its
      # own container environment, so the secret never enters its database.
      TIBBER_API_TOKEN: "${TIBBER_API_TOKEN}"

  cloudflare:
    url: https://mcp.cloudflare.com/mcp
    bearer_token: '{{ env "CLOUDFLARE_API_TOKEN" }}'   # filled in by mcpwatcher
    headers:
      X-Client: mcpwatcher
    namespaces: [home, lab]          # default: DEFAULT_NAMESPACES
    public: false
    enabled: true                    # false skips (and so deletes) the server
```

Every file is rendered as a Go template before it is parsed, with these
functions: `env "NAME"` (fails when unset), `envOr "NAME" "fallback"` and
`file "/run/secrets/x"` (trailing newline trimmed). The template is rendered
**including comments**, so don't write template actions in a comment. Unknown
keys are an error.

---

## Namespaces

- Each managed server is attached to exactly the namespaces it names and
  detached from the others. Missing namespaces are created
  (`CREATE_NAMESPACES`).
- MetaMCP resets every server in a namespace to `ACTIVE` and drops tool
  overrides when the namespace's server list changes. mcpwatcher restores both
  (the `INACTIVE` status of servers it does not manage, and every tool's name,
  title, description and annotation overrides). Tool statuses survive on their
  own. It rewrites the list only when membership actually changes.
- The status of a managed server is owned by mcpwatcher: `ACTIVE` while it is
  defined, `INACTIVE` while its container is stopped. To switch one off for
  good, remove its labels.

Endpoints and API keys are not touched.

---

## Environment variables

| Variable | Default | Description |
| --- | --- | --- |
| `METAMCP_URL` | — | **Required.** MetaMCP base URL, e.g. `http://metamcp:12008` |
| `METAMCP_EMAIL` | — | **Required.** User to sign in as |
| `METAMCP_PASSWORD` / `METAMCP_PASSWORD_FILE` | — | **Required.** Its password, or a file holding it |
| `DOCKER_ENABLED` | `true` | Docker label provider. Uses `DOCKER_HOST` (e.g. a read-only socket proxy) or the Unix socket |
| `LABEL_PREFIX` | `metamcp` | Label prefix |
| `DEFAULT_PORT` / `DEFAULT_PATH` | `3000` / `/mcp` | URL defaults for labels |
| `CONFIG_PATH` | — | File or directory for the file provider |
| `WATCH_CONFIG` | `true` | Reload files as soon as they change |
| `WATCH_POLL_INTERVAL` | `5s` | When inotify is unavailable (e.g. the host's `fs.inotify.max_user_instances` is used up), check the files this often instead. `0` leaves changes to `RECONCILE_INTERVAL` |
| `DEFAULT_NAMESPACES` | — | Comma-separated namespaces for servers that name none |
| `CREATE_NAMESPACES` | `true` | Create missing namespaces |
| `ADOPT_EXISTING` | `true` | Take over a server with the same name that mcpwatcher did not create |
| `DELETE_ON_STOP` | `false` | Delete a container's server when it stops instead of setting it `INACTIVE` |
| `DRY_RUN` | `false` | Log every planned change without making it |
| `RECONCILE_INTERVAL` | `5m` | Full reconciliation interval (`0` disables) |
| `DEBOUNCE` | `2s` | Wait for a burst of events to settle |
| `HEALTH_ADDR` | `:8080` | Health endpoint address |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |

Invalid values stop mcpwatcher at startup.

`GET /healthz` returns 200 when Docker and MetaMCP answer and the last
reconciliation could read MetaMCP, 503 otherwise. Its JSON body also lists
definitions that could not be applied.

---

## Migrating from Terraform or the UI

1. Add the labels and files, then run once with `DRY_RUN=true`. Each existing
   server shows up as `adopting server … changes=[…]`; with matching
   definitions the only change is `description` (the marker).
2. Stop managing the servers and the namespace's server list elsewhere — a tool
   that owns the full list (like a Terraform `metamcp_namespace`) would detach
   what mcpwatcher adds. With Terraform, `removed { lifecycle { destroy = false } }`
   forgets them without deleting them.
3. Run without `DRY_RUN`.

---

## Development

```sh
make test        # go test ./...
make lint        # go vet + golangci-lint
docker build -t mcpwatcher .
```

Tested against MetaMCP 2.4. The admin API is MetaMCP's internal tRPC API
(`/trpc/frontend.*`), which is not versioned; a MetaMCP upgrade can change it.
