# komposer

A small, API-driven manager for docker compose: one **root stack** for shared
infrastructure (the reverse proxy and anything every project relies on), and
any number of **stacks** that each run as their own, independent compose
project.

Single Go binary (huma on `net/http`, SQLite via GORM, no cgo) with the React
UI embedded.

## The model

```
root stack  (komposer-root)     traefik, shared services
   │
   ├── shared network "komposer"   ← external network komposer creates
   │
   ├── blog    (komposer-blog)     web ──┤   db (private)
   └── grafana (komposer-grafana)  app ──┤   (private)
```

- **Each stack is its own compose project** (`komposer-<name>`). You bring
  stacks up and down independently; one stack's `down` never touches another.
  komposer deliberately does *not* use compose `include:`, because that merges
  everything into one project.
- **Stacks opt services into the shared network**, using an extension field
  in their own compose file:

  ```yaml
  x-komposer:
    expose: [web]
  ```

  On `up`, komposer generates `.komposer.override.yaml` to attach just those
  services to the shared network, alongside the networks they already have.
  Everything else stays on the stack's private network, so a stack's database
  can't be reached from other stacks.
- **Files on disk are the source of truth.** Each stack is a folder you can
  read, diff and put in git:

  ```
  data/
    komposer.db            metadata and operation history
    token                  API token (0600)
    stacks/root/compose.yaml
    stacks/blog/compose.yaml
    stacks/blog/.env       0600
    stacks/blog/config/    your own files, from the Files tab
  ```

  Saving in the UI or API writes the files. Changes take effect on the next `up`.

## Running

```sh
make build                 # builds the UI, then bin/komposer with it embedded
./bin/komposer             # http://127.0.0.1:8080
```

On first start komposer writes a random API token to `data/token`. Paste it
into the UI. Set `KOMPOSER_TOKEN` to choose your own.

| Flag        | Env                | Default          |
|-------------|--------------------|------------------|
| `-listen`   | `KOMPOSER_LISTEN`  | `127.0.0.1:8080` |
| `-data`     | `KOMPOSER_DATA`    | `./data`         |
| `-network`  | `KOMPOSER_NETWORK` | `komposer`       |
| `-docker`   | `KOMPOSER_DOCKER`  | `docker`         |
| `-nft`      | `KOMPOSER_NFT`     | `nft`, or e.g. or e.g. `"sudo -n nft"` |
| `-backups`  | `KOMPOSER_BACKUPS` | `/backups`       |

**Security:** anyone with API access can run arbitrary containers, which is
root on the host. Because of that, the API always requires a token, even on
loopback. Before exposing it beyond localhost, put it behind TLS.

### Installing as a service (Linux)

```sh
sudo ./komposer install -listen 172.17.0.1:8080   # behind the root stack's Traefik
```

`install` copies the binary to `/usr/local/bin`, writes and enables
`komposer.service`, starts it and waits until it answers. It takes the same
flags as the server, defaulting `-data` to `/var/lib/komposer`.

- **Upgrade:** run the new binary's `install` again. Flags you do not pass are
  kept from the current unit, so an upgrade never moves you to an empty data
  directory.
- **Moving from a hand-started komposer:** `install` refuses while another
  komposer runs outside systemd, and tells you which `-data` it uses so you can
  keep its stacks and firewall state.
- **Safe to retry:** it checks that the listen address is free before changing
  anything.
- **Uninstall:** `sudo komposer uninstall` stops and removes the service. The
  binary, the data and the loaded firewall rules stay.

Running as a service matters for the firewall (below). A restart after a
crash rolls back an unconfirmed apply, and a start at boot reloads the
confirmed rules.

## Firewall

The Firewall page manages the host's inbound rules with nftables (Linux only).

- **Covers published container ports.** Docker DNATs published ports before
  the host's input rules see them, so a normal host firewall does not
  protect them. komposer also filters that traffic, matched on the port as
  published on the host. A rule for 5432 means 5432, whether Postgres runs
  on the host or in a container.
- **Touches only its own table** (`inet komposer`), replaced atomically.
  Docker's tables and the distro firewall's tables are left alone. Drops in
  komposer's table are final, but its accepts cannot override another
  firewall's drops.
- **Every apply is a trial.** The rules go live, and unless you confirm them
  within the window (60 s by default) the previous rules come back. If
  komposer stops mid-trial, it rolls back when it shuts down, or on its next
  start after a crash.
- **Lockout guard.** Apply is refused if no rule lets SSH (and komposer's own
  port, when it listens beyond loopback) in from everywhere while the default
  is drop. You can override it explicitly.
- **Survives reboots.** The last confirmed rules are applied again when
  komposer starts.
- **Needs CAP_NET_ADMIN.** Run as root (`komposer install` does), or set
  `-nft "sudo -n nft"`.

Design and threat notes: `docs/specs/2026-12-03-spec-firewall.md`.

## Backups

Each night komposer exports to `/backups` (root only), then uploads an encrypted
copy to S3 with restic. Docker is all it needs.

```
/backups/komposer/komposer.db
/backups/stacks/keycloak/files.tar       compose file, .env, files
/backups/stacks/keycloak/postgres.dump   an export
```

A stack says how to export its live data. The command runs in the service's
container, and its output is the backup:

```yaml
x-komposer:
  backup:
    - name: postgres.dump
      service: postgres
      command: pg_dump -U $$POSTGRES_USER -Fc -Z0 $$POSTGRES_DB
```

Write variables as `$$NAME`. `env: [NAME]` passes an export variables from
`.env`. No deploy is needed: the next backup uses it. If an export fails, its
previous copy is kept and the rest still uploads, but the backup counts as failed.

For a future `komposer restore`, an export can also say how to load it back:
`restore` reads the export on stdin, once `ready` succeeds. Both run like
`command`:

```yaml
      ready: pg_isready -h 127.0.0.1
      restore: pg_restore -U $$POSTGRES_USER -d $$POSTGRES_DB --clean --if-exists --no-owner
```

**Files from the host**, such as an unseal key, are never backed up. The
Backups page lists every one a stack mounts. Keep your own copy of those you made.

**The bucket.** Turn on versioning, and add a lifecycle rule that deletes
noncurrent versions after 30 days. The key needs the following and nothing
more; without `s3:DeleteObjectVersion`, a hacked host can't destroy your
history right away. To replicate to another region, replicate delete markers
too, and add the same lifecycle rule there.

```json
{"Version": "2012-10-17", "Statement": [
  {"Effect": "Allow", "Action": ["s3:ListBucket", "s3:GetBucketLocation"], "Resource": "arn:aws:s3:::my-bucket"},
  {"Effect": "Allow", "Action": ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"], "Resource": "arn:aws:s3:::my-bucket/komposer/*"}
]}
```

**Checking a backup:** `sudo komposer restore -check` fetches the latest backup
into a temporary folder, and reports whether it could rebuild the host: missing
exports, exports older than the backup, archives that cannot be unpacked, and
files from the host that are not here. It changes nothing, and also runs while a
backup is in progress. It uses the backup settings saved in the data folder, or
`RESTIC_*` and `AWS_*` variables, or asks. `-snapshot ID` checks an older backup.
The copy needs room for the whole backup plus 1 GiB, and `/tmp` is often in
memory: on a host with large backups, point `-temp` at a folder on disk.

**Restoring:** `docs/restore.md`. Design notes: `docs/specs/2026-12-08-spec-backups.md`
and `docs/specs/2026-12-15-spec-restore.md`.

## API

- Interactive docs: `/api/docs`
- OpenAPI document: `/api/openapi.json`, or `komposer openapi` without a running server

| Method | Path | |
|---|---|---|
| GET | `/api/stacks` | list, with live status |
| POST | `/api/stacks` | create |
| GET/PUT/DELETE | `/api/stacks/{name}` | read, edit files, delete (only when it has no containers) |
| POST | `/api/stacks/{name}/validate` | `docker compose config` + `x-komposer` checks |
| POST | `/api/stacks/{name}/actions/{up\|down\|pull\|restart}` | runs in the background, returns an operation |
| GET | `/api/operations/{id}` | operation status and output |
| GET | `/api/stacks/{name}/operations` | history |
| GET | `/api/stacks/{name}/containers` | `docker compose ps` |
| GET | `/api/stacks/{name}/logs?tail=&service=` | recent logs |
| POST | `/api/stacks/{name}/console` | a ticket for one console connection (see Console) |
| GET | `/api/console` | the console WebSocket; takes a ticket, not the token |
| GET/DELETE | `/api/stacks/{name}/files` | list; delete one file or empty folder (`?path=`) |
| GET/PUT | `/api/stacks/{name}/files/content` | read, or create/replace, a text file |
| POST | `/api/stacks/{name}/files/folders` | create a folder |
| GET | `/api/firewall` | policy, availability, pending/applied state |
| PUT | `/api/firewall/policy` | save the draft (nothing changes on the host) |
| POST | `/api/firewall/preview` | rendered ruleset, lockout findings, `nft -c` result |
| POST | `/api/firewall/apply` | apply as a trial (`{"force": true}` overrides the guard) |
| POST | `/api/firewall/confirm` · `/rollback` | keep or undo the trial |
| GET | `/api/firewall/live` · `/history` | loaded table; audit log |
| GET | `/api/backups` · `/runs` · `/coverage` | status; history; what is and isn't backed up |
| PUT | `/api/backups/settings` | schedule, storage, retention |
| POST | `/api/backups/connect` · `/runs` | test the storage; back up now |

Only one operation runs per stack at a time. A second request returns `409`.

`up` recreates a container whenever a config or secret it mounts changes,
even though compose alone would not notice (inline `configs.content`, or the
contents of a config/secret file). komposer adds a keyed hash label for this.
The same goes for files bind-mounted read-only from the stack's folder
(`./config:/app/config:ro`). Writable mounts are treated as data and ignored.

### Files

The Files tab creates text files and folders in the stack's folder, for the
compose file to mount by relative path. Set an owner (`uid:gid`) when the
container is not root and has to write there. All access is confined to the
stack's folder, even through symlinks a container plants in it. Design notes:
`docs/specs/2026-12-08-spec-stack-files.md`.

### Console

Each running container on the Containers tab has a **Console** button, which
opens a terminal in it, like `docker exec -it`.

- **Leave the command empty** for `bash`, or `sh` when the container has no
  `bash`.
- **Or give a command**, which runs through the container's own `sh -c`, so
  its variables expand: `psql -U "$POSTGRES_USER" "$POSTGRES_DB"`,
  `./app migrate`.
- **A container with no `sh`** (distroless, for example) can only run a
  command. komposer can't stop that command when you close the console, so it
  runs until it ends.

Closing the console ends everything started in it, background jobs included.
That covers the Close button, closing the tab and a dropped connection. A
console closes after 30 minutes without input, and at most 5 can be open at
once. komposer logs each open and close with the program's name, never its
arguments or anything typed.

**Through a proxy:** the browser connects to `/api/console` over a WebSocket.
Traefik passes WebSockets through as they are. A proxy that rewrites `Host`
breaks the console, because komposer refuses connections whose `Origin`
doesn't match. Design notes: `docs/specs/2026-12-22-spec-console.md`.

Validate and `up` also report compose warnings (such as an unset variable
silently becoming empty), and refuse a stack whose Traefik router, service or
middleware names are already used by another running service. Traefik drops
both routes when that happens.

## Development

```sh
make dev     # API on :8080, Vite on :5173 (proxies /api)
make gen     # regenerate ui/src/api/schema.d.ts after changing API types
make test
```

The UI's API client is generated from the huma handlers (`openapi-typescript`
+ `openapi-fetch`). After changing a Go input or output type, run `make gen`
and the TypeScript compiler will point at every place that needs updating.
