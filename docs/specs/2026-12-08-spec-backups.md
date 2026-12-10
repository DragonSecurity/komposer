# Feature spec: backups

Each night komposer exports every stack's data to `/backups`, then uploads it,
encrypted, to S3 with restic.

## Abuse and failure cases
| | Case | Defence |
|---|---|---|
| A1 | A copied live database is corrupt | Only exports and files containers cannot write are taken; what is left out is listed on the page |
| A2 | A failed export destroys the last good one | Written beside it, renamed only on success; empty output is a failure |
| A3 | Old backups pruned though the new one never arrived | Pruning runs only after a successful upload; at least 1 daily copy is always kept |
| A4 | A container plants a symlink or FIFO in its folder | Read through os.Root, regular files only |
| A5 | An export's name escapes the folder | Plain file names only |
| A6 | An export fills the disk | Stops when less than 1 GiB is free |
| A7 | Secrets leak | Settings 0600 and never returned by the API; passed to docker by name, not as arguments; exports 0600 in 0700 folders |
| A8 | A mistyped path quietly starts an empty history | Only "Create repository" runs `restic init` |
| A9 | A stolen OpenBao backup login | Snapshot-only, and bound to 127.0.0.1 in the container |
| A10 | A hacked host wipes the backups | Bucket versioning, and a key that cannot delete versions (README) |

## Out of scope
- Alerts. `overdue` in `GET /api/backups` is there for them.
- Automatic restore tests.
- OpenBao's `unseal.key`: with it, the backup could decrypt its own vault.
