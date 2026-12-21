# Feature spec: secrets from OpenBao

Status: proposed. Covers komposer and the endpoint it needs in
[propolis](https://github.com/GlueOps/propolis).

## Requirement

A value in a stack's `.env` can name a secret in OpenBao instead of holding it.
komposer reads the secret when it deploys the stack and gives it to
`docker compose`, without writing it to disk. OpenBao, not komposer, decides
what each stack can read.

```dotenv
POSTGRES_USER=blog
POSTGRES_PASSWORD={vault:POSTGRES_PASSWORD}
SMTP_PASSWORD={vault:_shared/smtp#password}
DATABASE_URL=postgres://blog:${POSTGRES_PASSWORD}@db/blog
```

| Reference | KV v2 secret, for stack `blog` on host `edge1` | Key |
|---|---|---|
| `{vault:KEY}` | `secret/komposer/edge1/blog/config` | `KEY` |
| `{vault:smtp#KEY}` | `secret/komposer/edge1/blog/smtp` | `KEY` |
| `{vault:_shared/smtp#KEY}` | `secret/komposer/edge1/_shared/smtp` | `KEY` |

A reference is the whole value. To build a longer one, refer to another
variable, as `DATABASE_URL` does.

## Abuse and failure cases

- **A1** blog's `.env` refers to another stack's secret. → R1, R2, R12
- **A2** Host `a` reaches host `a-b`'s secrets because the names share a prefix. → R11
- **A3** A stolen host credential is used to read every host's secrets, or to
  create policies. → R12, R13, R15
- **A4** OpenBao is down or a key is missing, and compose deploys an empty
  password. → R3
- **A5** A service with `env_file: .env` gets the text `{vault:…}` as its
  password, because compose reads that file itself. → R4
- **A6** A secret ends up in an operation's output, which is stored in
  `komposer.db` and backed up every night. → R5
- **A7** Someone points the OpenBao address at their own server to collect the
  saved `secret_id`. → R8, R9
- **A8** A reference named `PATH` or `DOCKER_HOST` changes how komposer runs
  docker. → R6
- **A9** OpenBao, or an identity provider used to log in to it, needs OpenBao
  to deploy, so a fault locks the operator out. → R7
- **A10** With OpenBao down, stacks cannot be stopped. → R10
- **A11** A GitHub organization named `komposer` gets a policy over
  `secret/komposer/*`. → R16

## Requirements: komposer

- **R1** A path may only be `<name>` or `_shared/<name>`. Each name matches the
  stack name pattern, so it cannot hold `..`, an extra `/` or another stack's
  path. The host and stack parts come from komposer, never from `.env`.
- **R2** For each stack, komposer logs in with the host's AppRole, creates a
  child token with the single policy `komposer_<host>_<stack>`, reads each
  secret once, then revokes the login, which also revokes the child. The child
  token's metadata names the stack, for OpenBao's audit log.
- **R3** If any reference cannot be resolved, nothing is deployed. The error
  names the variable, path and key. A missing key, an empty value and a value
  that is not a string are all errors. On a 403 the error says the stack may
  not be provisioned in propolis.
- **R4** After resolving, a `{vault:` left anywhere in compose's normalized
  output is an error naming the service and variable. It covers `env_file: .env`
  (fix: list the variables under `environment:`) and references used inside a
  longer value (fix: refer to another variable).
- **R5** Resolved values are replaced with `***` in operation output, errors and
  warnings, before they are stored or returned. They are never written to the
  generated override, the database or the log. The output lists variable names
  and paths only.
- **R6** A reference is refused for `PATH`, `HOME`, and names starting with
  `LD_`, `DOCKER_`, `COMPOSE_` or `KOMPOSER_`.
- **R7** References are refused in `root`, and in the stacks listed in the
  `providers` setting (default `openbao`, `propolis`, `keycloak`). It should
  hold OpenBao and everything needed to log in to it.
- **R8** The address must be `https`, or `http` to a loopback address.
  Certificates are always verified, against an optional CA. Redirects are not
  followed. Requests time out after 10 seconds, and responses are capped at 1 MiB.
- **R9** Settings are in `data/openbao.json` (0600). The API never returns
  `secretId`, and changing the address or CA requires entering it again.
- **R10** Only these contact OpenBao, and only if `.env` has references:

  | Action | OpenBao down |
  |---|---|
  | `up`, `pull`, validate | Fails; running containers are untouched |
  | Nightly export that uses `env` | That export fails; the last good one is kept |
  | `down`, `restart`, logs, status, host reboot | Works |

  For `down` to work, the compose file must also be valid with the
  placeholders in place. Validate checks this, so a reference cannot be used
  for a port number, for example.

## Requirements: propolis

- **R11** Policies are named `komposer_<host>_<stack>`. Hosts and stacks match
  `^[a-z0-9][a-z0-9-]{0,62}$`. Neither can contain `_`, so no host's prefix
  matches another's, and no name collides with the `ro-<org>-<repo>` policies.
- **R12** A stack's policy grants only `read`, on
  `secret/data/komposer/<host>/<stack>/*` and on each shared secret named in the
  request. It never grants all of `_shared`.
- **R13** `ALLOWED_KOMPOSER_HOSTS` lists the hosts, separated by commas. Empty,
  the default, turns the endpoint off. `propolis policy` adds only
  `sys/policies/acl/komposer_<host>_*` for each host. The API gets no access to
  the hosts' AppRoles or token roles.
- **R14** The endpoint uses the existing API key. `POST` replaces the whole
  policy, so leaving out `shared` removes those grants. `DELETE` removes the
  policy, not the secrets.

  ```
  POST   /v1/komposer/stacks   {"host":"edge1","stack":"blog","shared":["smtp"]}
  DELETE /v1/komposer/stacks   {"host":"edge1","stack":"blog"}
  ```

  | Status | When |
  |---|---|
  | 200 | Returns `status`, `policy` and `secret_path` |
  | 400 | A name is invalid, the stack is `root`, or the host is not allowed |
  | 401 | The API key is wrong |
  | 500 | OpenBao refused; details are in the log |

- **R15** `propolis komposer-host <host>` prints the one-time setup below. An
  OpenBao admin runs it.
- **R16** `komposer`, in any casing, is refused in `ALLOWED_GITHUB_ORG`.

### Setup for one host

```sh
bao policy write komposer_edge1 - <<'EOF'
path "auth/token/create/komposer_edge1" { capabilities = ["update"] }
path "auth/token/revoke-self"           { capabilities = ["update"] }
EOF

bao write auth/token/roles/komposer_edge1 \
    allowed_policies_glob='komposer_edge1_*' \
    orphan=false renewable=false \
    token_no_default_policy=true token_explicit_max_ttl=2m

bao write auth/approle/role/komposer_edge1 \
    token_policies=komposer_edge1 token_no_default_policy=true \
    token_ttl=5m token_max_ttl=5m
```

The operator then creates a `secret_id` and enters it in komposer.

## Data and trust

| Who | Holds | Can |
|---|---|---|
| propolis | Provisioner AppRole | Write stack policies. Admin-equivalent, as today |
| komposer | One AppRole per host | Create 2-minute tokens for that host's stacks |
| Stack | Its resolved values | Nothing in OpenBao |

komposer does not call propolis or hold its API key. Creating a stack in
komposer therefore grants nothing until an operator provisions it.

Settings: `address`, `caCert`, `host`, `roleId`, `secretId`, `providers`. They
are set on a new OpenBao page or through the API, with a "Test connection"
button. They are not in the backup, so they are entered again after a restore.

**Finding references.** komposer takes the variables from
`docker compose config --environment`, so compose stays the only `.env` parser.
Resolved values go into the compose command's environment, which compose ranks
above `.env`. Exports take them from the same map, not from compose's
line-based output, which would cut a multi-line value short.

### When komposer also runs OpenBao

If OpenBao is a stack on the host it serves, **whoever has the komposer token
can get everything in it**: they can start a root container and read its unseal
key. The policies then only stop mistakes between stacks. They are a boundary
between hosts when OpenBao runs elsewhere. Moving it changes only `address` and
`caCert`.

### Operator login

komposer uses its AppRole, so deploys do not depend on how operators log in. If
they log in through an identity provider, they need a tested way in without it,
such as a root token generated with the recovery keys, kept off the host.

## Out of scope

- Protecting secrets from the komposer token holder or from root on the host.
- Hiding values from `docker inspect`: they are ordinary container variables.
- Applying a changed secret automatically. It takes effect on the next `up`.
- Writing secrets to OpenBao from komposer, and dynamic secrets.
- References in compose files, or in files a stack mounts. A container that
  mounts `.env` sees the placeholders.
- Finding secrets after a transformation, such as base64, in command output (R5).

## Acceptance tests

Integration tests run against OpenBao 2.7.3 in Docker, as `test/api.sh` in
propolis already does.

**propolis**
- Provisioned for `a/blog`, a token reads its own secret, and gets 403 for
  `a/grafana`, `a-b/blog` and an ungranted `_shared/smtp`. (A1, A2)
- With `shared: ["smtp"]` it reads that secret and no other shared one.
  Provisioning again without it removes the access. (A1)
- The host login cannot create a token with `root`, `default`, its own policy or
  `komposer_a-b_blog`, and cannot read a secret directly. (A2, A3)
- An unlisted host, `root`, `a_b`, `..` and upper case get 400. (A2)
- The API's own token cannot read or change a host's AppRole or token role. (A3)
- `ALLOWED_GITHUB_ORG=Komposer` stops propolis from starting. (A11)

**komposer**
- `up` deploys the resolved value, including one with `$`, quotes and newlines,
  and one used through `DATABASE_URL`. `.env` is unchanged.
- A stopped OpenBao, a 403, a missing key and an empty value each fail `up`,
  and the running containers stay as they were. (A4)
- `env_file: .env` and `x-{vault:KEY}` are refused, naming the variable. (A5)
- A deploy that makes compose print the secret stores `***`. The secret is in no
  file under `data/`, including `komposer.db`. (A6)
- Changing the address without the `secret_id` is refused, and a redirect is not
  followed. (A7)
- `PATH={vault:X}` is refused, as is any reference in `root`, `openbao`,
  `propolis` or `keycloak`. (A8, A9)
- `{vault:../grafana/config#K}` and `{vault:_shared/a/b#K}` are refused without
  contacting OpenBao. (A1)
- With OpenBao stopped, `down` and `restart` work. (A10)
- An export whose `env` names a reference gets the real value.

## Rollout

1. Check the emergency login described under "Operator login".
2. Release propolis. Set `ALLOWED_KOMPOSER_HOSTS`, apply `propolis policy`
   again, and run the host setup.
3. Release komposer. Nothing changes for a stack without references.
4. Move one low-risk stack: provision it, `bao kv put` its values, replace them
   in `.env`, validate, then `up`.
5. **Rotate each secret you move.** The old value is still in earlier backups of
   that stack's folder.
6. Update `docs/restore.md`: bring up OpenBao and restore its snapshot, enter the
   OpenBao settings, then bring up the stacks that use references.
