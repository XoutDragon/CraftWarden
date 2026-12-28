# CraftWarden plugins

**CraftWarden plugins and the tools for making them are in beta** and are still
being worked on, so how they work can change.

A CraftWarden plugin is a separate program that adds a page and features to the
panel. It is not a mod or plugin inside Minecraft, and it works with every type
of server: vanilla, Paper, Fabric, NeoForge, Forge and Bedrock.

A plugin can be written in any language. In Go, `pluginkit/` handles the
messages; [plugins/example](plugins/example) is a whole plugin in under 100
lines.

**A plugin is not sandboxed.** It runs as the same user as CraftWarden and can
read and change any file that user can. Permissions limit what it does through
CraftWarden, which guards against mistakes and misuse, not a hostile author.

**Your plugin can have any license**, or none, and you can share or sell it.
CraftWarden's own license has a [written exception](LICENSING.md) for plugins:
they are separate programs that only exchange messages with it. `pluginkit/`,
the files `plugin new` makes and this page may be copied and changed without
conditions, under the MIT No Attribution license. Code taken from
anywhere else in CraftWarden stays under CraftWarden's license, the AGPL.

## How it is installed and run

- A plugin is installed on a **network**, which has one or more worlds (servers).
  An admin adds it on a server's **Extensions** tab (the panel calls plugins
  extensions), and it is added to that server's
  network: its tab, settings, events and permissions cover every world of it.
  A server on its own is a network of one, and several servers can be linked
  into one, so **don't assume a network's id equals a server's id**. Worlds can
  join or leave a network while the plugin runs.
- Seeing the tab, using it and adding or removing the plugin take the permission
  on every world of the network.
- The program is stored once, in `data/plugins/{id}/program/`, and runs once,
  while at least one network has it turned on. Settings are kept in
  `data/networks/{network}/`. Removing it from its last network (or deleting
  that network's last server) moves the program and its shared data to
  `data/trash/`.
- Its working folder is `data/plugins/{id}/work/`. It gets only these
  environment variables, when set: `PATH`, `HOME`, `USERPROFILE`, `SystemRoot`,
  `SystemDrive`, `TEMP`, `TMP`, `TMPDIR`, `LANG`, `TZ`, `SSL_CERT_FILE`,
  `SSL_CERT_DIR`, and `CRAFTWARDEN_PLUGIN=1`.
- **It must exit when its standard input closes.** It is also sent `shutdown`,
  and killed with everything it started if it is still there 10 seconds later.
- If it ends on its own it is started again after 1 second, doubling up to 5
  minutes. After 5 times in 10 minutes it is turned off until an admin turns it
  on again.
- An update replaces the program for every network that has it. A network does
  nothing for a version that asks for more permissions than its admin agreed to,
  until they agree again.

## The package

A `.cwplugin` file is a zip with `plugin.json` and one program per system, up to
200 MB, compressed or not, and 200 files. Links are refused, as are paths that
leave the folder or that Windows can't have.

```json
{
  "id": "discord", "name": "Discord bridge", "version": "1.0.0", "api": 1,
  "description": "Chat and server events in Discord", "author": "CraftWarden",
  "permissions": ["view", "message", "control"],
  "page": {"name": "Discord", "needs": "manage"},
  "actions": {"save": "manage"},
  "programs": {"linux-amd64": "bin/linux-amd64", "windows-amd64": "bin/windows-amd64.exe"}
}
```

| Field | Meaning |
|---|---|
| `id` | 1 to 32 lowercase letters, digits and dashes |
| `name` | 1 to 40 characters |
| `version` | 1 to 32 letters, digits, `.`, `+`, `_`, `-` |
| `api` | `1` |
| `description`, `author` | Up to 300 and 60 characters |
| `permissions` | What it asks for on each server, below |
| `page` | The tab, and the account permission needed to see it: `view`, `control`, `command`, `content` or `manage`. Leave it out for no tab |
| `actions` | Every action its page can send, with the account permission each needs. Others are refused |
| `programs` | A path in the zip for each of `linux-`, `windows-` and `darwin-` with `amd64` or `arm64`. The one for the panel's computer has to be there |

## Making one

The CraftWarden program has what you need; a plugin in Go also needs
[Go](https://go.dev/dl/).

| Command | Does |
|---|---|
| `craftwarden plugin new NAME` | Makes a folder with a small working plugin, its test, a copy of `pluginkit/`, this page and an `AGENTS.md` for AI agents. It never writes into a folder that isn't empty |
| `craftwarden plugin check [FOLDER or FILE]` | Reads it with the panel's own code, runs it against a pretend panel, sends it the events it asks for, opens its page and lists every problem |
| `craftwarden plugin pack [FOLDER]` | Checks it, then writes `dist/{id}.cwplugin`. A Go plugin is built for all six systems, or with `--quick` for this computer only and `--for linux-arm64` for one other; other languages get the programs listed in `programs`. `--out DIR` writes elsewhere |

**`check` and `pack` run the plugin's program** on your computer, as you. Only
use them on code you trust or have read.

## Letting an AI agent try its plugin

An agent such as Claude Code can load the plugin it wrote onto a test server,
send it made-up events, use its page and read its log, over
[MCP](README.md#ai-agents). The agent has to run on the same computer as
CraftWarden, with Go and a shell.

1. In the panel under **AI agents**, make a token with **Develop plugins**, and
   add it to the agent.
2. Under **Plugin development** on the same page, choose that token, one test
   server and one folder, and **Turn on**.
3. Ask the agent for what you want, such as "make me a plugin that says goodbye
   when a player leaves".
4. The first time it loads a plugin, the page shows what it is and what it asks
   for, with **Allow** and **Refuse**. Later builds of the same plugin load
   without asking, unless they ask for more or you chose to be asked every time.
5. When it works, add the `.cwplugin` on a server's **Extensions** tab yourself.

| Tool | Does |
|---|---|
| `plugin_guide` | The steps, the folder and this page |
| `plugin_load` | Loads or replaces a `.cwplugin` from the folder, by file name |
| `plugin_status` | Running, waiting for approval or crashed, and why |
| `plugin_send_event` | Sends one made-up event to this plugin only |
| `plugin_open_page` | The page as the panel would draw it, and what it cut |
| `plugin_run_action` | Uses a form or button on the page |
| `plugin_log` | The plugin's log, and the calls the panel refused |
| `plugin_unload` | Stops and removes it |

- **Allowing a plugin lets the agent run programs it writes on your computer, as
  the user CraftWarden runs as.** They can read and change that user's files.
- The tools are only listed for the chosen token while development is on. It
  turns off after 8 hours, when CraftWarden restarts, when the token is revoked
  or expires, or with **Turn off**. The plugins are then stopped and moved to
  `data/trash/` with their settings.
- A plugin in development runs apart from installed ones, with its own
  settings, on the test server only. It gets no permission the token lacks,
  except `message`. Made-up events don't need the server to run, but what the
  plugin does in answer is real. It also gets the server's real events.
- Turning it off takes the plugins' permissions away at once. On Linux and
  Mac a folder that every account can write to is refused, as any of them could
  supply the next build. On Windows, choose a folder inside your own user
  folder.
- An id that is installed, or belongs to a plugin that comes with CraftWarden,
  is refused. A package is read only from the folder, up to 30 loads an hour.
  Every load, answer and action is in the audit log with the package's SHA-256.

## Messages

[JSON-RPC 2.0](https://www.jsonrpc.org/specification), one message per line, at
most 1 MB. The panel writes to the plugin's standard input and reads its
standard output. Standard error is the plugin's log, which admins can read in
the panel; never write a secret there.

A plugin may make 300 calls a minute and 16 at once. Over that they are refused,
and a plugin that writes more than 3,000 messages in a minute is stopped. One
that stops reading is stopped too. Batches are not supported.

### What the panel sends

| Method | Params | |
|---|---|---|
| `server.added` | `{server, network}` | Notification: the server is in a network that has it turned on. Sent for each server when the plugin starts |
| `server.removed` | `{server, network}` | Notification: turned off, removed, deleted, or waiting for an admin. A server that changes network is removed with the old one, then added with the new one |
| `event` | an event | Notification, after `events.subscribe` |
| `events.dropped` | `{count}` | Notification: the plugin's queue of 1,000 events filled up and the oldest were lost |
| `page.get` | `{network, server, view, can}` | Request: answer with a page. `server` is the one whose tab was opened; `can` lists the account permissions the person has on every world of the network |
| `page.action` | `{network, server, view, action, values, user}` | Request: answer with an action result |
| `shutdown` | | Notification: exit now |

Keep reading while a handler waits for an answer to a call: the answer arrives
behind any events sent first. `pluginkit` does this, holding up to 1,000 events
for a slow handler and telling `Dropped` how many older ones it let go.

Answer requests within 30 seconds. The panel has at most 8 of them waiting on a
plugin, and passes on at most 60 a minute from one person and 200 from everyone;
people over that are told to wait. Answers don't count towards the 3,000
messages.

A page covers a whole network. To act on one world of it, put the world's id in
a button's `values`.

### What a plugin can call

`server` is a server's id and `network` a network's. A call naming a server the
plugin isn't on is answered `server not found`, the same as one that doesn't
exist, and likewise `network not found`.

| Method | Needs | Params → result |
|---|---|---|
| `servers.list` | view | → `[Server]`, the ones it may read |
| `servers.get` | view | `{server}` → `Server` |
| `console.recent` | view | `{server, lines}` → up to 500 lines |
| `content.list` | view | `{server}` → as `GET /api/servers/{id}/content` |
| `backups.list` | view | `{server}` → as `GET /api/servers/{id}/backups` |
| `events.subscribe` | view | `{types, console}`; replaces the last one. `console: true` adds every console line |
| `message.send` | message | `{server, parts: [{text, color}]}`; shows text to all players. At most 256 characters; control characters and `§` are removed. `color` is a Minecraft colour name such as `green`, or left out |
| `servers.start`, `servers.stop`, `servers.restart`, `backups.create` | control | `{server, by}` |
| `servers.command` | command | `{server, command, by}` |
| `updates.options`, `updates.check`, `updates.start` | content | `{server, …}` described below. For Bedrock, `check` takes the newest `version` and the server has to be stopped before `start` |
| `networks.updates.check` | content | `{network, version?}` → as `POST /api/networks/{id}/updates/check`, for a network of linked worlds |
| `networks.updates.start` | content | `{network, version, worlds: [{server, disable, keep}], by}`; updates every world or none |
| `storage.get` | none | `{network?, key}` → `{value}`, `null` if unset |
| `storage.set` | none | `{network?, key, value}`; `null` deletes. With `network`, that network's settings; without, data all of its networks share. 1 MB and 1,000 keys each. For something kept per world, put the world's id in the key |
| `servers.files` | files | `{server}` → `{folder}`, where the server's files are. Only read them: the panel and the game write there |
| `java.get` | files | `{major}` → `{program}`, a Java of version 8, 11, 17, 21 or 25 to run. It is downloaded if the computer has none, which can take minutes |
| `site.publish` | site | `{server, folder}`; shows a folder inside the plugin's working folder as the server's [web page](#a-web-page-of-its-own), or none with `""`. It ends when the plugin does, so say it again after a start |
| `page.changed` | none | `{network?}`; open browsers load the page again |

`Server` is `{id, network, name, kind, version, build, memoryMB, port,
protocol, bedrockPort, state, message, job, eula, needsRestart, players,
maxPlayers, startedAt, cpu, usedMB, events}`. `kind` is `vanilla`, `paper`,
`fabric`, `neoforge`, `forge` or `bedrock`; `state` is `installing`, `failed`,
`stopped`, `starting`, `running`, `stopping` or `crashed`; `players` is a list
of names; `events` is the types this server can report.

`content.list` gives `[{file, name, projectId, versionId, version, enabled,
source, pack, optional, side, requiredBy}]`, and `backups.list` gives
`[{id, created, sizeMB, reason, version}]`, newest first.

`updates.options` gives `{current, minecraft, loader, content, pack}`.
`updates.check` takes `{server, version}` or `{server, packVersionId}`, or only
`{server}` to find the newest version that everything on it is ready for. It
gives `{checkId, version, items: [{file, name, status, newVersion, unknown,
mayKeep, note, neededBy}], warnings}`, and for a version it found also
`packVersionId` and `holding`, why it isn't a newer one. A datapack's `file`
starts with `datapacks/`. Every item that is `missing` has to be in `disable`,
or in `keep` if it is `mayKeep`. `takenOut` marks a mod of the pack that was
removed from the server before, which `disable` leaves off. `blocked` lists
files of a CurseForge pack that a person has to add in the panel before the
update can start, if they are `required`. A datapack that is `ready` may be in
`keep` too. `updates.start` takes `{server, checkId, disable: [file], keep:
[file]}`.

`by` says who asked, such as a Discord user. It goes into the audit log beside
the plugin's id.

An error's `code` is `-32601` for an unknown method, `-32602` for params that
can't be read, `-32000` for other failures, and `-32000` minus the HTTP status
where the HTTP API would have one, such as `-32403`.

### Events

Every event has `type`, `server`, `network` and `time`. A `line`, `message`,
`player` or `title` over 4,000 characters is cut.

| `type` | Also | From |
|---|---|---|
| `chat` | `player`, `message` | A chat line |
| `join`, `leave` | `player` | The server saying so |
| `move` | `player`, `from` | A player going from the world `from` to `server` in one network, in place of a `leave` and a `join`. A `leave` can arrive a few seconds late in a linked world |
| `death` | `player`, `message` | A line starting with an online player's name and a death message |
| `advancement` | `player`, `title` | Advancements, challenges and goals |
| `start`, `stop`, `crash` | `message` | The server's state |
| `backup`, `update` | `ok`, `message`, `version` | The end of a backup or update |
| `console` | `line` | Every line, only if asked for |

Bedrock servers don't report `chat`, `death` or `advancement`. Mods and Paper
plugins can change how chat and deaths look; those lines still come as
`console`. Deaths are recognised in English.

## Pages

A plugin never sends HTML or JavaScript. It describes its page and the panel
draws it; all text is shown as plain text.

```json
{"views": [{"id": "settings", "name": "Settings"}],
 "blocks": [
  {"type": "text", "text": "…"},
  {"type": "notice", "level": "warn", "text": "…"},
  {"type": "form", "action": "save", "submit": "Save", "confirm": "", "fields": [
    {"name": "token", "label": "Bot token", "type": "secret", "set": true, "help": "…"}]},
  {"type": "table", "columns": ["Name"], "empty": "No one yet.", "rows": [
    {"cells": ["Steve"], "buttons": [{"label": "Remove", "action": "remove", "values": {"id": "1"}, "confirm": "Sure?", "danger": true}]}]},
  {"type": "list", "items": [{"text": "…", "detail": "…", "url": "https://…"}]}
]}
```

- Field types: `text`, `multiline`, `number`, `switch`, `choice` (with
  `options: [{value, label}]`) and `secret`.
- A `secret` is only ever `set` or not: the panel drops any value. In
  `values` it is left out unless the person typed a new one.
- Only `https` links are kept.
- `view` beside `views` says which view the answer is, if it isn't the one asked for.
- Up to 100 blocks, 100 fields a form, 500 rows or items, 12 columns. Longer
  text is cut.

`page.action` answers with `{notice?, page?, error?: {field?, message}}`.
Without a `page` or `error`, the panel asks for the page again. `user` is the
signed-in person's name; the panel has already checked that they have the
permission `plugin.json` gives for the action. Check `values` all the same: a
request need not come from your form.

### A web page of its own

A plugin that makes real web pages, such as a map, asks for the `site`
permission, puts the files in a folder inside its working folder, calls
`site.publish` for the server, and adds this block to its page:

```json
{"type": "site", "text": "Map", "server": "the server's id"}
```

The panel shows `index.html` of the folder in a frame. The people who may open the plugin's tab see it. An admin can also let anyone with a link
see it, which the plugin can neither do nor find out.

- The pages run as a website without a name, apart from the panel: no cookies,
  no `localStorage`, no use of the panel, no forms, no pop-ups, and nothing loaded
  from other addresses.
- Scripts have to be files of their own. Use relative addresses: the path the
  pages are at changes.
- It only serves files. Kinds: `html`, `css`, `js`, `json`, `webmanifest`, `txt`,
  `conf`, `svg`, `png`, `jpg`, `webp`, `woff2`, `ttf`, `wasm`, `bin` and `prbm`.
  `name.gz` is sent for `name` if only that is there.
- Everything in the folder can be read by whoever sees the page, so keep
  settings and secrets out of it.
