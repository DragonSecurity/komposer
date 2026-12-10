# Feature spec: stack files

## Requirement

The operator creates, edits and deletes text files and folders in a stack's
folder from the UI or API, so a compose file can bind-mount them
(`./openbao/config:/openbao/config`). An owner (`uid:gid`) can be set, because
many images run as a non-root user and cannot write to a root-owned folder.

## Abuse cases

- **A1** A path such as `../../etc/cron.d/x` or `/etc/passwd` escapes the stack. → R1
- **A2** A compromised container plants a symlink in a folder it can write, and
  komposer (root) reads or writes the host through it. → R1, R2
- **A3** A container plants a FIFO or device; opening it hangs komposer. → R2
- **A4** A file request replaces `compose.yaml`, `.env` or the generated
  override, skipping their validation and permissions. → R3
- **A5** A database's data folder (huge, binary) is listed or opened. → R4
- **A6** A slip deletes a data folder, or "New file" replaces a file. → R5
- **A7** A setuid file is written as root. → R6

## Requirements

- **R1** Paths are relative, clean and local, and every access goes through
  `os.Root` on the stack folder, so the kernel-level lookup cannot leave it.
- **R2** Only regular files are read or replaced; opens never block. Symlinks
  are listed, and can be deleted (the link itself), but not followed as files.
- **R3** Reserved top-level names are refused and not listed.
- **R4** Listing is breadth-first and stops at 1000 entries. Content is UTF-8
  text of at most 1 MiB.
- **R5** Delete removes one file or one empty folder. Create refuses an existing path.
- **R6** Modes are limited to 0644, 0600 and 0755. An edit keeps mode and owner.
- **R7** `up` recreates a service when a **read-only** bind mount from the stack
  folder changes. Writable mounts are excluded: the app's own writes would
  otherwise recreate it on every `up`.

## Out of scope

- Protecting the host from the token holder, who can already run any container.
- Uploading binaries, recursive delete, and changing owners recursively.
- Containers that bind-mount the whole stack folder writable: they can edit
  their own compose file.
