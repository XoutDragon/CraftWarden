# CraftWarden

A small web panel for running Minecraft servers. One Go program, no database.

It runs **vanilla**, **Paper**, **Fabric**, **NeoForge**, **Forge** and
**Bedrock** servers. It can set a server up from a
Modrinth modpack, or from CurseForge with your own API key.

- Create, start, stop and update servers from the browser, on a computer or phone
- Search for and add mods, plugins, datapacks and modpacks
- Back up while people play, on a schedule, to another disk or computer
- Join several worlds in one network, behind one address
- Accounts, roles, two-step sign-in and an audit log
- [Extensions](PLUGINS.md), and access for [AI agents](#ai-agents)

CraftWarden is young and still changing. It is used most on Linux, it has been
tried by hand on Windows, and it is **untested on Mac**.
[SETUP.md](SETUP.md#what-has-been-tested) says exactly what.

It is not an official Minecraft product, and is not approved by or associated
with Mojang or Microsoft.

## Install

**[SETUP.md](SETUP.md) has every step** for Linux, Windows and Mac, from getting
the program to friends joining. In short, with [Go](https://go.dev/dl/) and Git:

```bash
git clone https://github.com/XoutDragon/CraftWarden.git
cd CraftWarden
go build -o craftwarden . && ./craftwarden
```

Ready-made programs are on the
[releases page](https://github.com/XoutDragon/CraftWarden/releases).

The first time, CraftWarden prints a link with a one-time setup code. Open it and
create the first account, which is an admin. Later, open http://localhost:8080.
Options: `-addr 127.0.0.1:8080`, `-data data`, `-version`, and
[the ones for other devices](#open-it-from-other-devices).

## License

CraftWarden is free software under the
[GNU Affero General Public License, version 3](LICENSE). You may run it for
anyone. If you change it and give it to others, or let them use it over a
network, you have to offer them your source.

[LICENSING.md](LICENSING.md) adds two things: **extensions can have any
license**, and a **changed version needs its own name and logo**.

## Good to know

- Minecraft comes from Mojang, Paper from PaperMC, Fabric from FabricMC, and
  NeoForge and Forge from their own repositories. The
  matching Java comes from your system or Eclipse Temurin. Downloads are checked
  against their published checksums, except Fabric's server file, which has
  none; its SHA-256 is kept in the server's `panel.json`.
- Paper, Fabric and Forge are offered from Minecraft 1.18.2, NeoForge from
  1.20.2. Paper is listed only for versions that have a stable build, which can
  lag behind new Minecraft releases.
- NeoForge and Forge get the newest build for the Minecraft version, a beta only
  when NeoForge has nothing else. Setup runs their installer, which downloads
  more files, can take several minutes and is stopped after 15.
- The panel sets a server's memory, so `user_jvm_args.txt`, `run.sh` and
  `run.bat`, which the Forge and NeoForge installers create, are not used.
- A Fabric server downloads its loader and libraries itself on its first start,
  so that start takes longer and needs the internet.
- Admins can add plugins (Paper) and mods (Fabric, NeoForge, Forge) from
  [Modrinth](https://modrinth.com), or upload a `.jar`. Only releases are
  installed, or a beta when there is no release. They are programs that run on
  your computer with the same access as CraftWarden, so add ones you trust.
  Files put in `files/plugins` or `files/mods` by hand are listed too. Turning
  off, updating or removing one needs the server stopped; removed files go to
  `data/trash`.
- **Bedrock players** (phones, consoles and Windows) can join Paper, Fabric and
  NeoForge servers: turn them on on the server's General tab. CraftWarden adds
  [Geyser](https://geysermc.org) and Floodgate, so they need no Java account,
  and ViaVersion on an older Paper server. Each server gets its own port,
  from 19132. Behind a router, [open that port](#port-forwarding) for both TCP and UDP. Their
  names start with a dot, such as `.Steve`. Keep `key.pem` in Floodgate's
  folder private: whoever has it can join as anyone. To update Geyser, turn the
  switch off and on again.
- **Optimize**, on a server's page, checks it when an admin presses it and lists
  what would help. Nothing changes until a suggestion is applied.
  - Memory: an estimate from the number of mods or plugins and players, the
    memory of this computer, and whether Java has run out of it.
  - Speed: measured, never guessed from the processor's name. It counts how often
    Minecraft said that it can't keep up while someone was online and, from
    1.20.3, asks how long a step of the game takes. Until there have been 10
    minutes of play since the last start it says that it is too early to tell.
- **Create a server > A modpack** searches Modrinth, or takes a `.mrpack` file. The
  pack chooses the server type, Minecraft and loader version. Its files may only
  come from Modrinth, GitHub or GitLab and must match their checksums; `.jar`
  files Modrinth has not checked are listed before you create the server. Client-only
  files are skipped. A pack can't accept the EULA, make anyone an operator,
  replace the server program or a way of starting it, or change the port,
  account checks, chat filtering, remote console or query settings.
  Limits: 500 MB for the pack, 10,000 files, 4 GB unpacked.
- **Create a server > Existing server** brings a server from another panel, or
  one you ran by hand. Every panel keeps Minecraft's files in an ordinary
  folder, so any of them works: give the folder's path on the computer
  CraftWarden runs on, or upload the folder, a `.zip` or a `.tar.gz`.
  - **Several at once:** give the path of the folder they are all in, such as
    Crafty's `servers`. CraftWarden lists what is there, and you choose which to
    bring, their names and versions. They come one after another, and one that
    fails doesn't stop the rest. What changed about each is listed once it is
    there, and none starts by itself.
  - A bar shows how far the copy is. Copying from a folder on the same computer
    goes on without the page, but not through a restart of CraftWarden.
  - Its worlds, mods, plugins, settings, operators, whitelist and bans are
    copied, and the original is only read. It has to be stopped. A folder with
    only a world in it gets a new server.
  - The type comes from its files and the Minecraft version from its world. A
    world can't go to an older version. Spigot, Purpur and the like become
    Paper; Quilt can't be imported.
  - The server program is downloaded afresh. Start scripts, Java options and
    schedules of the other panel stay behind, and the EULA has to be accepted
    again. The port is kept if nothing else here has it. Account checks go on,
    and the remote console and query off. Such changes to its settings are
    listed before you create it, and so are the operators and data packs, or
    Bedrock behavior packs, that come along. A list of operators that can't be
    read, and the old `ops.txt`, stay behind.
  - Links, and files whose names don't work on every computer, are left out.
    Only an admin can import, and not from CraftWarden's own folder.
    Limits: 300,000 files and folders, and for an upload or an archive 8 GB,
    or 32 GB unpacked. A folder on the same computer has to fit on the disk.
- Ctrl+C saves and stops every server before exiting. On Windows, use Ctrl+C
  rather than closing the window, which gives the servers only a few seconds.
- The panel only accepts connections from the same computer unless you ask for
  more (below). The Minecraft servers themselves accept players as usual.
- On Windows, who can read `data` follows from the folder you run it in, so keep
  it inside your own user folder.
- A Java already installed in the
  usual place is used when its version matches.

## CurseForge

CurseForge needs an API key of your own, from the
[CurseForge console](https://console.curseforge.com/); its terms don't allow
sharing one, so none comes with CraftWarden. Until an admin adds it (**CurseForge**
under the server list), CurseForge does not appear. CraftWarden then searches
and installs mods, plugins and modpacks from either source, and maps from
CurseForge.

- The key starts with `$2a$10$`. The API tokens in your settings on
  curseforge.com are something else: they are for uploading and can't search.
- The key is kept in `data/panel/curseforge.json`. It is sent only to
  CurseForge, and no page or request can read it back. Programs running on the
  computer as you, including Minecraft mods, can read that file.
- Some authors allow downloads only from CurseForge. Those files are listed with
  links; download each one and upload it in the same place. It is accepted only
  if it is exactly that file.
- A CurseForge modpack is a `.zip`, searched for or uploaded. When the author
  offers a server pack, a searched-for pack uses it. The safety rules and limits
  for modpacks above apply, and every file is checked against CurseForge's SHA-1.
- CurseForge does not say whether a mod is needed on players' computers, and a
  mod installed from one source is only recognised from the other by its name.
- The player pack can only hold files from Modrinth, so the players' page lists
  other CurseForge mods for them to get, with a link to each.
- Without the key, or when CurseForge can't be reached, installed files are
  still listed, without their versions or what needs what.

## Bedrock servers

Mojang's own server for phones, consoles and Windows players. Java Edition
players can't join it. It needs no Java and has no memory limit.

- Only Windows and Linux (Ubuntu or similar) on Intel or AMD: Mojang builds it
  for nothing else.
- Mojang offers only the current version. **Update** appears on a stopped server
  when there is a newer one. It backs the server up, replaces the program and
  keeps `worlds/`, `server.properties`, `allowlist.json`, `permissions.json` and
  the development pack folders. Other changes inside the program's folders are
  not carried over; the old files move to `data/trash/`.
- The download comes from Mojang over HTTPS. Mojang publishes no checksum for it,
  and the list of downloads is not a documented service, so it can change.
- New servers only let listed players in: run `allowlist add NAME`.
- Ports start at 19132. Players connect to it over TCP and then play over UDP, so
  a router has to forward **both**.
- To join, players need Mojang's services to be reachable from your computer.

## Several worlds in one server

Players join one address and move between worlds. Each world is a server of its
own, and [Velocity](https://papermc.io/software/velocity) in front of them moves
players. This works with Paper and Fabric servers on Minecraft 1.19 or newer,
all on the same version.

- **Create a network** on the **Servers and networks** page asks for its name and its first world, and
  every other world is added inside it. **Create a server** makes a server on its
  own, which **Add a world** on its **World** page also turns into a network.
- **Add a server** in a network makes a new world there, takes a world's folder
  or `.zip` from your computer, or moves in a stopped server you already have.
  The first world is where players arrive and keeps its address. Uploaded files
  are copied; nothing on your computer changes. With one world there is no
  Velocity yet.
- Players type `/server` to see the worlds and `/server name` to move. On
  Minecraft 1.21.6 or newer they also get a menu, opened with the G key or from
  the pause screen. You set its title, text, buttons and order.
- A network opens as a page of its servers, with a bar for its console, order,
  menu, extensions and settings. It shows the pictures of its first four
  servers, or one you choose with **Change picture**. In Minecraft's server list
  players see that one, or the starting world's. A server's picture is its `server-icon.png`, which players
  see in Minecraft too; you can change it on the **General** tab.
- The network has one **Start** and **Stop**, its own console, and one
  **Update** that moves every world to a new Minecraft version. If one world
  fails, all of them go back to how they were.
- A linked world listens only on this computer and takes players only from
  Velocity. CraftWarden writes those settings before every start and locks them.
  Fabric worlds get the mods FabricProxy-Lite and Fabric API for this.
  A linked world won't start with `-Dfabric.` JVM arguments, which can switch
  that check off. Velocity listens where the first server did: on
  every address, unless its `server-ip` named one.
- CraftWarden plugins, such as the Discord bridge, are installed on the whole
  network.
- **Remove** takes a world out. It becomes an ordinary server again with the
  same world and items. Down to one world, Velocity is gone; a network made
  with **Create a network** stays one, ready for the next world.

Not yet: inventories are separate in each world, and Bedrock players (Geyser),
NeoForge, Forge and vanilla servers can't be linked. Each world needs its own
memory, plus 512 MB for Velocity, which needs Java 25 (CraftWarden downloads it).

## Backups

Each server has a **Backups** tab. A backup is a zip of the server's files and
its panel settings, saved in `data/backups/<id>/`. It can be made while the
server runs: CraftWarden pauses world saving, copies, and turns it back on.

- If saving is turned on, or a save runs, while the copy is made, the backup
  fails. An operator doing that in the game is only noticed at the next line the
  server logs or when saving is turned back on.
- A backup must leave the larger of 1 GB and a twentieth of the disk free.
- A world kept outside the server's folder (`level-name`, or `world-container` in
  `bukkit.yml`) can't be backed up, and the backup says so.
- If CraftWarden was killed, Minecraft keeps running. Until that process ends,
  its server can't be started, backed up, restored or deleted.
- Logs, crash reports and `session.lock` are left out. A link inside the
  server's folder makes the backup fail, rather than leaving something out
  without saying so.
- Restoring needs a stopped server. It brings back the files, the record of
  where its mods came from, and the Minecraft and loader versions; the name, memory limit and backup plans stay as they are. The
  files being replaced move to `data/trash/`.
- Backups include passwords kept in `server.properties`, so only admins can
  download them.
- Deleting a server keeps its backups. Nothing empties `data/trash/` or removes
  old backups made by hand, so check them if the disk fills up.

### Backup plans

A server can have up to 10 plans. Each has a destination, how often it runs
(every 1 to 720 hours) and how many backups it keeps (1 to 1,000). Plans due at
the same time share one backup. A stopped server that hasn't changed since a
plan's last backup is not copied again for it. Each plan removes only its own
old backups, and never ones made by hand or before an update. A schedule from
an earlier version becomes the plan "Scheduled backups", and an earlier version
started on the same data still sees that schedule.

A plan saves to this computer (`data/backups/`, the same disk as the server) or
to a destination: a folder, such as a second disk, a network share, or a folder
that Google Drive, OneDrive or Dropbox syncs, or a folder on another computer
over SSH. Admins add destinations on the Backups tab, for the whole panel. On
Windows use `\\computer\share` for a network drive, because a service often
can't see drive letters.

For another computer, such as a NAS or a rented Linux server:

1. Turn on its SSH server, with SFTP, and make the folder the backups go in.
2. In CraftWarden choose **Add destination**, then **Another computer, over
   SSH**, and add the public key shown there to that user's
   `~/.ssh/authorized_keys`. CraftWarden signs in only with this key, which it
   makes itself and keeps in `data/panel/ssh/`. It takes no passwords.
   To let that key move files and nothing else, put
   `restrict,command="internal-sftp"` and a space before it on that line.
3. Press **Save destination**. CraftWarden shows the other computer's key
   fingerprint for you to accept, and from then on trusts only that key. Compare
   it there with `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub`.

This uses the `ssh` and `ssh-keygen` programs, which macOS and most Linux
systems have. On Windows 10 and 11 the OpenSSH client is under Settings,
Optional features, if it is missing. Your own SSH settings and keys are not used.

CraftWarden asks the other computer to put each copy on its disk before it
counts. OpenSSH can do that. With another SFTP server that can't, a power cut
there soon after a backup can lose the new copy.

- CraftWarden writes `craftwarden-destination.json` into the folder and looks for
  it before writing, listing or deleting there, so that an unplugged disk can't
  fill the main one. Backups go in `craftwarden/<panel>/<server>/`.
- A copy is sent after the backup is made, without holding up the server, and is
  read back and compared before it counts. One that fails is tried again after 5
  minutes, 15 minutes, then hourly. Each plan has at most one copy waiting; a
  newer backup replaces it. The server list warns after a day without a good
  backup, or two missed runs if that is longer.
- Old copies are removed only after a new one has arrived. A plan needs room for
  one more backup than it keeps, and a full destination never deletes anything.
- Restoring a copy downloads it and refuses one that differs from what was sent.
- After losing the computer, add the same folder to a new CraftWarden and use
  **Unlisted backups**, which also shows your own copies that the panel lost track of, such as a deleted server's. It can't tell whether those were changed, and
  anyone who can change the folder could then run programs on your computer.
- Anyone who can read a destination can read the backups. They aren't encrypted,
  and they hold passwords from server.properties and, for a world in a network,
  the network's forwarding secret.

## Restarts

**Settings, Restarts** on a server's page, for admins.

**Start again after a crash** is on for every server unless you turn it off. A
server that had been running and stops by itself is started again after 10
seconds, the next time after 1 minute, then after 5. If it goes down a fourth
time, having run for less than 10 minutes each time, CraftWarden leaves it off
and says so.

- It counts as a crash when the server exits with an error, or prints that an
  unexpected exception ended it. A `/stop` typed in the game does not count.
- A server that crashes while it is starting is left off, because it would most
  likely fail the same way again.
- **Stop** during the wait keeps it off. Restoring a backup, removing or updating
  its mods and moving it into a network do too. A backup or update under way is
  waited for.
- A network's Velocity is started again in the same way.
- CraftWarden has to be running. It does not start servers when it starts itself.

**Schedule** restarts the server or sends it a console command, at a time on the
days you choose or every so often, counted from midnight. Times are by the clock
of the computer CraftWarden runs on.

- A server that is off is left off.
- A restart waits up to an hour for a backup or an update to finish. Backups have
  their own [plans](#backup-plans).
- Players can be warned in chat 5 minutes, 1 minute and 10 seconds before a restart.
- What was missed by more than 5 minutes, because the computer was asleep or
  CraftWarden was off, is skipped.

## Updates

An **Update** button appears on a server's page when there is a newer Minecraft
version, loader build, mod, plugin, datapack or modpack version. Admins can use it.

- CraftWarden first finds the newest Minecraft version that every mod, plugin
  and datapack has a version for, and says what holds back a newer one. You can
  choose another. Files added by hand hold nothing back, as nothing is known of
  them. A modpack moves to its newest release.
- It shows what would happen to each file. One with nothing for the new version,
  or not from Modrinth, has to be turned off (or, if it is a datapack or not
  from Modrinth, kept). Nothing is turned off without being asked. What a mod
  or datapack added to the world can be lost for good once it is off.
- Datapacks that Modrinth knows are updated in place: the new one keeps the old
  file's name, because the world lists its datapacks by name. One that changes
  how the world is made can change or lose things in places already explored, so
  you are warned, and you can keep any datapack at the version it has. Ones that
  are turned off are left alone.
- Everything is downloaded while the server keeps running. Then it is stopped,
  backed up, and the new version is put into a **copy** of its folder, so there
  has to be room for both. The old folder is not changed.
- The new version is started. It has to be running within 10 minutes and stay
  up for 30 seconds more. If not, the old folder comes back and the server
  starts again if it was running. The console of the failed start is kept in
  `data/servers/<id>/update-failed.log`. Pressing Stop meanwhile does the same.
  Anything players did during that trial goes with it.
- If CraftWarden stops partway, the next start puts the old files back. If the
  new version had already been started, its folder is moved to `data/trash/`
  rather than deleted, in case Minecraft ran on and was played.
- A server that will not stop for an update is left as it was, and started again
  once it does stop.
- Once it has started well there is no automatic way back. Restoring the backup
  made before the update loses whatever was built since.
- The Server updater extension is gone, as this does its job. If you added it
  before, remove it on the **Extensions** tab.
- Mods from CurseForge are updated too, with your key. Bedrock servers have
  their own Update button.
- A Paper server can start although a plugin failed to load, so read the console
  afterwards.
- A server made from a modpack found on Modrinth or CurseForge updates to a newer
  version of the pack. For CurseForge that takes your key, and one made from an
  uploaded pack file can't be told which pack it follows. When the author has a
  server pack, that is used. Files the author only lets people download are
  listed with links, for you to add; ones the server has already are kept.
  Files you added stay. A config file you changed stays, with the pack's copy
  beside it as `.new`. `server.properties` is not changed; if the pack asks for
  other settings they are written to `server.properties.new`. Worlds are left
  alone, apart from the pack's data packs and server settings inside them.
- A mod you removed from a modpack is left off when a newer version of the pack
  brings it again, unless you choose to add it. It is recognised by its name.
- CraftWarden never offers an older Minecraft than the server has.

## Invite players

Under **Invite players** on a server's **Players** page an admin turns on a link, types the address players
connect to, and sends the link on. The page needs no sign-in. It shows the
server's name, that address, the Minecraft version and the admin's notes, and
never players, the console or other servers. It carries the panel's own name and
logo.

- For a Fabric, NeoForge or Forge server it offers a `.mrpack`, which any
  launcher that imports Modrinth modpacks can open. The page lists some
  (Modrinth App, Prism Launcher, ATLauncher, GDLauncher and OneClient to start
  with); an admin can change the list, under **Settings**, **Invite pages**, for
  every server at once. The pack names the loader and the mods players need or may
  want; it links to them on Modrinth and contains no files. Mods that are not on
  Modrinth are listed on the page for players to get themselves.
- The pack is only handed out when the mods pass a check: each is for this
  Minecraft version and loader, nothing needed is missing, nothing is there
  twice and nothing is marked as incompatible, on Modrinth or in the jar's own
  `fabric.mod.json` or `neoforge.mods.toml`. Jars inside jars and Forge's
  `mods.toml` are not read.
- Players have to be able to reach the panel (see below); CraftWarden opens no
  ports on your router.
- Anyone who has the link can open it. Turn it off or replace it at any time.

## AI agents

An AI agent that speaks [MCP](https://modelcontextprotocol.io), such as Claude
Code, can manage servers. An admin makes a token on the **AI agents** page,
chooses what it can do and on which servers, and copies the setup text shown
there. The agent connects to `/mcp` on the panel's address:

```bash
claude mcp add --transport http craftwarden http://localhost:8080/mcp \
  --header "Authorization: Bearer cw_..."
```

The page also has the setup for Claude Desktop (through `mcp-remote`, which
needs Node.js), Cursor and other clients. The claude.ai website and phone app
can't connect: they need a public HTTPS address and a sign-in CraftWarden
doesn't offer.

**A token limits only what an agent does through CraftWarden.** An agent that
can read files or run commands on the computer CraftWarden runs on, as the same
user, can reach the servers' files without it. To hold an agent to its token,
run it on another computer or as another user.

| A token with | Lets the agent |
|---|---|
| view (always) | List servers, read their consoles, mods, backups and available updates, and check how well they run |
| control | Start, stop, restart, back up |
| command | Run any console command |
| content | Search for and add mods and plugins, and update servers |
| develop | Try plugins it writes on one test server, once [plugin development](PLUGINS.md#letting-an-ai-agent-try-its-plugin) is turned on. That is running its programs on this computer |

No token can delete or restore anything, force stop a server, change settings,
accounts or tokens, upload files or accept the EULA.

Players can write text an agent reads, such as chat, and use it to try to give
the agent orders. CraftWarden marks that text as untrusted, but **what protects
you is the token's permissions**: give a token only what you would let a player
do. `command` allows anything an operator can, including `op` and `stop`.
`content` installs programs that run on your computer, and updating restarts a
server.

- A token is shown once; only its SHA-256 is kept, in `data/panel/tokens.json`.
- It can expire. Revoking it stops it at once. Changing or deleting the account
  that made it does not, so check the page after removing an admin.
- Adding a mod and planning to add one are the same tool, so if your AI client
  asks before each tool, allowing `install_content` once or always also allows
  installing. The same goes for `apply_update`.
- Each token gets 60 tool calls a minute. What it changes is in the audit log
  under its name.
- A token works only at `/mcp`, and only in the `Authorization` header. Over
  plain HTTP from another computer it travels unencrypted.

## CraftWarden plugins

**CraftWarden plugins and the tools for making them are in beta** and are still
being worked on, so how they work can change.

A CraftWarden plugin is a separate program that adds a page and features to the
panel, for any type of server. It is not a mod or plugin inside Minecraft. An
admin adds one on a server's **Extensions** tab, where the panel calls them
extensions, and agrees to what it may do there.
It is installed on that server's network: the server alone, or all the worlds linked with it. [PLUGINS.md](PLUGINS.md) says how to write one.

**A plugin runs as the same user as CraftWarden** and can read any file that
user can, whatever permissions it lists. Add only ones you trust. One made for
this is [plugins/example](plugins/example), which greets players:
`./craftwarden plugin pack --out dist plugins/example`, then upload
`dist/example.cwplugin`.

To make your own, `craftwarden plugin new NAME` creates a working one, and
`craftwarden plugin check` and `pack` test and build it. An AI coding agent can
work from the `AGENTS.md` in the new folder.

### Discord bridge (beta)

A beta plugin for chat between Discord and the game, server events, and commands
for people you choose. To add it, open a server's or a network's **Extensions**
tab and press **Add** beside it. [Its README](plugins/discord) says how to set it up.

### World map (beta)

A beta plugin that shows a 3D map of a Java server's worlds in the browser,
drawn by [BlueMap](https://bluemap.bluecolored.de). Add it on the **Extensions**
tab too. It works with vanilla, Paper, Fabric, NeoForge and Forge, and needs no
mod and no open port. Only people with an account who may see the server can
open the map, until an admin turns on a link for anyone. It doesn't show where
players are. [Its README](plugins/bluemap) has the details.

## Worlds and maps

A Java server has a **World** tab. Before the server has a world, an admin can
import a map there.

- Search CurseForge's worlds and choose one. This needs your
  [CurseForge key](#curseforge). CraftWarden takes the file for the closest
  Minecraft version that isn't newer than the server's, checks it against
  CurseForge's SHA-1, and treats it like any uploaded world. Some authors only
  allow downloads on CurseForge's website: those have a link.
- A world of your own works too, as a `.zip` or a folder. So does one from
  another site. There is a link to
  [minecraftmaps.com](https://www.minecraftmaps.com) for the server's version; its
  terms don't allow programs to read it, so CraftWarden never contacts it.
- A map from an older Minecraft is converted when the server first starts. One
  from a newer version is refused.
- You choose which of the map's data packs come along. They run commands on the
  server. Datapacks you had already added stay.
- A map's command blocks run commands too. Up to Minecraft 1.21.8 you choose
  whether they run. Newer versions have no setting that stops them before the
  world starts, so they do run: import only a map you trust. An operator can turn
  them off in the game, with the game rule `commandBlocksEnabled`, later named
  `command_blocks_work`.
- If CraftWarden or the computer stops during an import, it is finished when
  CraftWarden starts again.
- A world that is there is never replaced. To import another, first delete its
  folder on the **Files** tab.
- Limits: 8 GB for the `.zip`, 32 GB unpacked and 100,000 files and folders. A `.zip` with
  links in it, or with paths that lead outside it, is refused.

## Completing commands

While you type at a server's console, a list above it shows what can come next,
and below that how the command goes on. **Tab** takes the first suggestion, the
arrow keys choose another, **Escape** closes the list, and on a phone you tap
one. Enter sends what is typed, unless you chose one with the arrow keys.

The commands come from the running server itself, so those of its mods and
plugins are among them. The first time someone types after a start, CraftWarden
asks Minecraft for `help`, and later for more about a command with many forms.
The console doesn't show this, but the server's own `logs/latest.log` does. What
you type for an argument is never part of it.

Names of items, blocks, creatures, effects and so on come from the server's own
files and its mods', so they fit the version. They are read from translations,
so a few suggested names are not real items.

What isn't completed:

- What comes after a Bukkit plugin's command on Paper, such as `/lp user …`.
  Paper doesn't tell; CraftWarden offers the players who are online there.
  Newer plugins that describe their commands to Minecraft are completed in full.
- Coordinates, numbers, text, NBT and what goes in the brackets of `@a[…]`.
- Names made on your server, such as teams, objectives, tags, warps and
  functions, and players who are not online.
- Items, blocks, creatures and game rules on Bedrock servers and before
  Minecraft 1.13.
- Bedrock commands that need cheats, while cheats are off.

## Players and logs

The panel at the left lists up to five servers and networks: the open one first,
then those in trouble, those running, and the rest. **Servers and networks**
shows all of them on cards with their players, memory and storage, below the
totals for this computer, and a **Needs attention** list when one has crashed,
its backups fail or it has to be restarted. A right click on a card, or its
button, starts, stops, restarts or deletes it. Deleting asks for the name, and
moves the files to `data/trash`; deleting a network does so with all its servers. **Help** holds short guides and the
credits, from `web/help.html`. On a phone all of this is under **Menu**.

A server's page has a bar with its parts: **Console**, **Players**, **Add-ons**
(mods or plugins, and datapacks), **Backups**, **World**, **Files**,
**Extensions** and **Settings**. On a phone the bar is at the bottom, with the
last four under **More**. **Start**, **Stop** and **Update** stay above it;
**Stop** and **Restart** ask first while someone is playing.

- **Players** lists who is online, has played, is an operator, is allowed or is
  banned. Whoever may look after players can kick, ban and allow them while the
  server runs, and whoever may also send commands can make operators. These are console commands, so Minecraft's own answer is in the
  console. Bedrock servers have no bans.
- **Earlier logs**, beside the live console, shows logs and crash reports,
  up to the last 1 MB of each, and finds text or problems in them. They hold what
  the console said, including chat and players' internet addresses, so only those who may read logs see them.

## Files

Admins, and members of a role with **Files**, have a **Files** tab for the server's folder: open, change, upload,
download, rename, move and delete files.

- Text files up to 1 MB open in the browser. A save is refused if the file was
  changed by something else since it was opened. Uploads can be up to 4 GB.
- Deleted and replaced files move to `data/trash/`. Changing a text file keeps no
  copy of the old one.
- While the server runs you can change settings files of plugins and mods and
  add files. Renaming and deleting, any world, `.jar` files and databases (`.db`,
  `.sqlite`) that are there, and files Minecraft writes itself, such as
  `server.properties` and `ops.json`, need it stopped. A plugin's other data files
  are not protected: it can write over your change, or you over its data.
- Links are shown but not followed, so nothing outside the server's folder can be
  reached. Deleting a link leaves what it points to.
- Files can hold passwords, so opening and downloading them is written to the
  audit log, along with every change. AI agents can't use this tab.

## Datapacks

A Java server has a **Datapacks** tab. An admin uploads a datapack as a `.zip`
with its `pack.mcmeta` at the top, or searches [Modrinth](https://modrinth.com)
for one: the left side lists what is in the world, the right side what can be
added. It can be disabled, enabled and removed while the server is stopped; one
turned off waits in the world's `datapacks.disabled` folder, where Minecraft
does not look. A running server takes a new pack in at its next start. A pack
from Modrinth must match its checksum and passes the same checks as an uploaded
one; what else it needs is listed, not added. Modrinth is asked about the packs
already there, by their checksums, to show their names. The pictures on this tab
and the Mods and Plugins tabs load from Modrinth in each visitor's browser, so
Modrinth sees their internet address. A pack turned off in the game with
`/datapack disable` stays off until it is turned on there.

## Accounts

| Role | Can |
|---|---|
| Viewer | See servers and their consoles |
| Operator | Also start, stop, restart, run console commands, read logs, look after players and back up |
| Admin | Everything, including settings, deleting and accounts |
| Only custom roles | Nothing by itself |

A **custom role**, made on the Accounts page, gives its members more on the
servers it names. It only adds to what an account's role already allows. For
each server an admin ticks what it allows:

| Tick | Lets a member |
|---|---|
| Access | See the server and its console |
| Start and stop | Start, stop and restart it |
| Console | Send commands, and make players operators |
| Logs | Read earlier logs and crash reports |
| Players | See who plays there, and kick, ban and allow them |
| Backups | Back up, restore, download and delete backups, and set plans |
| Schedule | Schedule restarts; with Console, commands too |
| Mods and plugins | Add, update and remove mods, plugins and datapacks |
| Files | Read and change every file in the server's folder |
| Settings | Name, picture and the everyday game settings |

**Files** and **Mods and plugins** let a person run programs on the computer
CraftWarden runs on, so give them only to people you trust like an admin.
**Backups** lets a member download all of a server's files, passwords in them
included.
Creating and deleting servers, the memory limit, JVM arguments, uploading,
networks' settings, backup destinations and accounts stay with admins. For a
network, a role counts only when it allows the same on each of its servers.

A role can have a **manager**: an account that chooses who is in it, and can't
change what it allows. A manager can add anyone, themself included. Roles are
kept in `data/panel/roles.json`. A role can require [two-step sign-in](#two-step-sign-in).

Passwords are 10 to 128 characters. Sign-ins last 30 days. Repeated wrong
passwords make the next try wait, up to 5 minutes; this applies to the account
and to the address. From the computer CraftWarden runs on, only the address
counts, so others guessing can't keep you out. Every change and failed sign-in
is recorded in the [audit log](#audit-log).

Locked out? Stop CraftWarden, then this prints a new password:

```bash
./craftwarden reset-password NAME        # add -data DIR if you use it
```

## Audit log

The **Audit log** page lists who did what and when across the whole panel:
sign-ins, changes, file reads and downloads, what AI agents and extensions did,
and what CraftWarden did by itself (scheduled restarts, commands and backups,
and starts after a crash). Admins see it, and the accounts an admin ticks on the
Accounts page; an account that may read it sees entries about every server.
What looks like a password is hidden, which can't catch every one a command may
carry. It is kept in `data/panel/audit.log` and `audit.log.1` to `.4`, about 5 MB
each; older entries are dropped. So that nobody can push entries out quickly, an
account that isn't an admin may make 300 changes and logged reads a minute, or
fill 300 KB of the log, or has 10 changes under way at once, then gets `429`.

## Two-step sign-in

Off until an account turns it on under **Account**: signing in then takes the
password and a six digit code from an authenticator app (TOTP), or one of ten
recovery codes that each work once. A custom role can require it, and gives its
members nothing until they have it. AI agent tokens are not affected.

A right password with a code still to come is noted in the audit log: if it
was not you, change that password.

Lost the phone and the codes? An admin can turn it off for that account on the
Accounts page. For the only admin, stop CraftWarden and run
`./craftwarden reset-password NAME`, which also turns it off. The key is kept in
`data/panel/users.json`, so anyone who can read that file can make the codes.
Codes go by the clock: keep the computer's right.

## Single sign-on

Off until an admin sets a provider up on the **Accounts** page: Microsoft,
Google, Infomaniak or another OpenID Connect provider. The page gives the steps
for each and the redirect address to register, which follows the address the
panel is open at.

It only signs in accounts that are on the Accounts page. Each person links their
own under **Account**, with their password; after that the sign-in page's button
for that provider signs them in. No email address is matched, so whoever
controls an address at a provider gets nothing by it. Passwords keep working, and
an account with two-step sign-in is still asked for its code. Each
address gets ten tries a minute to come back from a provider.

Which addresses work:

- **Google** needs `https` and a real domain name, such as `panel.example.com`.
  It refuses IP addresses and names like `server.local`. `http://localhost` works.
- **Microsoft** needs `https`, except for `http://localhost`.
- **Infomaniak** and others: use `https`.

The client secret is kept in `data/panel/signin.json`, readable only by
CraftWarden's user, and is never sent back to a browser. An admin can unlink an
account on the Accounts page. A new password, from the account, an admin or
`reset-password`, removes the links too, so link again after one. Unlinking
signs the account out on other devices.

## Branding

An admin can give the panel its own name, logo and sign-in background under
**Settings**, **Branding**. **Use the original** brings CraftWarden's back.

- Everyone who can open the panel's address sees all three, signed in or not.
- The page makes a picture smaller before it sends it. CraftWarden then decodes it
  and saves it anew, so only the pixels are kept: no location from a photo, and
  nothing hidden in the file. SVG files are not accepted.

## Settings

A server's **General** tab holds its name, memory and the common settings.
**Advanced** holds JVM arguments and every other line of `server.properties`,
with a search.

**Edit message**, on the General tab and in a network's settings, writes the MOTD:
the message under the name in Minecraft's server list. A preview draws it as the
game does, with colors, styles, blends, centering and ready-made messages.
Paper servers and networks show any color, and other Java servers Minecraft's 16.
A Bedrock server has one line and Bedrock's own colors. The worlds of a network
share the network's message, which starts as that of its first world. A running
network shows a new message or picture at once.

Saving while the server runs applies what Minecraft allows and says what needs a
restart:

- **Java 1.21.9 and later:** the server message, player limit, game mode,
  difficulty, whitelist, view and simulation distance, spawn protection, flight,
  idle timeout and similar settings take effect at once. CraftWarden uses
  Minecraft's Server Management Protocol for this. It turns it on at each start,
  listening on this computer only, with a new secret, and turns it off again when
  the server stops. If you have turned it on yourself, your settings are left
  alone and only the commands below are used.
- **Older Java versions:** whitelist, difficulty, game mode and idle timeout,
  through console commands.
- **Bedrock:** difficulty, player limit, cheats and the allowlist, through
  console commands.

The port, account checks, world seed, memory and JVM arguments always need a
restart.

Only admins can change JVM arguments. An admin can already run programs on this
computer by adding mods or plugins, and some JVM arguments, such as
`-javaagent`, do the same. CraftWarden refuses the ones that replace what Java
runs, override the memory limit, run a command when Java fails, or read more
options from a file. Options that take a value, such as
`--add-opens`, need the `--add-opens=VALUE` form.

## Open it from other devices

Create the first account first. Then start with a non-local `-addr` and one of
these:

| Option | Use it when |
|---|---|
| `-tls-cert FILE -tls-key FILE` | CraftWarden should serve HTTPS itself |
| `-behind-proxy` | A proxy on this computer provides HTTPS |
| `-insecure-http` | A home network you trust. Passwords travel unencrypted |

```bash
./craftwarden -addr 0.0.0.0:8080 -insecure-http
```

The panel opens under an IP address, `localhost`, or this computer's name (also
with `.local`). For any other name add `-host panel.example.com`, once per name.

With `-behind-proxy`, the proxy must connect from this computer, pass on the
`Host` header, and set `X-Forwarded-For` and `X-Forwarded-Proto`. Keep `-addr`
local, so nobody can go around the proxy.

To create the first account on a computer without a screen, forward the port with
`ssh -L 8080:localhost:8080 you@server` and open the setup link on your own.

## Port forwarding

**Settings > Port forwarding** lists every port that people outside your home
need, and opens it on your router when an admin presses **Open**. CraftWarden
never asks for the router's password: it uses UPnP, or NAT-PMP, with which many
home routers let programs in the home open ports. Where that is off or missing,
the page lists what to enter in the router by hand.

- It lists Java, Bedrock and Geyser ports, a network's one public port, the
  panel, and the ports of Simple Voice Chat, Plasmo Voice, BlueMap, Dynmap,
  squaremap and Votifier, read from their settings. The worlds behind a network
  are left out: players reach them through it. For any other mod, forward its
  port by hand.
- Nothing opens until it is asked for. A port is opened for an hour and renewed
  while CraftWarden runs, so it closes by itself once CraftWarden is gone. Some
  routers know no time limit; there it stays open until you press **Close**.
- When a server is deleted or gets another port, its old one is closed within a
  few minutes. The new one waits for you.
- Ports below 1024, remote consoles, a port a map or plugin shares with another
  server, and the usual ports of databases and remote
  desktops are refused, and so is the panel without HTTPS.
- A port the router already sends elsewhere is never taken over.
- **CGNAT** is when a provider shares one internet address among customers, so
  that no port can be opened. CraftWarden recognizes it from the router's own
  address. **Check for CGNAT** compares that with the address the internet sees,
  which it asks `checkip.amazonaws.com`, a service of Amazon, only when pressed.
  The page lists other ways in, such as [playit.gg](https://playit.gg).

## Files

```
data/servers/<id>/panel.json   panel settings
data/servers/<id>/files/       the Minecraft server: world, server.properties, …
data/servers/<id>/content.json where each mod or plugin came from, and the modpack
data/servers/<id>/making       there while a new server is made; one left halfway is
                               deleted when CraftWarden starts
data/servers/<id>/update.json  the update under way, if any
data/servers/<id>/importing/   a map on its way into the server, if any
data/servers/<id>/schedules.json restarts and commands at set times
data/servers/<id>/packlink.json the pack link's code, address and notes
data/uploads/                  modpacks and worlds waiting to be used
data/java/<version>/           downloaded Java
data/networks/<id>/plugins/    each CraftWarden plugin's settings for that network
data/networks/<id>/network.json  linked worlds: name, address, order, menu and message
data/networks/<id>/secret      what lets Velocity, and nothing else, into the worlds
data/networks/<id>/icon.png    its picture, if it was given one
data/networks/<id>/proxy/      Velocity's folder
data/plugins/<id>/             a CraftWarden plugin: its program and shared data
data/development/              plugins an AI agent is developing, while that is on
data/panel/                    accounts, sign-ins, the ports opened on the router, AI agents' tokens, the audit log, the CurseForge key, the launchers on invite pages, backup destinations and the SSH key for them
data/panel/branding/           the panel's own name, logo and sign-in background
data/backups/<id>/             backups: one .zip and one .json each, and copies.json, what was sent where
data/trash/                    deleted servers, and files replaced by a restore
```

Each feature has a folder under `internal/`, with its routes and its tests. The
top folder has `main.go` and the tests that cross features. Which feature may
use which is the table in `structure_test.go`, and a test keeps to it.

| Files | Feature |
|---|---|
| `main.go` | Startup and shutdown, and connecting the features: which knows which, and what the servers call on (`internal/server/hooks.go`) |
| `internal/webapi/` | What every route goes through: sign-in, permissions, size limits, live events, browser protection; setup, sign-in and account routes |
| `internal/auth/` | Accounts, passwords, sessions, AI agents' tokens, permissions, the audit log, slowing password guesses |
| `internal/branding/` | The panel's name, logo and sign-in background, checking the pictures, and the routes |
| `internal/system/` | What differs between systems: processes, disks, locks, files that survive a power cut |
| `internal/apierr/` | Errors a user can act on, with their HTTP status |
| `internal/server/` | The servers and their routes: the set of them (`manager.go`), one server's process and state, what the features ask of it (`ops.go`) and what it calls on them for (`hooks.go`), its events, swapping its files, its worlds, its picture, whether something else is running it; applying saved settings to a running server, and JVM arguments |
| `internal/platform/` | One file per server type: versions and installing; how each is started, what its console says, `server.properties`; Java, unpacking; the NeoForge and Forge installers |
| `internal/schedule/` | Restarts and commands at set times, and the routes |
| `internal/content/` | What is added to a server, and the routes: mods and plugins, matching them to what the sources offer; datapacks in its world; Geyser, which lets Bedrock players join Java servers |
| `internal/player/` | What a server's own lists say about its players, and its route |
| `internal/commands/` | Completing what is typed at the console: asking the server for its commands, reading how they are used, and the names of items and so on from its files |
| `internal/optimize/` | The Optimize button: what suits a server, given its mods, players, the computer and how it has been running |
| `internal/logs/` | Reading a server's logs and crash reports, and the routes |
| `internal/catalog/` | Where files come from: the Modrinth and CurseForge APIs and what they have in common, checked downloads, and the CurseForge key |
| `internal/modpack/` | Reading Modrinth and CurseForge modpacks, installing them, and their routes |
| `internal/backup/` | Backups, restoring, plans and destinations, saving while running, and their routes |
| `internal/update/` | Working out an update, carrying it out or undoing it, and its routes |
| `internal/packlink/` | The pack link: checking the mods, building the `.mrpack`, what a jar says about itself, routes |
| `internal/network/` | Linking worlds: joining and leaving, running and updating a network, its menu, message, picture and routes; reading an uploaded world; Velocity, the one way of linking there is |
| `internal/extension/`, `starter/` | CraftWarden plugins: what is installed, packages, their processes, calls, events, pages, routes, and development. The `plugin new`, `check` and `pack` commands, and what a new plugin starts with |
| `internal/mcp/` | The MCP tools for AI agents, those for developing plugins, and the token routes |
| `pluginkit/`, `plugins/` | For writing plugins in Go, and the plugins here |
| `bundled/` | Empty, except while `release.sh` puts the official plugins there for the panel to carry |
| `internal/fakes/`, `internal/paneltest/`, `internal/featuretest/` | For the tests: a pretend Minecraft, Bedrock server and mod loader installer, and the websites they come from; servers that run them and a panel to send requests to; using the features as a person would |
| `web/` | The interface: plain HTML, CSS and JavaScript, a script per feature |

The libraries are the official
[MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk),
[coder/websocket](https://github.com/coder/websocket) and
[rsc.io/qr](https://pkg.go.dev/rsc.io/qr); their licenses and
those of what they need are in `THIRD-PARTY-NOTICES.txt`, which releases include.

Run the tests with `go test -race ./...`. Pushing a tag such as `v0.2.0` builds
and publishes a release; `./release.sh v0.2.0` builds the same files into `dist/`. Each panel it builds carries the official plugins, about 3 MB more; one from a plain `go build` does not.

GitHub Actions tests each push to `main` on Linux. Each night it also tests the
`testing` branch on Windows and macOS and, if that passes and there is something
new, keeps builds of it for 14 days. Download them from the **Nightly** run under
the repository's **Actions** tab, or start one there with **Run workflow**.

## API (what a Rust version has to provide)

`web/` uses only this API, so a new backend can serve those files unchanged.
Bodies are JSON. Success is `200` with JSON or `204`; errors are
`{"error": "message"}` with a 4xx or 5xx status.

`web/` uses these; AI agents use `/mcp`, which is MCP over streamable HTTP
without sessions and takes a token instead of a cookie.

Every `/api/` request needs a signed-in session cookie, except `GET /api/session`,
the three `GET /api/branding` routes, `POST /api/setup`, the two `/api/login` routes and the two `/api/join/` routes of the
[pack link](#pack-link). Without one the answer is `401`; with an
account that lacks the permission it is `403`; too many wrong passwords is `429`,
and `503` means too many passwords are being checked at once.

| Permission | Viewer | Operator | Admin |
|---|---|---|---|
| view | yes | yes | yes |
| control, command, logs, players, backup | | yes | yes |
| content, restore, schedule, files, config, manage | | | yes |

An account with the role `none` has `view` and no server. Custom roles add
permissions on single servers: under `/api/servers/{id}` they count for that
server, under `/api/networks/{id}` when they are held on all of its servers,
and nowhere else. A server an account may not see is `404`.

| Request | Body → result |
|---|---|
| `GET /api/session` | → `{setupNeeded, user: {name, role, permissions, servers: {id: [permission]}, manages, twoStep, needsTwoStep: [role name]} or null}`; `servers` is what custom roles add, `manages` whether it chooses the members of one |
| `GET /api/branding` | → `{name, logo, background}`. The last two are stamps that change with the picture, `""` without one (public) |
| `PATCH /api/branding` | `{name}`, up to 32 characters, `""` for the original → like `GET` (manage) |
| `GET /api/branding/logo`, `/background` | The picture, a PNG or a JPEG; `404` without one (public) |
| `PUT /api/branding/logo` | The PNG itself as the body, up to 512 pixels on a side and 2 MB → like `GET /api/branding` (manage) |
| `PUT /api/branding/background` | The JPEG itself, up to 2560 pixels on a side and 8 MB → the same (manage) |
| `DELETE /api/branding/logo`, `/background` | Removes it → the same (manage) |
| `POST /api/setup` | `{code, name, password}`; creates the first admin and signs in |
| `POST /api/login` | `{name, password}` → 204 and a session, or `{challenge}` for an account with two-step sign-in |
| `GET /api/sso` | → `[{id, name}]`, the providers the sign-in page offers (no sign-in) |
| `POST /api/sso/start/{id}` | → `{url}` to go to at the provider, which comes back to `GET /api/sso/callback` (no sign-in) |
| `POST /api/sso/link/{id}` | `{password}` → `{url}`, to link your account; `DELETE` unlinks it |
| `GET /api/sso/settings` | → `{redirect, providers}`, without secrets (manage) |
| `PUT /api/sso/providers/{id}` | `{name, issuer, directory, clientId, clientSecret}`, an empty secret keeps the saved one; `DELETE` turns it off (manage) |
| `POST /api/login/code` | `{challenge, code}`, the second step, within 15 minutes; a code from the app or a recovery code |
| `POST /api/two-step` | `{password}` → `{secret, uri, qr}`, `qr` as rows of `0` and `1` (view) |
| `POST /api/two-step/confirm` | `{code}`; turns it on and ends other sessions → `{recovery: [code]}` (view) |
| `DELETE /api/two-step` | `{password, code}` (view) |
| `POST /api/logout` | view |
| `POST /api/password` | `{current, new}` (view); ends other sessions |
| `GET /api/users` | → `[{name, role}]` (manage) |
| `POST /api/users` | `{name, password, role}` → `{name, role}` (manage) |
| `PATCH /api/users/{name}` | `{role?, password?, audit?, twoStep?: false}` (manage); a role or password ends their sessions; `audit` allows the audit log |
| `DELETE /api/users/{name}` | (manage); the last admin can't be removed or demoted |
| `GET /api/roles` | → `{roles: [{id, name, manager, servers: {id: [column]}, members, twoStep?}], accounts: [name]}`; all roles for an admin, else those the account manages (view). A column is `access`, `power`, `console`, `logs`, `players`, `backups`, `schedule`, `mods`, `files` or `settings` |
| `POST /api/roles` | `{name, manager, servers, twoStep}` → the role (manage) |
| `PUT /api/roles/{role}` | The same (manage) |
| `DELETE /api/roles/{role}` | (manage) |
| `PUT /api/roles/{role}/members/{name}` | Adds an account (admin, or the role's manager) |
| `DELETE /api/roles/{role}/members/{name}` | Takes it out (the same) |
| `GET /api/audit?q=&user=&server=&before=` | → `{entries: [{time, user, kind, address, action, server, detail}], more}`, 100 entries, newest first; `before` is the `time` of the last one, for older (audit: admins and allowed accounts) |
| `GET /api/system` | → `{memoryMB, cores}`; 0 memory if unknown (view) |
| `GET /api/storage` | → `{servers: {id: MB}, measuring, freeMB, totalMB}`: the disk each server takes, measured when asked for and at most every 5 minutes; `measuring` says that more is coming, and `totalMB` is 0 if unknown (view) |
| `GET /api/kinds` | → `[{id, name, content, unavailable?}]`, the server types; `content` is `"plugins"`, `"mods"` or `""`, and `unavailable` says why this computer can't run one (view) |
| `GET /api/versions?kind={id}` | → `["26.4.1", …]`, newest first; without `kind`, vanilla (view) |
| `GET /api/servers` | → `[Server]` (view) |
| `GET /api/geyser/versions` | → like `/api/versions`, the Paper versions Geyser runs on (manage) |
| `POST /api/servers` | `{name, kind, version, memoryMB, geyser?}` → `Server`; without `kind`, vanilla; setup continues in the background; `geyser` adds Geyser and Floodgate after it, on Paper, Fabric or NeoForge (manage) |
| `POST /api/servers` with a modpack | `{name, memoryMB, pack: {uploadId}}` or `pack: {projectId, versionId}` in place of `kind` and `version` → `Server` (manage). A pack with `.jar` files Modrinth has not checked is only accepted by `uploadId`, after its warnings have been shown; otherwise `409` |
| `GET /api/port-forwarding` | → `{asked, found, how, router, gateway, computer, external, outside, way, problem, notice, items: [{id, server, name, kind, about, ports: [{port, protocol}], running, listening, blocked, warning, state, ours}]}`, as the router was when last asked. `way` is `good`, `direct`, `cgnat`, `double`, `differs`, `hidden` or `""`; `state` is `open`, `closed`, `taken` or `""` (manage) |
| `POST /api/port-forwarding/look` | Looks for the router again → the same (manage) |
| `POST /api/port-forwarding/outside` | Asks a service on the internet which address it sees → the same (manage) |
| `POST /api/port-forwarding/open` | `{id, ports}`, the ports as they were shown; `409` if they have changed since → the same (manage) |
| `POST /api/port-forwarding/close` | `{id}` → the same (manage) |
| `GET /api/curseforge` | → `{keySet}` (manage) |
| `PUT /api/curseforge` | `{key}`; checked with CurseForge, then saved → `{keySet}` (manage) |
| `DELETE /api/curseforge` | → `{keySet}` (manage) |
| `POST /api/modpacks/{uploadId}/files` | A blocked file itself as the body, up to 200 MB → the upload as above (manage) |
| `GET /api/modpacks/search?q=&offset=` | → `{hits: [{projectId, slug, name, description, author, downloads}], offset, limit, total}` (manage) |
| `GET /api/modpacks/{project}/versions` | → `[{versionId, version, versionType, minecraft, loaders, published}]`, newest first (manage) |
| `POST /api/modpacks/fetch` | `{projectId, versionId}`; downloads the pack → `{uploadId, name, kind, version, warnings, blocked: [{projectId, fileId, name, fileName, url, required, supplied}]}` (manage) |
| `POST /api/modpacks/upload` | The `.mrpack` or CurseForge `.zip` itself as the body, up to 500 MB → the same (manage). An upload not used within an hour is deleted |
| `PATCH /api/servers/{id}` | `{name, memoryMB}` (config; the memory limit: manage) |
| `PUT /api/servers/{id}/crash-restart` | `{enabled}`: whether it is started again after a crash (schedule) |
| `GET /api/servers/{id}/schedules` | → `{now, schedules: [{id, action, command?, time?, days?, everyMinutes?, warn?, enabled, next, last, problem, waiting}]}`. `now` is the computer's clock, `"15:04"`; `action` is `restart` or `command`; `days` counts from Sunday, 0, and is left out for every day (schedule) |
| `POST /api/servers/{id}/schedules` | `{action, command, time or everyMinutes, days, warn, enabled}` → `{id}`; `everyMinutes` has to divide a day evenly (schedule; a command also needs command) |
| `PUT /api/servers/{id}/schedules/{schedule}` | The same (schedule) |
| `DELETE /api/servers/{id}/schedules/{schedule}` | Removes it, and a restart of its that is waiting (schedule) |
| `GET /api/servers/{id}/icon` | The server's picture, a PNG; it is Minecraft's `server-icon.png`. `404` without one (view) |
| `PUT /api/servers/{id}/icon` | The PNG itself as the body, 64 by 64 pixels; Minecraft shows it from the next start (config) |
| `DELETE /api/servers/{id}/icon` | Removes it (config) |
| `DELETE /api/servers/{id}` | Moves it to the trash; must be stopped (manage) |
| `GET /api/servers/{id}/properties` | → `[{key, value}]`, without `management-server-secret` (config; without manage, only the everyday game settings) |
| `PATCH /api/servers/{id}/properties` | `[{key, value}]`, only the changed ones (config, limited the same way). 204 when the server isn't running; while it runs → `{applied: [key], restart: [key]}`, what is in effect already and what needs a restart |
| `GET /api/servers/{id}/jvm-args` | → `{args}`, the extra options Java is started with (manage) |
| `PUT /api/servers/{id}/jvm-args` | `{args}`, separated by spaces or new lines; used from the next start (manage) |
| `GET /api/servers/{id}/optimize?players=` | `players` is how many are expected at once → `{players, memory, speed, suggestions: [{title, why, memoryMB?, setting?: {key, value}, open?}], numbers}`; changes nothing. `memoryMB` and `setting` are what to send to the requests above to follow a suggestion. `409` for Bedrock (view) |
| `POST /api/servers/{id}/command` | `{command}` (command) |
| `POST /api/servers/{id}/{action}` | `install` (retry), `eula`, `start`, `stop`, `restart`, `kill` (`start`, `stop`, `restart`: control; others: manage) |
| `GET /api/servers/{id}/backups` | → `[{id, created, sizeMB, reason, version, kind, plans: [{id, name}], places: [{id, name}], waiting: [destination name]}]`, newest first; `reason` is `manual`, `schedule` or `update`; a place's `id` is `local` or a destination's (view) |
| `POST /api/servers/{id}/backups` | Starts a backup job (backup) |
| `POST /api/servers/{id}/backups/{backup}/restore?destination={id}` | Starts a restore job; the server must be stopped. Without `destination`, the copy on this computer. For another panel's backup add `panel`, `server` and `confirm=true` (restore; another panel's backup: manage) |
| `DELETE /api/servers/{id}/restore` | Cancels a restore that is still downloading (restore) |
| `DELETE /api/servers/{id}/backups/{backup}?destination={id}` | Deletes it from that place; without `destination`, from this computer (restore) |
| `GET /api/servers/{id}/backups/{backup}/file` | The zip on this computer (restore) |
| `GET /api/servers/{id}/backup-plans` | → `[{id, name, destination, destinationName, everyHours, keep, enabled, lastGood, next, problem, since, waiting, backups}]`; `backups` is how many would go if the plan's backups were deleted with it (view) |
| `POST /api/servers/{id}/backup-plans` | `{name, destination, everyHours, keep, enabled?}` → `{id}` (restore) |
| `PUT /api/servers/{id}/backup-plans/{plan}` | The same (restore) |
| `DELETE /api/servers/{id}/backup-plans/{plan}?backups=delete` | Its backups stay unless `backups=delete` (restore) |
| `POST /api/servers/{id}/backup-plans/{plan}/run` | Backs up for that plan now (backup) |
| `GET /api/servers/{id}/backup-schedule` | → `{everyHours, keep}` of the plan `scheduled`; 0 hours is off (restore) |
| `PUT /api/servers/{id}/backup-schedule` | `{everyHours, keep}`; makes or changes that plan (restore) |
| `GET /api/backup-destinations` | → `[{id, name, type, path, marker}]`, and for `type: "ssh"` also `host`, `port`, `user`, `hostKey` (manage) |
| `POST /api/backup-destinations` | `{name, type: "folder", path}`, or `{name, type: "ssh", host, port, user, hostKey, path}` → the destination (manage) |
| `PUT /api/backup-destinations/{destination}` | The same (manage) |
| `GET /api/backup-ssh/key` | → `{publicKey}`, the line for the other computer's `authorized_keys` (manage) |
| `POST /api/backup-ssh/host-key` | `{host, port}` → `{hostKey, fingerprint}`, what the computer there identifies itself with, to accept (manage) |
| `DELETE /api/backup-destinations/{destination}` | `409` while a plan uses it; what is in it stays (manage) |
| `POST /api/backup-destinations/{destination}/test` | Checks that it is there and writable (manage) |
| `GET /api/backup-destinations/{destination}/backups` | → `[{panel, server, name, backup}]`, the copies there that this panel has no record of (manage) |
| `GET /api/servers/{id}/bedrock-update` | → `{current, latest, newer}`, Bedrock only (manage) |
| `POST /api/servers/{id}/bedrock-update` | Starts an update job: backup, then the newest version; the server must be stopped (manage) |
| `GET /api/events?server={id}` | Server-sent events, below (view) |
| `GET /api/tokens` | → `[{id, name, permissions, allServers, servers, created, expires, lastUsed}]` (manage) |
| `POST /api/tokens` | `{name, permissions, allServers, servers, expiresDays}` → the same with `token`, which is never shown again (manage). `view` is always included; `manage` is refused. 0 days means no end |
| `DELETE /api/tokens/{id}` | Revokes it (manage) |
| `GET /api/plugins/development` | → `{on, token, agent, server, folder, askEveryTime, expires, plugins: [{plugin, name, state, problem, version, file, sha256, permissions, granted}]}` (manage). `state` is `waiting for approval`, `starting`, `running`, `crashed` or `off` |
| `PUT /api/plugins/development` | `{token, server, folder, askEveryTime}`: turns [plugin development](PLUGINS.md#letting-an-ai-agent-try-its-plugin) on for 8 hours. `token` is the id of one with `develop` (manage) |
| `DELETE /api/plugins/development` | Turns it off and removes its plugins (manage) |
| `POST /api/plugins/development/approvals/{plugin}` | `{allow, sha256}`: answers the build that waits, `409` if it is no longer that one (manage) |

Events: `servers` carries `[Server]` whenever anything changes. `plugins` carries
the chosen server's [CraftWarden plugins](#craftwarden-plugins). `log` carries
`["line", …]` for the chosen server, starting with its recent history. `icons` carries
`{servers: {id: stamp}, networks: {id: stamp}}`: which have a picture, with a
stamp that changes when it does. `access` carries what custom roles give the account,
`{id: [permission]}`.

`Server`: `id, network, name, kind, version, build, memoryMB, port, protocol, state, message, job,
eula, needsRestart, players, maxPlayers, startedAt, cpu, usedMB, bedrockPort, backupWarning, crashRestart, restartAt`. `state` is one
of `installing, failed, stopped, starting, running, stopping, crashed`. `cpu` is
a percentage of one core. `build` is the Paper build or the Fabric, NeoForge or Forge version. `protocol`
is `tcp`, or `udp` for Bedrock, whose `memoryMB` is 0.
`job` is slow work in progress, `{kind, step, progress}`, or `null`. While an
`update` job tries the new version, `stop` or `kill` gives the update up. A server
that crashed and is about to be started again has the time in `restartAt`, and
`stop` keeps it off. A server runs one job at a time and answers `409` to a second; a failed job leaves its
reason in `message`.

### Updates

| Request | Body → result |
|---|---|
| `GET /api/servers/{id}/updates` | → `{current, minecraft: [versions], loader, content, pack}` (content). `minecraft` lists newer versions, `loader` a newer loader build, `content` counts newer mods; `pack` is `{name, version, versions}` for a server made from a Modrinth modpack, else `null` |
| `POST /api/servers/{id}/updates/check` | `{version}` or `{packVersionId}` → `{checkId, version, items: [{file, name, status, newVersion, unknown, note, neededBy}], warnings}` (content); changes nothing. `status` is `ready`, `unchanged`, `missing`, `added` or `removed` |
| `POST /api/servers/{id}/updates` | `{checkId, disable: [file], keep: [file]}`; starts the job (content). Every `missing` file has to be in `disable`, or in `keep` if it is `unknown`. A check older than an hour, or made before the files changed, gets `409` |

### Bedrock players

The Bedrock players switch on the General tab is these two requests. It works on Paper
1.20.5 and later, and on Fabric and NeoForge only with the Minecraft version
Geyser currently speaks. The server must be stopped to change it.

| Request | Body → result |
|---|---|
| `GET /api/servers/{id}/geyser` | → `{available, reason, enabled, port, alsoInstalls}`; `port` is `null` while off (content) |
| `PUT /api/servers/{id}/geyser` | `{enabled}` → the same; turning it on starts a job that downloads what is needed (content) |

### CraftWarden plugins

All need `manage` unless noted. `{plugin}` is the plugin's id.

| Request | Body → result |
|---|---|
| `GET /api/plugins` | → `[{id, name, version, description, author, permissions, state, problem, servers: [{id, name}]}]`, the programs stored here |
| `GET /api/plugins/official` | → `[{id, name, version, description, sha256, problem}]`, those that come with CraftWarden; `problem` says why this build can't add one, and is left out if it can |
| `POST /api/plugins/fetch` | `{id}`; makes an official one ready to add, from the panel itself or else from its release → as `upload` |
| `POST /api/plugins/upload` | The `.cwplugin` file itself as the body → `{uploadId, id, name, version, description, author, permissions, affects}`; `affects` are the servers that have it, and `replaces` is `{name, version}` of the stored program with that id, or `null` |
| `POST /api/plugins` | `{uploadId}`; stores or updates the program |
| `GET /api/plugins/{plugin}/log` | → `["line", …]` |
| `GET /api/servers/{id}/plugins` | → `[{plugin, name, version, enabled, state, problem, permissions, page: {name, needs} or null, changed}]` (view); without `manage`, only those with a page the account may open. `state` is `running`, `starting`, `off`, `approval` or `failed` |
| `POST /api/servers/{id}/plugins` | `{plugin, permissions}`; adds it, or agrees to what a new version asks for. `permissions` is the list the admin was shown; anything else gets `409` |
| `PATCH /api/servers/{id}/plugins/{plugin}` | `{enabled}` |
| `DELETE /api/servers/{id}/plugins/{plugin}` | Removes it from this server's network |
| `GET /api/servers/{id}/plugins/{plugin}/page?view=` | → a [page](PLUGINS.md#pages) (the permission `page.needs` names) |
| `GET /api/servers/{id}/plugins/{plugin}/site` | → `{url, link}`, the web pages it shows for this server. `url` works for this sign-in only; `link` works for anyone, and is empty while there is none or without `manage` (the permission `page.needs` names) |
| `PUT /api/servers/{id}/plugins/{plugin}/site` | `{shared}`; turns the link for anyone on or off. On again makes a new link |
| `GET /site/{code}/…` | One of those pages, without a sign-in for the link |
| `POST /api/servers/{id}/plugins/{plugin}/actions/{action}` | `{values, view?}` → `{notice?, page?, error?}` (the permission `plugin.json` names for the action) |

The event stream also sends `plugins`, the same list as
`GET /api/servers/{id}/plugins`, when it or a plugin's page changes.

### Datapacks

Java servers only; Bedrock answers `409`.

| Request | Body → result |
|---|---|
| `GET /api/servers/{id}/datapacks` | → `[{name, enabled, folder, description, projectId, title, version, icon?}]`, the packs in the world (view). The last four are what Modrinth says of a file it knows, else empty |
| `GET /api/servers/{id}/datapacks/search?q=&offset=` | → as the search for mods, for datapacks on Modrinth (content) |
| `POST /api/servers/{id}/datapacks/plan` | `{projectId, versionId?}` → `{projectId, versionId, name, version, versionType, file, size, warnings}` (content); changes nothing |
| `POST /api/servers/{id}/datapacks` | `{projectId, versionId}`; starts a job that adds that version, turned on (content) |
| `POST /api/servers/{id}/datapacks/upload?name=` | The `.zip` itself as the body; adds it, turned on (manage) |
| `PATCH /api/servers/{id}/datapacks/{name}` | `{enabled}`; the server must be stopped (content) |
| `DELETE /api/servers/{id}/datapacks/{name}?enabled=` | `enabled` says which of the two folders it is in. Moves it to `data/trash`; the server must be stopped (content) |
| `GET /api/servers/{id}/world` | → `{folder, exists, name, version, blocked, canStopCommandBlocks}`; `blocked` says why no map can be imported (view) |
| `POST /api/servers/{id}/world` | `{uploadId, world, skipPacks, commandBlocks}`, from a world upload; stopped, and with no world yet. Without `commandBlocks` it is refused where nothing can stop them (manage) |
| `GET /api/servers/{id}/players` | → `{onlyAllowed, bans, players: [{name, online, operator, allowed, banned, reason, lastSeen, former}], more, unread}`; `former` is an account whose name someone else has now, `unread` the lists that couldn't be read whole (players) |
| `POST /api/servers/{id}/players` | `{action, name}`: `allow`, `disallow`, `kick`, `ban`, `unban`, `op` or `deop` one player, sent as a console command (players; `op` and `deop` also command) |
| `GET /api/servers/{id}/completions?text=` | `text` is what was typed, up to a space → `{ready, items, usage}`: what can come next, and how the command goes on; `ready` is false while the server hasn't answered (command) |
| `GET /api/servers/{id}/logs` | → `[{name, crash, size, modified}]`, newest first (logs) |
| `GET /api/servers/{id}/logs/text?name=` | A `name` from that list → `{text, cut}`; `cut` if the start is left out (logs) |
| `GET /api/servers/{id}/files?path=` | → `{path, entries: [{name, kind, size, modified}], more}`; `kind` is `folder`, `file`, `link` or `other` (files) |
| `GET /api/servers/{id}/files/text?path=` | → `{text, version}` (files) |
| `PUT /api/servers/{id}/files/text` | `{path, text, version}` → `{version}`; the `version` that was read, or `""` for a new file (files) |
| `GET /api/servers/{id}/files/download?path=` | The file (files) |
| `POST /api/servers/{id}/files/upload?path=&replace=` | The file as the body (files) |
| `POST /api/servers/{id}/files/folder` | `{path}` (files) |
| `PATCH /api/servers/{id}/files` | `{from, to}`; stopped (files) |
| `DELETE /api/servers/{id}/files?path=` | Moves it to `data/trash`; stopped (files) |

### Networks

A network has the permissions of its worlds: a `view` account sees the worlds it
may see, and changing one takes the permission on every world.

| Request | Body → result |
|---|---|
| `GET /api/networks` | → `[Network]` (view) |
| `POST /api/networks` | `{name, world: {name, kind, version, memoryMB, eula}}` → the first world, a server (manage) |
| `PATCH /api/networks/{id}` | `{name?, port?, order?}`; `order` lists every world, the starting one first (manage) |
| `POST /api/networks/{id}/start`, `…/stop`, `…/restart` | Starts every world and then Velocity, stops them all, or both in turn (control) |
| `DELETE /api/networks/{id}` | Moves every server of it to the trash; must be stopped (manage) |
| `GET /api/networks/{id}/console` | → Velocity's `["line", …]` (view on every world) |
| `POST /api/networks/{id}/velocity` | Gets the newest Velocity, keeping the old one if it does not start (manage) |
| `POST /api/networks/{id}/secret` | Makes a new secret; everything must be stopped. It is never returned (manage) |
| `GET /api/networks/{id}/join?server=` | → `{problem, changes, shared, both, joining}`: what adding that server would do, with plugin ids (manage) |
| `POST /api/networks/{id}/worlds` | `{server}`, `{create: {name, kind, memoryMB, eula}}` or `{upload: {uploadId, world, name, kind, memoryMB, eula, skipPacks}}`, with `agreed` (ids of the network's plugins) and `plugins` (`{id: "add" or "aside"}`) (manage) |
| `GET /api/networks/{id}/icon` | The picture the network was given, a PNG; `404` without one (view) |
| `PUT /api/networks/{id}/icon` | The PNG itself as the body, square, 64 to 512 pixels (manage) |
| `DELETE /api/networks/{id}/icon` | Removes it (manage) |
| `PATCH /api/networks/{id}/worlds/{server}` | `{short?, title?, icon?}` (manage) |
| `DELETE /api/networks/{id}/worlds/{server}?copy=a,b&files=delete` | Removes a world, copying those plugins to it. With `files=delete` it is then moved to the trash (manage) |
| `PUT /api/networks/{id}/motd` | `{motd}`, one or two lines with `§` codes, or `""` for the network's name → `{shown}`: whether players see it already (manage) |
| `PUT /api/networks/{id}/menu` | `{enabled, title, text}`; reaches players when the worlds restart (manage) |
| `POST /api/networks/{id}/updates/check` | `{version?}` → `{version, current, worlds: [{server, name, checkId, items, warnings, error}], holding}`; without `version`, the newest every world is ready for (content) |
| `POST /api/networks/{id}/updates` | `{version, worlds: [{server, disable, keep}]}`; updates every world or none (content) |
| `GET /api/menu-icons` | → the icon names (view) |
| `GET /api/worlds/search?q=&version=&offset=` | CurseForge's worlds, for one Minecraft version or any → `{hits: [{projectId, name, description, author, downloads, page, byHand}], offset, total}`; `409` without a key (manage) |
| `POST /api/servers/{id}/world/fetch` | `{projectId}`: downloads that world's file for the server's version → as a world upload (manage) |
| `POST /api/world-uploads` | A world's `.zip` as the body → `{uploadId, size, worlds: [{path, name, version, dataPacks, owner}]}` (manage) |
| `POST /api/world-uploads/folder` | → `{uploadId}`, for a folder sent file by file (manage) |
| `POST /api/world-uploads/{upload}/files?path=` | One file of it as the body (manage) |
| `POST /api/world-uploads/{upload}/done` | → as the `.zip` upload (manage) |
| `POST /api/server-imports` | A server's `.zip` or `.tar.gz` as the body → `{uploadId, size, name, kind, version, whole, notes}`; `kind` and `version` are empty where its files don't say (manage) |
| `POST /api/server-imports/folder` | → `{uploadId}`; its files go to `/api/world-uploads/{upload}/files?path=` (manage) |
| `POST /api/server-imports/{upload}/done` | → as the archive (manage) |
| `POST /api/server-imports/look` | `{path}`, a folder on the computer CraftWarden runs on → `[{path, name, kind, version, running, problem}]`, the servers in it; empty for a world or an archive (manage); changes nothing |
| `POST /api/server-imports/copy` | `{path}`, one server's folder or archive on that computer; starts copying it → as below (manage) |
| `POST /api/server-imports/all` | `{servers: [{path, name, kind, version}], memoryMB}`; starts copying and creating them, one after another → as below (manage) |
| `GET /api/server-imports` | → `{id, running, create, servers: [{path, name, state, done, total, error, server, found}]}`, what is being copied or was last, or `204`. `done` and `total` are bytes, `server` the id of what was created, and `found` as the archive's answer (manage) |
| `DELETE /api/server-imports` | Stops that, keeping what was created, or forgets the last one (manage) |
| `POST /api/servers` with an imported server | `{name, version, memoryMB, import: {uploadId}}`, and `kind` if it was empty → `Server` (manage) |

`Network` is `{id, name, version, port, state, step, message, worlds, players,
memoryMB, cantLink, menu, motd, menuAvailable, proxy, group}`; each of `worlds` is `{server,
name, title, short, icon, kind, state, players, memoryMB, warnings}`. A server
on its own is a network of one. The event stream also sends `networks`.

### Mods and plugins

Searching, planning and installing take a source, `modrinth` or `curseforge`:
`source=` in the address of `GET` requests (including the modpack search and
versions) and of the upload, and `"source"` in a `POST` body (including `fetch`
and `pack`). Without it, Modrinth. `curseforge` without a key answers `409`.
Plan items add `source`, `blocked` and `url`; updates and installed files say
their `source`. `POST …/content` installs what is not blocked.
`POST …/content/upload?source=curseforge&projectId=&versionId=` takes a blocked
file and accepts only that file (manage).

Only for server types whose `content` is `"mods"` or `"plugins"`; others answer
`409`. `{file}` is the `.jar`'s name, also while it is turned off.

| Request | Body → result |
|---|---|
| `GET /api/servers/{id}/content` | → `[{file, name, projectId, versionId, version, enabled, source, pack, optional, side: {client, server}, requiredBy, icon?}]` (view). `icon` is a picture on Modrinth's server, the only other site the pages load anything from. `source` is `"modrinth"`, `"upload"`, `"modpack"` or `"hand"`; `pack` says a modpack added it |
| `GET /api/servers/{id}/content/search?q=&offset=` | → `{hits: [{projectId, slug, name, description, author, downloads, side, icon?}], offset, limit, total}` (content) |
| `GET /api/servers/{id}/content/updates` | → `[{file, name, projectId, versionId, version, versionType}]` (content) |
| `POST /api/servers/{id}/content/plan` | `{projectId, versionId?}` → `{items: [{projectId, versionId, name, version, versionType, file, size, replaces, dependency}], conflicts, warnings, needsStop}` (content); changes nothing |
| `POST /api/servers/{id}/content` | `{projectId, versionId?, shown}`; starts a job that installs it and what it needs, or updates it. `shown` is every `versionId` in the plan the user saw; if the plan has changed since, the answer is `409` (content) |
| `PATCH /api/servers/{id}/content/{file}` | `{enabled, force?}`; the server must be stopped (content) |
| `DELETE /api/servers/{id}/content/{file}?force=` | Moves it to the trash; the server must be stopped (content) |
| `POST /api/servers/{id}/content/upload?name=x.jar` | The file itself as the body, up to 200 MB (manage) |

`force` turns off or removes a file that others need; without it the answer is
`409`, and `requiredBy` says which.

### Pack link

| Request | Body → result |
|---|---|
| `GET /api/servers/{id}/pack-link` | → `{enabled, address, notes, url, problems, warnings}` (manage); `url` is the page's path, `""` before the first save |
| `PUT /api/servers/{id}/pack-link` | `{enabled, address, notes}` → the same (manage) |
| `POST /api/servers/{id}/pack-link/reset` | → the same, with a new code; the old link stops working (manage) |
| `GET /api/join/{code}` | → `{name, address, minecraft, loader, loaderVersion, notes, pack, updating, manual: [{name, version, url?}], launchers: [{name, url, steps}]}`. No sign-in |
| `GET /api/join/{code}/pack.mrpack` | The pack; `503` while the mods don't pass the check. No sign-in |
| `GET /api/launchers` | → `{launchers: [{name, url, steps}], changed}` (manage) |
| `PUT /api/launchers` | `{launchers}` → the same; `url` must start `https://` or be `""`; at most 30 (manage) |
| `DELETE /api/launchers` | → the same, back to the usual list (manage) |

A wrong or turned off code is `404`. Each address gets 60 requests a minute to
the two open routes, then `429`. The page itself is `/join/{code}`.
