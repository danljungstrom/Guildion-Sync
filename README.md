# Guildion Sync

Uploads what the [Guildion addon](https://github.com/danljungstrom/Guildion-Addon) records in World of Warcraft: Forever (finished raid logs, guild rosters and, from newer addon releases, professions and talents) to your guild's [Guildion](https://guildion.com) site, so nobody has to copy and paste export strings.

WoW addons cannot use the network. The game writes an addon's data to disk on `/reload`, logout or exit; this app watches that file and uploads what is new. It sits in the tray on a desktop, with a window in the addon's own look (its colours, fonts and coin), or runs without one on a server.

> Status: early. Guildion sites take uploads since December 2026; the contract is [docs/API.md](docs/API.md).

## Install

**Linux**: unpack the release archive and put `guildion-sync` somewhere on your `PATH` (`~/.local/bin`). Arch-based: the `guildion-sync-bin` AUR package (see `packaging/aur`). The tray needs a desktop with StatusNotifierItem support: KDE Plasma has it, GNOME needs the AppIndicator extension. The window needs WebKitGTK for GTK 3 (`webkit2gtk-4.1`, or the older `4.0`; most desktops have it); without it the same page opens in your browser instead. For the menu, copy `packaging/guildion-sync.desktop` to `~/.local/share/applications/` and `packaging/guildion-sync.png` to `~/.local/share/icons/hicolor/128x128/apps/`. To start it at login (tray only, no window), copy `packaging/guildion-sync-autostart.desktop` to `~/.config/autostart/`.

**Windows**: unpack the zip and run `guildion-sync.exe`. The build is not signed yet, so SmartScreen will ask once. The window uses WebView2, which is part of Windows 10 and 11. To start it at login, put a shortcut in `shell:startup`.

On Linux the window has no system title bar and rounded corners like the addon's (square when maximized or tiled, or where the desktop cannot show transparent windows): drag it by the banner, double-click the banner to maximise, **–** sends it to the tray and **×** (or Ctrl+W) closes it; the app keeps running in the tray either way. It sizes itself to show the tallest page without scrolling when the screen has room. Starting the app while it already runs (from the menu, or the exe again) opens the running one's window. `guildion-sync --open` starts it with the window showing; plain `guildion-sync` starts in the tray.

**From source**: Go 1.27 or newer, then `go build ./cmd/guildion-sync`. No C compiler needed. The Linux build uses the system C library at run time (glibc; it loads GTK and WebKitGTK from it when the window opens), so it does not run on musl systems such as Alpine.

## Link a guild

You need the addon (0.8.0 or newer) and an account on your guild's site with the right to manage raids or the roster. To send only your own characters' professions and talents, being in the guild is enough, when the site has the addon features on.

1. On the guild site open **Settings → Sync app**, press **Link a sync app** and copy the one-time code (valid ten minutes, once).
2. Click the tray icon → **Link a guild...**. The Guildion Sync window opens on the **Guilds** page. Enter the site address (`https://myguild.guildion.com`), the code and a name for this computer.

The window shows a page the app serves itself, on `127.0.0.1` under a random address that only this window knows; the server stops ten minutes after the window was closed. From then on, each time the game saves (`/reload`, logout, exit) new raid logs, roster changes, professions and talents go up by themselves, with a desktop notification per raid log.

Entries are matched to a linked guild by in-game guild name (case does not matter). If the site also names a realm, the realm must match too; a WoW: Forever site names none. A raid recorded outside a guild, or for a guild you have not linked, is listed as "not linked" and stays in the addon.

### Tray menu

| item | meaning |
|---|---|
| `<Guild>: last upload today 21:04` | all done |
| `<Guild>: 2 waiting (next try today 21:10)` | the site could not be reached or asked the app to slow down; it retries by itself |
| `<Guild>: 1 refused` | the site says your account lacks the permission; retried once a day, and at once after linking again |
| `<Guild>: 1 rejected` | the site would not take the entry (wrong guild, unreadable); details in the window |
| `<Guild>: Link again` | the site no longer accepts this computer's token; link again with a new code |
| Open Guildion Sync | the window (also: click the icon) |
| Settings... | the window's settings page |
| Pause uploads | keep watching, send nothing |
| Update available | a newer release exists (checked once a day; the app never updates itself) |

## Without a tray

```sh
guildion-sync link --site https://myguild.guildion.com --code ABCD-1234 --label homeserver
guildion-sync status        # what it found and what it would upload; sends nothing
guildion-sync --headless    # the same loop as the tray, logging to stderr
guildion-sync unlink --site https://myguild.guildion.com
```

`--code -` reads the code from standard input. A systemd user unit is in `packaging/systemd/guildion-sync.service`:

```sh
cp packaging/systemd/guildion-sync.service ~/.config/systemd/user/
systemctl --user enable --now guildion-sync
journalctl --user -u guildion-sync -f
```

Only one instance runs per settings folder. `link` and `status` can be used while it runs; a new link is picked up within 30 seconds.

## Where it looks for WoW

It searches for a `_forever_` folder (Battle.net's folder for WoW: Forever inside the World of Warcraft folder) and reads `WTF/Account/<ACCOUNT>/SavedVariables/Guildion.lua` for every account in it.

- **Linux**: Steam Proton prefixes (`~/.local/share/Steam/steamapps/compatdata/*/pfx`, Flatpak and Snap Steam, extra Steam libraries), Lutris and other prefixes under `~/Games` (up to four folders deep), `~/.wine`, Bottles, PlayOnLinux. Inside a prefix: `drive_c/Program Files (x86)/World of Warcraft`, `Program Files`, `World of Warcraft`, `Games/World of Warcraft`.
- **Windows**: the path Battle.net wrote to the registry, then `Program Files (x86)\World of Warcraft`, `Program Files\World of Warcraft`, `World of Warcraft` and `Games\World of Warcraft` on every drive.
- The automatic search does not enter network or FUSE mounts (cloud drives, NFS, sshfs) and does not follow a Wine prefix's drive links. If your game is somewhere else, add it in the window's **Game folder** page, or in `wowDirs` in the config file. Any folder inside the install works.

It only reads. It never writes into the WoW folder.

Changes are noticed through file notifications plus a check every 30 seconds, and a file is read once it has been unchanged for two seconds. A file that does not parse (the game was killed mid-write) is left alone until it changes again.

## Settings

`config.json` in the settings folder: `~/.config/guildion-sync` on Linux, `%AppData%\guildion-sync` on Windows (override with `--config-dir` or `GUILDION_SYNC_CONFIG_DIR`).

```json
{
  "wowDirs": ["/games/World of Warcraft"],
  "includeDev": false,
  "paused": false,
  "noUpdateCheck": false,
  "noNotifications": false,
  "tokenStore": "auto",
  "guilds": []
}
```

| key | meaning |
|---|---|
| `wowDirs` | extra folders to look in |
| `includeDev` | also read `GuildionDev.lua`, the addon's test build |
| `paused` | watch, but upload nothing |
| `noUpdateCheck` | never ask GitHub for the latest release |
| `noNotifications` | no desktop notification per raid log |
| `tokenStore` | `auto`: OS keychain, a file if none answers. `file`: always the file |
| `guilds` | filled in by linking; edit with `link` / `unlink` |

Other files there: `state.json` (what each site has taken, kept per site, so a guild linked to a test site first still sends the real one everything; delete it and everything in the addon's outbox is offered again, which the site answers with "duplicate"), `update.json`, `lock`, `app.sock` (how a second start reaches the running app), `webview/` (WebView2's own files, Windows only), and `tokens.json` only when the keychain is not used.

## Tokens

Linking gives this computer a long-lived token for one guild site. It is stored in the OS keychain (Secret Service on Linux: KWallet or GNOME Keyring; Credential Manager on Windows). On a machine without a keychain it goes to `tokens.json`, readable only by you. It is never written to the config, the state file or the log. `unlink` deletes it here; to cancel it for good, remove the sync app on the guild site.

## What is sent where

- To your guild site: the addon's export strings, the guild name and realm they belong to, and the computer name you chose when linking.
- To `api.github.com`, once a day unless turned off: a request for this repository's latest release. Nothing about you or your guild.
- Nothing else.

## Development

```sh
go vet ./... && staticcheck ./... && go test -race ./...
go run ./cmd/guildion-fake-site            # a stand-in guild site on 127.0.0.1:8787, link code TEST-CODE
go run ./cmd/guildion-sync link --config-dir /tmp/gs --site http://127.0.0.1:8787 --code TEST-CODE
go run ./cmd/guildion-sync --headless --config-dir /tmp/gs
```

Layout: `internal/savedvars` (reader for the Lua the game writes; no Lua VM), `outbox` (the addon's list of exports), `wowpath` (finding the game), `watch` (notifications + poll + settle), `upload` (what is new, retries), `store` (state.json), `secrets` (tokens), `api` (the two HTTP calls), `app` (the loop), `tray`, `localui` (the page: Go template, CSS and script in the addon's look), `window` (the page in a window: WebKitGTK loaded at run time with purego on Linux, WebView2 on Windows; no cgo either way), `activate` (a second start shows the running one's window), `brand` (the coin), `notify`, `update`.

The window follows the addon's side rail look: its colours are the addon's theme tokens (`ui/theme.lua` in the addon), its sizes are the addon's UI units x 1.15, and its fonts, banner art and rail icons are the addon's own. Change them there first and follow here.

## Licence

MIT. See [LICENSE](LICENSE). The icon is the Guildion addon's coin, drawn around "Spartan helmet" by Delapouite (game-icons.net, CC BY 3.0); the page icons are by Lorc and Delapouite (game-icons.net, CC BY 3.0); the banner is a photo by Dane Amacher (Pexels licence); the fonts are the addon's Cinzel Decorative and Guildion Text, a slightly heavier Marcellus (SIL Open Font License 1.1); see [internal/brand/CREDITS.txt](internal/brand/CREDITS.txt).
