# Feature spec: restore

Status: `restore -check`, the `ready` and `restore` fields, the manifest and the
list of host files are built. The restore itself is proposed. It will replace
most of the manual steps in `docs/restore.md`.

## Requirement

On a new host with Docker, `komposer restore` fetches a backup, puts every stack
and its data back, starts them in order and installs komposer as a service. If
it stops partway, running it again continues.

```sh
sudo ./komposer restore -check                       # starts nothing; checks the backup
sudo ./komposer restore -listen 172.17.0.1:8080
```

It asks for the repository, storage keys and encryption password.

A stack says how to restore an export next to how to make it:

```yaml
x-komposer:
  backup:
    - name: postgres.dump
      service: postgres
      command: pg_dump -U $$POSTGRES_USER -Fc -Z0 $$POSTGRES_DB
      ready: pg_isready -h 127.0.0.1
      restore: pg_restore -U $$POSTGRES_USER -d $$POSTGRES_DB --clean --if-exists --no-owner
```

Both run in the service's container, like `command`, and get the same `env`.
`restore` reads the export on stdin. `ready` succeeds once it can run.

## Abuse and failure cases

- **A1** Run on a working host, it overwrites live data. → R1
- **A2** The old host is still running, so two copies of each app are live. → R2
- **A3** The new host backs up half-restored apps, and good backups are pruned. → R3
- **A4** Firewall rules made for the old host lock the operator out. → R4
- **A5** A file outside the stack folders, such as OpenBao's `unseal.key`, is
  missing. Docker creates an empty **folder** in its place. → R5
- **A6** An app starts against an empty database and fills it before the data is
  back. → R7
- **A7** Data is loaded into Postgres while its image is still setting up: it
  accepts connections, then restarts. → R7
- **A8** A rerun loads old data over data written since. → R8
- **A9** An old export is restored without anyone noticing, because a failed
  export leaves its previous copy in place. → R6
- **A10** A crafted archive writes outside its stack's folder. → R9
- **A11** Keys show in the process list or shell history, or secrets stay behind
  on disk. → R10
- **A12** A deleted stack comes back, because its old exports are still in the
  backup. → R6
- **A13** The host was hacked, and the restore brings the attacker back. → R11

## Requirements

- **R1** It refuses to start if the data folder has a `komposer.db`, the backup
  folder is not empty, or Docker has any container or volume of a `komposer-*`
  project. There is no flag to override this. A restore in progress is
  recognised by its state file (R8).
- **R2** It shows the backup's date and asks for confirmation that the old host
  is off. `-yes` answers this for scripts.
- **R3** The backup settings are saved with nightly backups **off**. The final
  summary says to turn them on once the apps have been checked.
- **R4** The firewall policy is restored as a draft only. Past applies are
  removed from the restored database before komposer opens it, so nothing is
  loaded at startup. The operator applies the draft as usual, with the lockout
  guard and automatic rollback.
- **R5** Before starting anything, it lists every bind mount source outside the
  stack folders that does not exist, and stops. The Backups page lists the same
  paths on a working host, as files the backup does not include.
- **R6** Before starting anything, it shows each stack with its exports, their
  dates and whether they have a `restore` command. An export more than a day
  older than the backup is marked. Stacks come from the database; other folders
  in the backup are listed and ignored.
- **R7** For each stack: start only the services that have a `restore`, and what
  they depend on; wait up to 5 minutes for `ready`; run `restore`; then start
  the whole stack. Without `ready`, it waits for the container to be running.
- **R8** Each finished step is recorded in `restore.json` in the data folder. A
  rerun skips finished steps, so data is never loaded twice. If a `restore`
  command was interrupted or failed, the rerun asks whether to run it again or
  leave it to the operator.
- **R9** Archives are unpacked through `os.Root`. Only regular files and folders
  are accepted, with their owners and modes. Stack names must match the stack
  name pattern.
- **R10** Keys are read from a prompt without echo, or from `RESTIC_*` and
  `AWS_*` variables, never from flags. They reach docker by name. The output of
  a failed command is shown, but not stored. `-check` unpacks into a 0700 folder
  and deletes it at the end.
- **R11** `-snapshot` chooses an older backup. The default is the latest.
- **R12** Order: `root`, then the stacks in `-first` (default
  `openbao,keycloak,propolis`), then the rest by name. A failure in `root` or a
  `-first` stack stops the restore. Any other failure is reported at the end,
  the remaining stacks still start, and the exit code is 1.
- **R13** Every backup includes `komposer/manifest.json`: a format version, the
  time, and the `-listen`, `-data` and `-network` settings. Restore uses them
  unless overridden, and refuses a format newer than it knows.
- **R14** komposer is installed last, with a new API token. Nothing can be
  deployed through the API or UI while a restore runs.

`-check` fetches the backup into a temporary folder, reports on R5, R6, R9 and
R13, then stops. It skips R1, so it also runs on the live host. It uses its own
restic container name, because a backup removes any container with the usual one.

The exports are restored into the backup folder itself (`/backups`), so they
also serve as the last good copies if the first new export fails.

## Restoring OpenBao

OpenBao needs initialising before it accepts a snapshot, so its restore command
is longer. `ready` accepts exit code 2, which means sealed:

```yaml
ready: bao status >/dev/null 2>&1; [ $$? -ne 1 ]
restore: |
  set -e; umask 077
  cat > /tmp/in.snap
  export BAO_TOKEN=$$(bao operator init -format=json </dev/null |
    sed -n 's/.*"root_token": "\([^"]*\)".*/\1/p')
  n=0
  until bao operator raft snapshot restore -force /tmp/in.snap; do
    n=$$((n+1)); [ $$n -lt 15 ]; sleep 2
  done
  rm /tmp/in.snap
```

The token it creates stops working once the snapshot is restored. The old root
and recovery keys, AppRoles and `secret_id`s work again.

komposer's own OpenBao settings
([proposed separately](https://github.com/DragonSecurity/komposer/pull/12)) are
not in the backup. If a stack uses `{vault:…}` and they are not set, restore asks
for them before starting the first such stack. The `secret_id` from before works,
if it was kept somewhere else.

## What must be kept off the host

Without these, there is no full restore:

- The repository address and region, storage keys and encryption password.
- OpenBao's `unseal.key`.
- Any other file the Backups page lists as not included (R5).

Also keep OpenBao's recovery keys, komposer's OpenBao `role_id` and `secret_id`,
and access to the DNS zone.

## Out of scope

- Moving DNS. Let's Encrypt certificates are issued again once it points at the
  new host.
- Data written since the last backup: up to a day, with nightly backups.
- Cleaning a hacked backup. Use one from before the break-in, and rotate every
  secret.
- Restoring one app on a working host. `docs/restore.md` still covers that.
- Moving to a host with a different CPU architecture.
- Exporting the configuration to git. It would give history and diffs, but not
  data, and needs its own spec for keeping secrets out.

## Acceptance tests

On a Linux VM, with a local restic repository:

- Back up a host running Traefik, Postgres with an app, and OpenBao with a static
  seal. Restore to a clean VM with one command. The app's rows and an OpenBao
  secret are there, and an old `secret_id` logs in.
- On the original host, restore is refused and nothing changes, but `-check`
  works, also while a backup runs. (A1)
- Without confirmation that the old host is off, nothing starts. (A2)
- After a restore, nightly backups are off and komposer has loaded no nftables
  rules. The old policy is there as a draft. (A3, A4)
- Without `unseal.key`, it stops before any container starts, names the path, and
  does not create it. (A5)
- The app container does not exist until `pg_restore` has finished, and
  `pg_restore` does not run during Postgres's first-start setup. (A6, A7)
- Killed after each step in turn, a rerun finishes, and rows added to a restored
  database in between are kept. (A8)
- An export two days older than the backup is marked. A stack deleted before the
  backup does not come back. (A9, A12)
- Archives with `../x`, `/etc/x`, a symlink or a device are refused. (A10)
- No key appears in `ps`, in `restore.json` or in the database. (A11)
- `-snapshot` restores the chosen backup, not the latest. (A13)
- One failing app does not stop the others, and the exit code is 1.

## Rollout

1. Release the `ready` and `restore` fields, the manifest, the list of files not
   included, and `restore -check`. Run the check on the live host.
2. Add `ready` and `restore` to each stack that has a `backup`.
3. Release `restore`, and rehearse it on a throwaway VM **with outgoing traffic
   blocked except to the registries and the bucket**. Restored apps hold real
   credentials, and would otherwise send real mail and call real services.
4. Rewrite `docs/restore.md` around the command. Rehearse again every few months.
