# Restoring from a backup

You need four things that must not exist only on the lost host: the
repository address, the storage keys, the encryption password, and OpenBao's
`unseal.key`. This procedure was rehearsed by wiping a host and restoring
Postgres 18 and OpenBao 2.7.3 (static seal).

## 0. Check the backup first

Do this on the live host now and then, and on a new host before you start:

```sh
sudo komposer restore -check
```

On a new host it asks for the repository, keys and password. It lists the
files from the host the stacks need, such as `unseal.key`. Put any it reports
as missing back before you go on.

## 1. Fetch the backup

```sh
sudo -i; umask 077; mkdir /restore
export RESTIC_REPOSITORY=s3:https://s3.us-east-1.amazonaws.com/my-bucket/komposer
read -rsp 'Encryption password: ' RESTIC_PASSWORD; echo
read -rp  'Access key ID: ' AWS_ACCESS_KEY_ID
read -rsp 'Secret access key: ' AWS_SECRET_ACCESS_KEY; echo
export RESTIC_PASSWORD AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY
restic() { docker run --rm -v /restore:/restore -e RESTIC_REPOSITORY -e RESTIC_PASSWORD \
  -e AWS_ACCESS_KEY_ID -e AWS_SECRET_ACCESS_KEY restic/restic:0.20.0 "$@"; }

restic snapshots                          # pick one, or use "latest"
restic restore latest --target /restore
```

Reading from a replica bucket instead? Add `--no-lock` to both commands.

A file's date shows when it was last exported successfully: check it with
`ls -lR /restore`.

## 2. One app, on a working host

Postgres. This replaces the database's current contents. Stop the app first:

```sh
docker stop komposer-keycloak-web-1
docker exec -i komposer-keycloak-postgres-1 sh -c \
  'pg_restore -U "$POSTGRES_USER" -d "$POSTGRES_DB" --clean --if-exists --no-owner' \
  < /restore/backups/stacks/keycloak/postgres.dump
docker start komposer-keycloak-web-1
```

OpenBao, with an admin token. This replaces everything in it:

```sh
docker cp /restore/backups/stacks/openbao/raft.snap openbao:/tmp/raft.snap
docker exec -u 0 openbao chmod 644 /tmp/raft.snap
docker exec -it openbao sh      # then: export BAO_ADDR=http://127.0.0.1:8200 BAO_TOKEN=...
bao operator raft snapshot restore -force /tmp/raft.snap && rm /tmp/raft.snap
```

## 3. A whole new host

Put `unseal.key` back at its original path, owner and mode first. Then:

```sh
D=/opt/komposer/data     # the -data you install with
mkdir -p $D/stacks && cp /restore/backups/komposer/komposer.db $D/
for d in /restore/backups/stacks/*; do
  n=$(basename "$d"); mkdir -m 750 "$D/stacks/$n"; tar xpf "$d/files.tar" -C "$D/stacks/$n"
done
./komposer install -listen 172.17.0.1:8080 -data $D
```

komposer makes a new API token, and any confirmed firewall rules are applied
again. Bring the stacks up, root first, then restore each app as in step 2.
A new OpenBao needs `bao operator init` first; use the token it prints for the
restore. After that the old tokens and recovery keys apply again, and the new
ones are void.

Finally, fill in the Backups page again: its secrets are not in the backup.
Delete `/restore`.
