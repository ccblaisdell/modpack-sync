"""Prism Launcher pre-launch entry point: `python fetch.py <pack_id>`.

Prism runs this (as each shared instance's pre-launch command) when Play is clicked. It
downloads the pack's files into the instance, then exits 0 so the game starts. A non-zero
exit makes Prism cancel the launch and show the message.
"""

import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from modpack_sync.__main__ import main  # noqa: E402

if __name__ == "__main__":
    if len(sys.argv) != 2:
        print("usage: fetch.py <pack_id>", file=sys.stderr)
        sys.exit(2)
    sys.exit(main(["fetch", sys.argv[1]]))
