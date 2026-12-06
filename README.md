# modpack-sync

Modpack-sync shares Minecraft modpacks between the home PCs in your family. If someone builds a
modpack in the Modrinth App or CurseForge App on one PC, it shows up in Prism Launcher on every
other PC, ready to play, with the same name. A small background program on each PC watches for
new and changed packs, and Syncthing keeps a shared folder in step between the machines. Nobody
has to export or import anything. Saves (worlds) are never shared, and a pack is only updated
when the game is closed.

## Requirements

* **Python 3.11 or newer** on every PC.
  * **Windows 10/11:** download the installer from python.org. On the first screen, tick
    **"Add python.exe to PATH"** before clicking Install.
  * **macOS:** `brew install python` (if you use Homebrew), or the installer from python.org.
  * **Bazzite:** Python is already installed.
* **Syncthing** on every PC (see below).
* **Prism Launcher** on every PC, where the packs will be played.
* **Modrinth App** or **CurseForge App** on the PC where a pack is built.

### Install Syncthing

* **Windows:** install SyncTrayzor (it runs Syncthing with a tray icon), or the official
  Syncthing from syncthing.net.
* **macOS:** install the Syncthing macOS app from syncthing.net or the Mac App Store.
* **Bazzite:** `flatpak install flathub com.github.zocker_160.SyncThingy`, or
  `brew install syncthing` if you use Homebrew.

Then create one shared folder on every PC:

1. Make a folder called **ModpackSync** in your home folder (`~/ModpackSync`).
2. In Syncthing, add that folder and share it with every other PC.
3. Set the sharing to **Send & Receive** on every PC.

### Install Prism Launcher

Get it from prismlauncher.org, or on Bazzite from Flathub (`org.prismlauncher.PrismLauncher`).

## Setting up a PC

Open a terminal (Terminal on Mac, PowerShell on Windows, a terminal on Bazzite) and run these
commands. On Windows, use `python` in place of `python3`.

Run them **signed in as the person who plays on that PC**. Each user account has its own
launchers, and the program runs inside the account that installed it. A Windows PC with a
separate kids' account needs this done in that account, not the admin account.

```sh
git clone https://github.com/ccblaisdell/modpack-sync
cd modpack-sync
python3 -m modpack_sync init-config     # writes a settings file you can edit
python3 -m modpack_sync status          # shows what it found on this PC
python3 -m modpack_sync install-service # starts it automatically at login
```

`status` should show the Modrinth or CurseForge folder (if this PC has one), the Prism folder,
and any packs that have arrived through Syncthing. If a launcher is missing, install it and run
`status` again.

To check it works straight away without installing the auto-start, run
`python3 -m modpack_sync once`. To remove the auto-start later, run
`python3 -m modpack_sync uninstall-service`.

### Windows: one-step setup

`scripts/setup-windows.ps1` does all of the above on a Windows PC, for any account, including
a standard (non-admin) kid's account. Run it from an **administrator** PowerShell:

```powershell
powershell -ExecutionPolicy Bypass -File setup-windows.ps1 -User <account> -HostLabel <pc-name>
```

It installs Python, Prism Launcher and Syncthing for all users, downloads this repo into the
account's `AppData\Local\modpack-sync-app`, writes the config, allows modpack-sync through the
firewall (TCP 47621, for copying files between PCs), and registers two hidden logon
tasks that run as that account: Syncthing and modpack-sync. It's safe to re-run, which is also
how to update modpack-sync. It prints the PC's Syncthing device ID. You still have to add that
device and the `ModpackSync` folder (folder ID `modpacksync`) in Syncthing on the other PCs.

## How it behaves

* Only small **definitions** are shared between PCs, never mod files. A definition lists
  where to download each mod, plus small config files.
* Optional: on a PC that builds packs, set `curseforge_api_key` in the settings file (or the
  `MODPACK_SYNC_CURSEFORGE_KEY` environment variable) to also find mods that Modrinth doesn't
  have, on CurseForge. The key is free from console.curseforge.com.
* A pack appears in Prism, in the **Shared packs** group, under the name it has where it
  was built. Only packs edited in the last 30 days appear (`install_max_age_days`).
* Nothing is downloaded until someone clicks **Play**. The first launch then downloads the
  pack's mods (Prism shows "Running pre-launch command"), and later launches only fetch
  what changed.
* Mods with no public download link (added by hand, or blocked by their author) are not
  synced. When someone clicks **Play**, modpack-sync copies them from another home PC on the
  network: the PC that built the pack, or any other PC that already has the file. That PC
  must be turned on and running modpack-sync. If none is available, Play stops with a message
  naming the PC, and nothing in Prism changes. `status` lists these files.
* Those copies are served only to modpack-sync on your own PCs. Each request needs a secret
  token that lives in the shared ModpackSync folder, and the files come only over your home
  network or Tailscale. The token and the files are never stored in the shared folder.
  Each PC listens on TCP port **47621** (`peer_port` in the settings file) for this. The
  Windows setup script allows it through the firewall. On macOS or Linux, if the firewall
  asks whether to allow incoming connections for Python, click **Allow**. Or allow TCP
  47621 yourself.
* Packs built on this PC are not also added to Prism on this PC, since they are already in the
  launcher they were built in. Set `install_own_packs = true` in the settings file to change that.
* Deleting a pack does not delete it on other PCs.
* Worlds, screenshots, options and anything else you added by hand in a pack are never touched.

## FAQ

**When does a pack get shared? If someone is building or playing a new pack, when does it
show up on the other PCs?**
About 1–2 minutes after they stop changing it, but never while it's being played. The
service on the PC that built the pack checks every 60 seconds and skips a pack while the
game is running from it, or while any of its files changed in the last 30 seconds. On the
next check after that, it publishes a new definition if the pack's content changed (mods,
configs, Minecraft version, loader). Syncthing copies that small file to the other PCs in
seconds, and each one adds or refreshes the Prism placeholder within its own 60-second check.
So a pack built for 20 minutes appears elsewhere about 1–2 minutes after the last edit. A
pack played for an hour shares nothing during play, and any changes go out 30–90 seconds after
quitting. Other PCs get the update the next time they click Play. If a new placeholder doesn't
appear in an already-open Prism, restart Prism.

**How often do packs sync?**
Each PC checks every 60 seconds (`poll_seconds`). End to end, a change reaches the other PCs
in about 1–2 minutes (see above). Downloading a pack's mods only happens when someone clicks
Play.

**Does it sync the mods themselves?**
No. Only small definitions are shared, a few KB to a few hundred KB per pack. A definition
lists the Minecraft version and loader, where to download each mod, and small config files.
Mods are downloaded from Modrinth or CurseForge on the PC where someone clicks Play.

**If a pack is built on one PC, do we end up with a copy "from" every PC?**
No. Each PC gets exactly one placeholder, named after the PC it was built on ("A · colby").
Packs are only ever shared from the Modrinth App and CurseForge App, never from Prism, so a
placeholder is never re-shared. A second copy only appears if someone imports the pack into
the Modrinth or CurseForge app on another PC. That's then a separate pack ("A · rory"), since
the two copies can change independently.

**What about mods that have no public download link (added by hand, or blocked by their
author)?**
modpack-sync tries three things in order:
1. Look the jar up on Modrinth by its hash.
2. Look it up on CurseForge by its fingerprint. This needs `curseforge_api_key` in the
   config on the PC where the pack is built.
3. Copy it at Play time straight from the PC that built the pack, or from any PC that already
   has it, over the home network.

If no PC that has the file is on, Prism cancels the launch with a message naming the PC to
turn on. Mod files are never put in the shared folder.

**Why Prism Launcher, and not the Modrinth or CurseForge app on every PC?**
Prism is the only one of the three whose instances are plain, documented files and that can
run a command before launch. That's what makes packs appear automatically as tiny
placeholders and download only when played. The Modrinth App keeps its instances in a
private database that would have to be written to directly. The CurseForge App's format is
undocumented and has no pre-launch hook. Either would mean risking those apps' data, or
downloading every pack up front.

## Troubleshooting

The log file records each check and anything that went wrong. Look there first.

* **macOS:** `~/Library/Application Support/modpack-sync/modpack-sync.log`
* **Windows:** `%LOCALAPPDATA%\modpack-sync\modpack-sync.log` (paste that into the File Explorer
  address bar)
* **Bazzite:** `~/.local/share/modpack-sync/modpack-sync.log`

Common problems:

* **A pack doesn't appear:** check that Syncthing shows the ModpackSync folder as "Up to date" on
  every PC, and that the pack was built on another PC. Then run `status`.
* **A pack is missing a file or its download failed:** modpack-sync tries again on its next check.
  Nothing is changed in Prism until all files have downloaded.
* **Play says a file is only on another PC:** turn that PC on, make sure modpack-sync is running
  there, and click Play again. Syncthing must be up to date on both PCs too.
* **Nothing happens at all:** run `python3 -m modpack_sync status`. If it says the sync folder is
  missing, check Syncthing.

## How it works

The design, the shared folder layout and the publish/install rules are in
[DESIGN.md](DESIGN.md).
