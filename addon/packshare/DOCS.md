# Pack Share

This add-on runs the Pack Share server inside Home Assistant. It runs in one of
two modes, set by the `replica_of` option.

- **Main server** (`replica_of` empty): stores published modpack versions here.
  Each PC that builds a pack publishes it to this server, and the other PCs pick
  up new versions from it. The recommended main server is a home server that runs
  next to the Minecraft host (see the project README).
- **Replica** (`replica_of` set): a read-only backup of the main server. It
  mirrors the main server every 5 minutes, and refuses every write with a 503.
  PCs fall back to it when the main server is down: they can still read and
  download packs, but cannot publish.

## Options

- **publish_token**: the secret that PCs send to publish or upload. Leave it
  empty to have one generated on first start. If you set it, the value is
  written to `/share/packshare/publish-token`.
- **notify_target**: optional Home Assistant notify service to message on each
  publish, without the `notify.` prefix. Empty by default, because the PCs show
  their own notifications. A `packshare_published` event is always fired. Both
  only work while the server runs in this add-on, so they do nothing on a home
  server.
- **replica_of**: optional URL of the main Pack Share server, for example
  `http://SERVER_LAN_ADDRESS:8765`. When set, this add-on is a replica. Empty by
  default, which makes it a main server.

Set options in the app's **Configuration** tab. Options written through the
Supervisor API replace all of them, so include the existing values.

## Where things live

- `/share/packshare/blobs/`: every uploaded file, stored once by SHA-256.
- `/share/packshare/packs/<pack>/<n>.json`: one manifest per published version.
- `/share/packshare/unshared/<pack>-<unix time>/`: a pack that was unshared. Its
  manifests are kept here, and its blobs stay in `blobs/`. Nothing is deleted.
- `/share/packshare/publish-token`: the active publish token. Copy it to the
  publishing PCs. Do not share it.
- `/share/packshare/pcs/<pc_id>.json`: the latest inventory of each PC (its
  name, app version and instances), with `last_seen`.
- `/share/packshare/pcs/<pc_id>/mods/<instance_key>.json`: the mod list a PC last
  sent for one instance, and `index.json` beside them with each list's hash. A
  list is deleted when its instance leaves the PC's inventory.
- `/share/packshare/requests/<id>.json`: publish requests. Kept 7 days.

## API

- `GET /api/packs`: list packs and their latest version.
- `GET /api/packs/{id}/versions/latest` and `/versions/{n}`: manifests.
- `GET /api/packs/{id}/versions`: every version, newest first, without file
  lists: `{version, published_at, published_by, note, files}`.
- `GET|HEAD /api/blobs/{sha256}`: file download.
- `POST /api/blobs/{sha256}` (token): upload a file.
- `POST /api/packs/{id}/versions` (token): publish a manifest.
- `DELETE /api/packs/{id}` (token): stop sharing a pack. Its manifests move to
  `unshared/`, and it disappears from `/api/packs`. Fires a `packshare_unshared`
  event. Publishing to the same ID later starts the pack again at version 1.
- `GET /api/replica`: on a backup, `{primary, last_sync, last_error, packs}`.
  Answers 404 on the main server.
- `GET /api/unshared`: packs unshared in the last 30 days, as
  `{pack_id, name, launcher, unshared_at}`. PCs use it to tell their copy why a
  pack vanished.
- `PUT /api/pcs/{pc_id}` (token): a PC reports its inventory,
  `{pc_name, app_version, instances: [{launcher, name, minecraft, loader,
  loader_version, pack_id?, modified, mods_count}]}`. The server sets `last_seen`.
  The body is capped at 2 MiB and at 2000 instances. `pc_id` is 8 characters from
  `a-z` and `0-9`. Version 0.4.0 adds per-instance `installed_version`,
  `mods_hash`, `last_played`, `created`, `worlds`, `size_bytes` and `memory_mb`.
  The answer is the stored record, which also carries `mods_stored_hash`: the hash
  of the mod list the server holds for that instance, or empty.
- `PUT /api/pcs/{pc_id}/mods/{instance_key}` (token): store one instance's mod
  list, `{mods_hash, mods: [{name, version?, file, kind, disabled?}]}`. The
  `instance_key` is the first 16 hex digits of `sha256("<launcher>/<name>")`. The
  body is capped at 1 MiB, and the instance must be in the PC's latest inventory.
  A PC sends a list only when its hash changes, at most 20 per pass.
- `GET /api/pcs/{pc_id}/mods/{instance_key}`: the stored list. 404 if none.
- `GET /api/pcs`: every PC that has reported, by name, as
  `{pc_id, pc_name, last_seen, app_version, instances}`.
- `POST /api/requests` (token): ask a PC to publish one of its instances,
  `{pc_id, instance: "<launcher>/<name>", note, requested_by}`. Returns the new
  request (201), or the PC's pending or publishing request for that instance (200).
- `GET /api/requests?pc_id=X`: requests from the last 7 days, newest first. Without
  `pc_id`, every PC's requests.
- `PATCH /api/requests/{id}` (token): set `{status: "publishing"|"done"|"failed",
  message?, pack_id?, version?}`. The PC that was asked uses this to report progress.

Port 8765 is open on the LAN.
