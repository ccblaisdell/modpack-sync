# Pack Share

Stores published modpack versions on this Home Assistant machine. Each PC that
builds a pack publishes it here, and the other PCs pick up new versions from
this server.

## Options

- **publish_token**: the secret that PCs send to publish or upload. Leave it
  empty to have one generated on first start. If you set it, the value is
  written to `/share/packshare/publish-token`.
- **notify_target**: optional Home Assistant notify service to message on each
  publish, without the `notify.` prefix. Empty by default, because the PCs show
  their own notifications. A `packshare_published` event is always fired.

## Where things live

- `/share/packshare/blobs/`: every uploaded file, stored once by SHA-256.
- `/share/packshare/packs/<pack>/<n>.json`: one manifest per published version.
- `/share/packshare/unshared/<pack>-<unix time>/`: a pack that was unshared. Its
  manifests are kept here, and its blobs stay in `blobs/`. Nothing is deleted.
- `/share/packshare/publish-token`: the active publish token. Copy it to the
  publishing PCs. Do not share it.
- `/share/packshare/pcs/<pc_id>.json`: the latest inventory of each PC (its
  name, app version and instances), with `last_seen`.
- `/share/packshare/requests/<id>.json`: publish requests. Kept 7 days.

## API

- `GET /api/packs`: list packs and their latest version.
- `GET /api/packs/{id}/versions/latest` and `/versions/{n}`: manifests.
- `GET|HEAD /api/blobs/{sha256}`: file download.
- `POST /api/blobs/{sha256}` (token): upload a file.
- `POST /api/packs/{id}/versions` (token): publish a manifest.
- `DELETE /api/packs/{id}` (token): stop sharing a pack. Its manifests move to
  `unshared/`, and it disappears from `/api/packs`. Fires a `packshare_unshared`
  event. Publishing to the same ID later starts the pack again at version 1.
- `GET /api/unshared`: packs unshared in the last 30 days, as
  `{pack_id, name, launcher, unshared_at}`. PCs use it to tell their copy why a
  pack vanished.
- `PUT /api/pcs/{pc_id}` (token): a PC reports its inventory,
  `{pc_name, app_version, instances: [{launcher, name, minecraft, loader,
  loader_version, pack_id?, modified, mods_count}]}`. The server sets `last_seen`.
  The body is capped at 2 MiB and at 2000 instances. `pc_id` is 8 characters from
  `a-z` and `0-9`.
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
