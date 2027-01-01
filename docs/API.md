# Sync API: the contract the app is coded against

This is what Guildion Sync sends and what it does with each answer. The web app's upload API implements exactly this; the code side of the contract is one file, [`internal/api/api.go`](../internal/api/api.go), and `cmd/guildion-fake-site` is a small working server that follows it.

Status: **provisional**. Nothing here has run against the real site yet.

## General

- Both endpoints live on the guild's own site: `https://<slug>.guildion.com` (preview: `https://<slug>.dev.guildion.com`). The app keeps the scheme and host the user typed and drops any path. It requires `https://`, except for loopback addresses (`http://localhost:3000`) for development.
- Requests are `POST` with `Content-Type: application/json`, `Accept: application/json` and `User-Agent: guildion-sync/<version>`.
- Every response is the site's envelope, as JSON:

  ```json
  { "success": true, "data": { } }
  { "success": false, "error": "<user-safe message>", "code": "<ERROR_CODE>" }
  ```

- **The app acts on the HTTP status only.** `code` and `error` are shown to the user (tray, settings page, `status`) and written to the log, so `error` must be safe to show and must never contain a token. The one code the app knows by name is `guild_mismatch`; any others are free.
- A response that is not this envelope (an HTML error page from a proxy, a login page with status 200) counts as a temporary failure, never as success.
- **The app does not follow redirects.** A 3xx answer is a temporary failure. Serve the API on the host the user links to.
- The app reads at most 1 MB of any response and waits at most 60 seconds for one.

## Link

The user opens Settings → Sync app on the guild site, presses "Link a sync app" and gets a one-time code (10 minutes, single use, bound to user + guild). They enter the site address and the code in the app.

```
POST <site>/api/sync/link
{ "code": "<one-time code>", "label": "<device name>" }
```

`label` is the name the user gave this computer (default: its host name, at most 60 characters from the settings page). No `Authorization` header is sent.

Success, `200`:

```json
{ "success": true, "data": {
    "token": "<long-lived secret>",
    "guild": { "name": "<in-game guild name>", "realm": "<realm>", "slug": "myguild", "siteUrl": "https://myguild.guildion.com" }
} }
```

- `token` and `guild.name` are required; a `200` without them is treated as a failure.
- `guild.name` is what entries are routed by: the in-game guild name, as the addon writes `guild` into its exports. The app compares it trimmed and without regard to case, which is the site's own rule (`normalizeName`).
- `guild.realm` is optional. **Send it only if the site knows the in-game realm name** (what `GetRealmName()` returns). Leave it out, `null` or `""` otherwise, and never put a WoW: Forever ruleset ("PvP", "Hardcore") there: the app would wait for entries from a realm called "PvP". See "How the app routes" below.
- `guild.siteUrl` is informational. The app stores the token under the address it called and only ever sends it there.

Failure: any non-2xx status with the envelope. The app shows `error` to the user and stores nothing. Suggested: `400` with code `invalid_code` for a wrong, used or expired code; `429` when someone is guessing codes.

### How the app routes an entry to a site

An outbox entry carries the `guild` and `realm` the addon read from the game (`GetGuildInfo`, `GetRealmName()`).

1. Only linked guilds whose `guild.name` equals the entry's guild take part. An entry with no guild goes nowhere.
2. A guild linked **with** a realm takes the entry if the realms are equal, ignoring case, spaces, hyphens and apostrophes ("Pyrewood Village" = "PyrewoodVillage").
3. Otherwise a guild linked **without** a realm takes it, whatever the entry's realm, if it is the only such guild of that name. Two realm-less links of one guild name cannot be told apart, and the entry stays "not linked".

So for WoW: Forever, where the site stores a ruleset in `metadata.server` and no realm, the guild name alone routes, and the server's `guild_mismatch` check (name only today) is the second line. The realm the addon wrote is still sent with every upload.

Linking the same site again replaces the stored token. The app never tells the site that a token is no longer used (there is no unlink endpoint); the user revokes it on the site.

## Upload

One outbox entry per request.

```
POST <site>/api/sync/upload
Authorization: Bearer <token>
{ "id": "a1b2c3", "kind": "raid", "guild": "Test Guild", "realm": "Testrealm", "data": "GM1:eJyNUtFq..." }
```

| field | content |
|---|---|
| `id` | raid: 6 hex digits (the recording's session id; can be reused after old sessions are pruned). guild: 8 hex digits, a fingerprint of the roster content. professions, talents: 8 hex digits, a fingerprint of the export without its time. |
| `kind` | `"raid"`, `"guild"`, `"professions"` or `"talents"`. The app never sends a kind it does not know. |
| `guild`, `realm` | in-game guild name and realm exactly as the addon wrote them (the app does not normalise case or spacing). |
| `via` | raid only, and only on a recording another guildie's addon handed over in the game: that guildie's name. Left out for the player's own recordings. The site shows it ("passed on by") and does not trust it. |
| `data` | the addon's export string, unchanged: `GM1:` + base64 of zlib-compressed JSON. Up to about 256 KB, so allow request bodies of 350 KB or more. |

The app does not decode `data`; the server does, and it is the authority on what is inside.

### Answers

| status | meaning | what the app does |
|---|---|---|
| `200`, `data.status` = `"accepted"` | stored (new, or an update of a known raid); for professions and talents also `applied` and `skipped` counts, which the app ignores | remembers it as done; for a raid, shows a desktop notification |
| `200`, `data.status` = `"duplicate"` | the server already has exactly this | remembers it as done; no notification |
| `401` | token unknown or revoked | marks the guild "Link again" and sends nothing more for it until the user links it again |
| `403` | the user lacks the permission (raid: `raids.manage`; guild: roster rights; professions, talents: no longer in the guild's Discord; checked live) | lists the entry as "refused" and tries it again once a day; carries on with the guild's other entries |
| `422` | `guild_mismatch`, or `data` cannot be decoded | lists the entry as "rejected" and does not send it again until its `data` changes; carries on with the others |
| `400`, `413` | malformed or too large | same as `422` |
| `429` | slow down | stops this guild's uploads and tries again after `Retry-After` (seconds or an HTTP date; capped at 24 h), or after the backoff below if that is longer or the header is missing |
| `5xx`, any other status, no answer, not the envelope, `200` with another `data.status` | temporary failure | stops this guild's uploads and retries with exponential backoff: 30 s, doubling to 1 h, ±20 % jitter. The count resets on the first success |

Notes for the server:

- **Uploads must be idempotent.** The same request can arrive twice: from two computers that share the WoW folder (Syncthing, a second PC), after a lost answer, or after the app's state file was deleted. Answer `duplicate` (or `accepted`), not an error.
- **The same raid `id` arrives again with different `data`** when a closed raid is edited (a loot award undone). That is an update, not a conflict. If the data goes back to an earlier version, the app sends that version again.
- **A raid `id` is only unique per recorder** and can be reused after about two weeks. Identify a raid by more than `id` (the payload has the start time and the recorder).
- **Shared recordings:** newer addons pass raid recordings between guildies in the game. One the player received carries `via` in the outbox, and the app sends it like the player's own, with `via` set. The app keeps it apart by recorder, so the player's own raid and guildies' raids that share an `id` never stand in for each other. The same recording handed over by two guildies goes up once. Whether a member's app may upload raid logs at all is the site's choice (`403` otherwise).
- **Rosters:** the app sends a guild's newest roster when its `id` differs from the last one this site accepted from this computer. It skips older roster entries the addon still holds. The same roster `id` can come back later (a member leaves and rejoins) and is then sent again; the payload's `takenAt` tells which is newer.
- **Professions:** as rosters, but per SavedVariables file: each WoW account's file holds its own characters, so the app sends the newest professions export of each guild from each file when its `id` differs from the last one this site accepted from that file. The site applies it per character (the sender's own claimed characters' skills; with `roster.edit` every character's recipes) and answers `duplicate` for the entry the token sent last.
- **Talents:** sent as professions are. The export holds the builds of the player's own characters, of guildies read nearby and of those traded between guildies' addons, each with the time it was read. The site applies it per character, newest reading first: a member's upload updates only their own characters, one from a `roster.edit` holder every character.
- Order: within one guild the app sends oldest first (by the addon's `at` stamp), one request at a time.
- A `403` should not depend on the entry alone if it can be helped: after a role is granted the app's daily retry picks the entry up, and linking again (by anyone) retries refused entries at once.

## What the app keeps

- The token: in the OS keychain (Secret Service / Windows Credential Manager) under service `guildion-sync`, account = the site URL; in `tokens.json` (mode 0600) in the settings folder when no keychain answers or `"tokenStore": "file"` is set. Never in `config.json`, `state.json` or a log line.
- `state.json`: per site and raid the SHA-256 of each accepted `data`, per site and guild the last accepted roster id, per site, guild and SavedVariables file the last accepted professions id and talents id, refused/rejected entries per site with the server's `code` and `error`, and per site the backoff. One site's answers never decide what another site gets. No export data, no tokens.

## Open questions for PR 2

1. **Realm.** Settled on the app's side (see "How the app routes"). The web app has no realm for a Forever guild (`metadata.server` holds a ruleset) and compares guild names only (`lib/addon/match-raid-log.ts`), so the link answer should carry no realm for Forever. What that leaves open: two guilds with the same name on different Forever realms look alike to both the app and the site. If that ever matters, the site can remember the realm of the first upload it accepts and answer `guild_mismatch` for another.
2. **One site, several in-game guilds?** The app assumes one site = one guild name + realm. If a site can cover more (a second roster, a guild that changed its name), the link answer needs a list.
3. **Error code spelling.** The app compares nothing but the HTTP status, so `guild_mismatch` vs `GUILD_MISMATCH` is the site's choice.
4. **Optional later:** a `url` in the upload answer (the raid's page), so the notification can open it; a `GET /api/sync/me` to check a token without uploading.
