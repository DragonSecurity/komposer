# Feature spec: host firewall (nftables), compose warnings, Traefik collisions

## Requirement

The operator manages the host's inbound firewall from komposer. They edit a
small policy: a default inbound action (accept or drop) and an ordered list of
rules (protocol, port or range, optional source networks, accept or drop).
Each rule applies to host services **and** to container ports published by
Docker, since that is where the reverse proxy and most services actually
listen. Edits are drafts. **Preview** shows the exact nftables ruleset and any
lockout risk. **Apply** loads it atomically as a *trial*: unless the operator
confirms it within a time window (60 s by default), komposer puts the previous
rules back. Confirmed rules are re-applied whenever komposer starts, so they
survive a reboot.

Two smaller changes ship alongside:

- Validate (and `up`) report `docker compose` warnings, such as unset
  variables, instead of discarding them.
- Validate and `up` refuse a stack whose Traefik router, service or middleware
  names are already used by a different running service. Traefik drops
  *both* routers when names collide, which would take down the other stack
  too.

## Abuse cases

- **A1** Injection. An attacker who reaches the API (or an operator pasting a
  crafted rule) puts nft syntax in a rule field, e.g. the description
  `x" ; flush ruleset ; "`, to run arbitrary firewall commands as root.
  Closed by R1 and R2.
- **A2** Lockout. A rule set (a typo, or someone holding a stolen token) drops
  SSH or komposer's own port, cutting the operator off from the host.
  Closed by R3 and R4.
- **A3** Crash mid-trial. komposer dies or the host reboots during the confirm
  window, so the revert never runs and unconfirmed rules stay live. Closed by
  R5.
- **A4** False sense of safety. The operator drops 5432, but Postgres is
  published by Docker, whose DNAT traffic never reaches the host's input chain.
  The port stays open to the internet. Closed by R6.
- **A5** Collateral damage. komposer runs `flush ruleset` or edits Docker's own
  tables, so every container loses networking, or the distro firewall is wiped.
  Closed by R7.
- **A6** Half-applied rules. A failure midway leaves a partial ruleset. Closed
  by R8.
- **A7** Racing applies. Two applies overlap, so the second one's "previous"
  state is the first one's unconfirmed trial. Closed by R9.
- **A8** No accountability. Rules change and no one can say what, when, or
  from where. Closed by R10.
- **A9** Resource abuse. Thousands of rules or sources make nft slow to load,
  or the API slow to respond. Closed by R11.
- **A10** Unauthorized change. Covered by the existing bearer token on every
  `/api/` route; there are no cookies, so CSRF does not apply. Roles are out of
  scope.
- **A11** Router hijack. A new stack declares a Traefik router named like an
  existing one to capture or break another stack's traffic. Closed by R12.

## Requirements (including defenses)

- **R1** Rules are typed data, never text. Protocol and action are enums. Ports
  are integers from 1 to 65535 with from ≤ to. Each source is parsed with
  `netip.ParsePrefix`/`ParseAddr`, and the *parsed* value is what gets
  rendered. Descriptions match `^[A-Za-z0-9 _.,:/()+-]{0,64}$` and are only
  rendered inside a quoted nft `comment`. (closes A1)
- **R2** The ruleset reaches nft on stdin (`nft -f -`) through `exec`, never a
  shell. (closes A1)
- **R3** Preview and Apply evaluate the rules in order for the SSH port (setting,
  default 22) and for komposer's listen port when it is not on loopback. If
  the first rule that matches from *any* source drops it, or the default policy
  drops it, Apply is refused unless the request sets `force`. When the port is
  only allowed for specific sources, that is a warning. (closes A2)
- **R4** Apply is a trial. The previous rules come back automatically unless
  `POST /api/firewall/confirm` arrives before the deadline. The confirm is a
  separate request made after the new rules are live, so it shows the API is
  still reachable. (closes A2)
- **R5** A pending trial is stored in the database before nft runs. On
  startup, any trial still pending is marked rolled back, and the last
  confirmed rules are re-applied (or komposer's table is removed if there are
  none). (closes A3)
- **R6** With `filterPublished` on (the default), a forward-hook chain applies
  the same rules to new connections that Docker DNATs, matched by
  `ct original proto-dst` (the port as published on the host). The default
  policy drops published ports that no rule allows. Traffic that starts on a
  container bridge is exempt, so containers can still reach each other's
  published ports. (closes A4)
- **R7** komposer only ever touches `table inet komposer`. A script declares,
  deletes and redefines that table in one transaction, and never contains
  `flush ruleset` or any other table name. A drop in komposer's base chains is
  final in nftables, so it does not need to edit anyone else's tables.
  (closes A5)
- **R8** Every script is checked with `nft -c` first, then applied with
  `nft -f`, which is atomic: all or nothing. (closes A6)
- **R9** Only one trial can be pending; a second Apply gets 409. (closes A7)
- **R10** Every apply, confirm and rollback is recorded with the full ruleset,
  the previous ruleset, the client address, timestamps and the outcome.
  (closes A8)
- **R11** At most 256 rules and 64 sources per rule; anything larger is
  rejected with 422. (closes A9)
- **R12** Validate and `up` collect the `traefik.(http|tcp|udp).(routers|services|middlewares).<name>`
  names this stack declares on Traefik-enabled services. A name that a
  different owner (`project/service`) already uses on a running container
  makes the stack invalid. An identical `rule` string is only a warning.
  (closes A11)

## Data and trust

- The draft policy is one JSON row (`firewall_configs`). Applies go in
  `firewall_applies` (the audit log and pending state).
- komposer needs `CAP_NET_ADMIN` in the host network namespace: run it as
  root, or set `-nft "sudo -n nft"` with a sudoers line for nft only. Either
  way, this is root-equivalent over the firewall. The API token is already
  root-equivalent (it runs docker), so this adds no new trust level.
- The trust boundary is the HTTP API. Everything past the token check is
  trusted operator intent, but still typed and validated (R1), because the
  token holder could be an attacker.

## Out of scope

- **Egress (outbound) filtering and filtering between containers.** These
  rules govern inbound traffic to the host and to published ports only.
  Traffic between stacks on the shared network is not filtered here; that
  isolation comes from `x-komposer.expose`.
- **NAT, port forwarding, rate limiting, fail2ban-style banning.**
- **Coexisting with ufw, firewalld or iptables-legacy.** komposer's drops are
  final, but its accepts cannot override another firewall's drops. The page
  lists other tables so the operator can see them; komposer does not change
  them.
- **Drift detection** (someone edits `table inet komposer` by hand). The live
  view shows what is loaded, but komposer does not compare it with what it
  applied.
- **Roles and multiple users.** A single token-holding operator.

## Acceptance tests

- Positive: render produces a script that passes `nft -c` on Linux. Apply then
  confirm leaves the rules live. Apply then timeout puts the previous rules
  back. Startup with a pending trial reverts it. Validate shows unset-variable
  warnings. A stack whose router name is unique validates.
- Negative:
  - A1: descriptions with `"`, `;`, `}`, newlines and `$` are rejected; a
    source like `1.2.3.4; flush ruleset` is rejected; a rendered script never
    contains a string the user typed outside a validated field.
  - A2: default drop with no SSH rule refuses Apply without `force`; a drop
    rule for SSH placed above the accept refuses Apply; source-only SSH warns.
  - A3: a pending row present at startup ends up `rolled_back`, and the
    previous script is applied.
  - A5: the rendered script contains no `flush ruleset` and only references
    `inet komposer`.
  - A7: a second Apply while one is pending returns `ErrBusy`.
  - A9: 257 rules, or 65 sources, are rejected.
  - A11: two owners declaring `routers.keycloak` conflict; the same owner
    twice does not.

## Build notes

Handled, each with a negative test that fails when the defense is removed
(checked by mutating each defense in turn):

- A1 `TestNormalizeRejectsInjection`, `TestRenderOnlyEmitsValidatedValues`
- A2 `TestGuard`, `TestApplyRefusesLockoutUnlessForced`
- A3 `TestRecoverRollsBackStaleTrial`; also clean shutdown rolls back
- A5 `TestRenderOnlyTouchesOwnTable`
- A7 `TestSecondApplyWhilePendingIsBusy`
- A9 `TestLimits`
- A11 `TestTraefikConflicts`, `TestTraefikSameOwnerIsNotAConflict`

Checked end to end on Linux (Docker 29.10 iptables backend, nftables 1.1.6):
the ruleset passes `nft -c`. A Docker-published port with no rule is dropped
for outside clients. A source-restricted rule admits only its source. An
unconfirmed trial rolls back at the deadline. `kill -9` mid-trial, then a
restart, restores the confirmed rules. A table deleted to simulate a reboot is
restored on start. Docker's tables and container egress are unaffected.

Deferred:

- **A3 without a supervisor.** After a hard crash, rollback happens on the
  next start, so a forced, lockout-causing trial survives until komposer is
  restarted. `komposer install` writes a unit with `Restart=always`. Follow-up: a
  detached watchdog (as `iptables-apply` does) that restores the previous
  rules even if komposer never comes back.
- **A4 for the Docker nftables backend** (`firewall-backend: nftables`,
  experimental in Docker 29). It is the same netfilter hooks, so it is
  expected to behave identically, but it has not been tested.
- **Drift detection** (out of scope; the live view shows the loaded table).
- **The client address is the TCP peer.** Behind a reverse proxy it is the
  proxy's address. X-Forwarded-For is deliberately not trusted.

Next: `secure-code-review` on `internal/firewall/`, `internal/api/firewall.go`
and `ui/src/Firewall.tsx`.
