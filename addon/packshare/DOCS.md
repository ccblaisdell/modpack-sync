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

Port 8765 is open on the LAN.
