#!/usr/bin/env python3
"""bothy-settings-init - record s14.2 steps 1-2, run once per `up` and then exit.

The ONLY container that mounts the key directory read-write. It creates the
master key and the database when neither exists, validates them when both do,
and refuses - exits non-zero, so the service never starts - when the database
exists and the key does not: generating a new key there would orphan every
secret already stored (store.bootstrap, KeyMissingError).

Prints the key's path and key_id, never its value. Back the key file up
separately from your backups: a backup of the database without it is
ciphertext nobody can open (record s10).
"""

from __future__ import annotations

import os
import sys

from bothy_settings import bootstrap
from bothy_settings.errors import SettingsError, StoreBusyError


def main() -> int:
    state = os.environ.get("SETTINGS_STATE_DIR", "/state")
    key = os.environ.get("SETTINGS_KEY_FILE", "/key/master.key")
    try:
        r = bootstrap(state, key)
    except StoreBusyError:
        # The running bothy-settings holds the state-dir lock, so the key and the
        # database are both present and were valid when it opened them: there is
        # nothing to create. Every `up` after the first lands here - compose
        # re-runs this one-shot while the service is still up - and failing would
        # stop `just up-apps` half way. (KeyMissingError is raised BEFORE the lock
        # is tried, so a missing key still refuses below.)
        print("bothy-settings-init: the service has the store open; nothing to do")
        return 0
    except SettingsError as e:
        print(f"bothy-settings-init: refused: {type(e).__name__}: {e}", file=sys.stderr)
        return 1
    if r.key_created:
        print(f"bothy-settings-init: NEW master key {r.key_id} written. Back up the host "
              f"file behind {r.key_path} separately from your backups.")
    print(f"bothy-settings-init: store {'created' if r.store_created else 'ok'}, key {r.key_id}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
