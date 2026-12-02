# bothy-settings

The settings and secrets store, as a **library** - the first slice of #317. The
design is the decision record, [docs/plans/settings-store.md](../../docs/plans/settings-store.md);
this file only says what is here and how to run it.

Since 2026-12-02 it also runs as a **service** (`server.py`, `compose.yml`,
SECURITY.md rule 9): the s5 HTTP routes behind the edge, plus a one-shot
`init.py` that creates the key and the database. The same process serves a
read-only unix socket for HOST processes (`sockserve.py`, record s9.3), read with
`hostclient.py` (stdlib only, so it runs on the host's system python3):

    import hostclient
    hostclient.get_value("bothy", "SOME_KEY")    # one non-secret value
    hostclient.list_values("bothy")              # {key: value}, set non-secrets only

Every failure is a `hostclient.SettingsClientError` (ServiceNotRunning,
PermissionRefused, NotRegistered, NotSet, SecretField, Timeout, ProtocolError);
a caller that guards something treats any of them as "unknown" and refuses.
Nothing is registered in it yet,
so it holds nothing and every write is refused; the first keys are the lock
policy (UX overhaul item 3b).

It also keeps **per-person UI state** (schema version 2, table `user_state`): one
small JSON document per (person, namespace), today only the portal inbox's read
and dismissed marks (`GET`/`PUT /settings/inbox`). That is not a setting: it is
outside the `fields` registry and the audit chain, keyed only by oauth2-proxy's
identity header, capped (32 KiB a document, 8 per person, 100 people), in the
backup but not in the export bundle. `Store.get_user_state` / `put_user_state`;
SECURITY.md rule 9 says why.

## What it is

SQLite (WAL, `synchronous=FULL`, STRICT tables, forward-only migrations) holding
settings in the clear and secrets as AES-256-GCM envelopes: a random data key per
secret, wrapped by a master key read from a file **outside** the state directory.
Associated data binds each ciphertext to its store, module and key. Secrets are
write-only; the one internal decrypt path is `Store.reveal_for_projection`, which
the #318 renderer will call. Every change is an HMAC-chained audit row and one
JSON log line, written after the commit.

Public API: `bothy_settings.Store` (`open`, `put_secret`, `put_value`,
`generate_secret`, `get_meta`, `list_meta`, `delete`, `rotate_kek`,
`rotate_deks`, `backup`, `verify_audit`, `verify_encrypted_at_rest`, ...),
`bootstrap`, `restore`, and `export.age_encrypt`.

## Refuses, by name

No key, wrong key, key file not 0600 or not ours, tampered ciphertext, tampered
wrapped key, a truncated or corrupt database, a database from a newer version,
a state directory on a network or Windows-drive mount, SQLite older than 3.37.

## Run the checks

    just settings-check          # builds .venv with uv on first run

Each test makes its own temp directory and **generated** key. Nothing reads
`~/stacks/.env` or any real credential.

## Deferred (documented in the code as `TODO(#317 follow-up)`)

The decrypt half of the age bundle, `age -p` passphrase mode, installing `age`
checksum-pinned on the host, and `--with-audit`.

## Not yet implemented vs docs/plans/settings-store.md

This slice is the library only. Nothing below is hidden by a green run; each item is
either out of this slice's scope or a recorded deviation, and none is implemented here.

- **HTTP and a read-only socket: yes; socket writes, CLI and renderer: not yet**
  (record s9, s9.3, s14). The s5 routes exist and `if_version` is a 409 over HTTP
  (`checks/test_server.py`). The s9.3 socket reads non-secret values only
  (`checks/test_socket.py`); writes over it come with #322. There is no `bothy config`
  command and no projection.
- **Record s9.3, the socket, differs in three ways.** (1) No group allowlist: the
  socket is 0660 but `run/` is 0700 and `SO_PEERCRED` admits the service's own uid
  only, because compose runs it as `${PUID}`, not as a separate `bothy` user. (2) A
  socket READ writes a log line, not an audit row (the record says every use writes a
  row; reads were judged not worth a database write each, and the audit actions have
  no read verb). A refused peer is logged too. (3) bothy-files, same uid, can reach
  the socket through its read-only home mount, as it can already reach the key and
  the database (SECURITY.md rule 9): those paths must be masked in its mounts before
  socket writes land.
- **The key lives in `bothy/key/master.key`**, not the record's `bothy/master.key`:
  its own directory, so the init container's one read-write mount holds nothing else.
- **Record s16.7, no route returns a secret**: there are no routes. The library-level
  half (no value in logs, errors, audit rows or files) is `checks/test_leaks.py`;
  the `helm get values` / `docker inspect` half waits for #318.
- **Record s16.11 and s16.12** (compose config equals main's; the service image is
  non-root, read-only root FS): no image and no compose change exist yet.
- **Record s16.2**: the "100k nonces, no repeat" test was replaced by a test of the
  guard itself (a repeated nonce from a patched source is refused). Chance collisions
  are argued in s6.3, not measured.
- **Record s11, the age bundle**: encrypt only, through an external `age` binary. The
  real-age round trip is SKIPPED when no `age` is on PATH, and the harness says so. The
  decrypt side, `age -p`, checksum-pinned installation and `--with-audit` are deferred
  (`TODO(#317 follow-up)` in `bothy_settings/export.py`).
- **Record s13.3, the audit log line**: the library emits JSON lines on logger
  `bothy.settings.audit` and installs a stdout handler when nothing is configured
  (`configure_audit_logging()` is for the entrypoint). That the container's stdout
  reaches Loki is not tested here, because there is no container.
- **Record s13.3, tamper evidence has limits the record states**: the audit chain and its
  authenticated head catch edits, middle deletions, tail deletions and an emptied table by
  anyone WITHOUT the KEK. Whoever holds the KEK can recompute both. Anchoring the head
  outside the database (a log line is the only copy) is not implemented.
- **Mutation coverage is partial.** `scripts/checks/mutants.sh` plants a regression for
  each hardening below, but not for every individual test; a row says a class of
  mistake is caught, not that every line is.
- **Not verified on this box**: behaviour on a network or Windows-drive mount beyond the
  refusal itself, and SQLite older than 3.37 (refused, never run).

## Dependency

`cryptography`, pinned with hashes in `requirements.txt`. Recompile with
`uv pip compile requirements.in --generate-hashes -o requirements.txt`.
