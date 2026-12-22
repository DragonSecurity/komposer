# Feature spec: container console

Status: built.

## Requirement

On a stack's Containers tab, each running container has a **Console** button.
It opens a terminal in that container that behaves like `docker exec -it`:
colours, full-screen programs such as `top` or `psql`, and resizing all work.

- **No command:** you get `bash` if the container has it, else `sh`.
- **With a command:** komposer runs it in place of the shell, through the
  container's own `sh -c`, so the container's variables expand:

  ```sh
  psql -U "$POSTGRES_USER" "$POSTGRES_DB"
  ./app migrate
  ```

- **Containers without `sh`:** a distroless image, for example, can only run a
  command. komposer splits the command into arguments itself and runs the
  program directly.

**Closing the console stops everything started in it.** That covers typing
`exit`, the Close button, closing the tab and losing the connection.

### How it works

1. The UI asks for a ticket using its API token:
   `POST /api/stacks/{name}/console` with `{container, command, cols, rows}`.
   komposer checks that the container belongs to the stack and is running, and
   finds out which shell it has. It then returns a ticket.
2. The UI opens a WebSocket to `/api/console`. The ticket travels as a
   WebSocket subprotocol (`komposer-console`, `ticket.<hex>`).
3. komposer runs `docker exec -it` under a pseudo-terminal and relays the
   bytes.

Docker's CLI starts watching for size changes only after its first resize,
so it misses a resize made in the first ~100 ms. In testing, 3 of 21 such
timings were lost. komposer therefore signals it again 1 second and 5
seconds after each resize.

On the WebSocket:

- **Binary messages** carry the terminal's bytes, in both directions.
- **Text messages** are JSON control messages:
  - from the browser, `{"type":"resize","cols":120,"rows":40}`;
  - from komposer, `{"type":"exit","code":0}` or
    `{"type":"error","message":"…"}`.

The console gives the API token no new power. Anyone with the token can already
deploy a privileged container, which is root on the host. It does open a new
way in, so it gets its own guards and is logged like the firewall.

## Abuse and failure cases

- **A1** A page on another site opens a console through the operator's browser.
  WebSockets are not covered by CORS. → R1, R2
- **A2** A ticket leaks, through a proxy's access log, browser history or a shared
  screen, and someone uses it. → R2, R3
- **A3** A ticket or request reaches a container outside the stack it names:
  `komposer-restic`, another compose project, a raw container ID. → R4
- **A4** The command runs on the host: `x; rm -rf /` breaks out of the
  `docker exec` arguments. → R5
- **A5** Closing the tab leaves the shell, and everything started in it,
  running in the container for good. This was tested: Docker does not stop an
  exec when its client goes away. → R6
- **A6** Many consoles, forgotten tabs or a flood of unused tickets use up
  processes or memory. → R7
- **A7** A console stays open on an unattended or sleeping laptop. → R8
- **A8** After the fact, nobody can tell who opened a console, when, or what
  ran. → R9
- **A9** Passwords typed into a console end up in komposer's log. → R9
- **A10** Output from the container acts on the browser: it writes the
  clipboard (OSC 52) or plants links. → R10
- **A11** A huge paste or message ends the session or uses up memory. → R11
- **A12** komposer is upgraded while consoles are open and leaves their
  processes behind. → R12
- **A13** The container stops or is replaced, and the console shows a dead
  terminal with no explanation. → R13

## Requirements

- **R1** The WebSocket handshake is refused with 403 unless its `Origin` matches
  the `Host` it was sent to.
- **R2** `/api/console` is the only `/api` path that skips the bearer token. It
  requires a ticket instead:
  - 32 random bytes, minted by `POST /api/stacks/{name}/console`, which does
    require the token;
  - good for one connection, within 30 seconds;
  - sent in `Sec-WebSocket-Protocol`, never in the URL;
  - a missing, unknown, used or expired ticket gets 401 before the upgrade.

  The same handler answers no other path, so `/api/consolex` still needs the
  token.
- **R3** Tickets exist only in memory. A restart invalidates all of them.
- **R4** The ticket fixes the stack, the container and the command. The
  WebSocket accepts neither a container nor a command. When minting, komposer
  looks the container up in `docker compose ps` for that stack's project. It
  refuses a name that isn't there (404) and a container that isn't running
  (409).
- **R5** komposer runs docker with an argument list, never through a shell on
  the host. The command reaches a shell only inside the container, through
  `sh -c`. In a container without `sh`, komposer splits it into arguments
  without expanding anything.
- **R6** In a container with `sh`, the console starts through a wrapper:

  ```sh
  sh -c 'printf "\033]5379;%s\007" "$$"; exec "$@"' sh <command…>
  ```

  It reports its process ID, then becomes the command. Because `docker exec -t`
  makes that process a session leader, the ID is also the session ID of
  everything started in the console. komposer removes the marker from the
  output.

  When the console closes, for any reason, komposer sends `SIGHUP` to every
  process in that session in the container. Two seconds later it sends
  `SIGKILL` to any that are left. Both steps use only `sh` built-ins, reading
  `/proc`.

  Processes that leave the session on purpose (`setsid`, daemons) are beyond
  reach, as they are over SSH. In a container without `sh` this cleanup is
  impossible. The UI says so before it opens, and the command runs until it
  ends.
- **R7** Limits:
  - at most 5 consoles open at once across komposer;
  - minting a ticket beyond that gets 429, and so does a connection that
    arrives when the limit is full;
  - at most 32 unused tickets are held; when a new one is minted, the oldest
    goes.
- **R8** A console closes after 30 minutes without input. komposer pings every
  30 seconds and closes a connection that hasn't answered within 30 seconds.
- **R9** komposer logs each console's open and close: stack, container, client
  address, session, how long it lasted and why it closed. Of the command it logs
  only the first word, the program, never its arguments. Nothing typed or
  shown is logged.
- **R10** The terminal loads neither xterm's clipboard addon nor its web-links
  addon, and its link handler does nothing. xterm otherwise makes OSC 8
  hyperlinks in the output clickable, after a `confirm()`. So output can't
  write the clipboard or send the operator anywhere.
- **R11** Messages from the browser are limited to 64 KiB. The UI sends a paste
  in pieces of 16 KiB. Terminal sizes run from 1 to 1000 columns and 1 to 500
  rows. Anything outside those ranges is refused.
- **R12** On shutdown, komposer closes every console, with R6's cleanup, before
  it exits. A crash can still leave processes behind. To find them, look for
  processes with no terminal in `docker top`.
- **R13** When `docker exec` ends, because the command exited or the container
  stopped, komposer sends the exit code and closes. If the command never
  started, it sends what docker said instead. A container with no `sh` gets
  its own message, *This container has no shell*, rather than docker's.

## Data and trust

- **Nothing is stored.** Tickets and sessions live in memory.
- **Browser to komposer:** the API token, then a ticket. komposer trusts nothing
  else the browser sends, apart from terminal bytes and sizes.
- **komposer to Docker:** the `docker` CLI, as komposer's own user. On a host
  that is root.
- **Inside the container:** the console runs as the container's default user,
  in its default working folder, with `TERM=xterm-256color`.

## Out of scope

- **Choosing the user or folder** (`docker exec -u`/`-w`). Use `su`, `gosu` or
  `cd` in the command.
- **Per-person access.** Anyone with the API token can open a console, just as
  they can run Up.
- **Recording or replaying sessions.**
- **Consoles on the host itself**, or in containers that belong to no komposer
  stack.
- **Stopping commands in containers without `sh`.** That would need a helper
  container sharing the target's process namespace. It's a follow-up if
  shell-less consoles turn out to matter.
- **Processes left behind when komposer crashes** (see R12).
- **Copying files through the console.** The Files tab does that.

## Acceptance tests

Positive:

- With no command, a Debian-based container gets `bash` and an Alpine one gets
  `sh`.
- `psql -U "$POSTGRES_USER" "$POSTGRES_DB"` in a Postgres container opens psql,
  with the variables expanded.
- Resizing the window changes `stty size` in the console.
- `exit 3` shows exit code 3, and the console closes.
- The console is dropped while `top` and a background `sleep` run. Afterwards
  `docker top` shows neither.

Negative, one for each defended case:

- A handshake with a foreign `Origin` gets 403 (A1).
- A handshake with no ticket, a made-up ticket, a used ticket or an expired
  ticket gets 401 (A2).
- Minting a ticket for a container in another stack, a raw container ID, or a
  stopped container is refused (A3).
- The command `x; touch /tmp/pwned` leaves nothing on the host (A4).
- After a dropped connection, every process in the console's session is gone
  (A5).
- The sixth simultaneous ticket gets 429. Unused tickets stop at 32 (A6).
- A console with no input closes after the idle limit, which is shortened in
  the test (A7).
- The log has the program but not its arguments, and nothing typed (A8, A9).
- Output that prints an OSC 8 link, to an `https:` or a `javascript:` URL,
  does nothing when clicked. The UI imports no clipboard or link addon (A10).
- A message over 64 KiB closes that connection without affecting other
  consoles. An oversized resize is ignored (A11).
- Shutdown with a console open leaves no process in its session (A12).
- Stopping the container ends the console with an exit code. A container with
  no `sh` gets *This container has no shell* (A13).
