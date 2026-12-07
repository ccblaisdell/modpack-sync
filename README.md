# modpack-sync v2

Blank-slate rewrite. Design in progress.

- The pack builder clicks **Publish** on whichever PC they built the pack on (Modrinth App or CurseForge App).
- The published pack is stored on the always-on Home Assistant Raspberry Pi.
- Every other PC automatically updates its copy of the pack in the same app (Modrinth → Modrinth, CurseForge → CurseForge).
- Home Assistant sends a notification when a new version is published.
