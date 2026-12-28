# Discord bridge (beta)

**This plugin is in beta.** Expect bugs and missing features.

A CraftWarden plugin: chat between Discord and the game, server events in a
Discord channel, and commands for people you choose. It works with every type of
server, and no port has to be opened.

## Set it up

1. In the panel, open the server's **Settings**, choose **Add a plugin**, and
   pick **Discord bridge (beta)** (or upload `discord.cwplugin`). A **Discord** tab
   appears on the server.
2. Open <https://discord.com/developers/applications> and press **New
   Application**.
3. On its **Installation** page, set **Install Link** to **None** and save. On
   its **Bot** page, turn off **Public Bot** and turn on **Message Content
   Intent**. Then press **Reset Token** and copy the token. A public bot can be
   added by strangers, whose channels would then show in your list.
4. In the Discord tab, paste the token and press **Connect**. Paste it nowhere
   else: anyone who has it controls the bot.
5. Follow **Invite the bot to your Discord server**, then pick the channel and
   press **Save**.
6. To allow commands, open **People** and add each person's Discord user ID
   (Discord → Settings → Advanced → Developer Mode, then right-click the person →
   **Copy User ID**). No one is on the list to begin with.

## What it does

- **Events.** Chat, joins, leaves, moves between linked worlds, deaths, advancements, start, stop and crash
  are on; backup and update results can be turned on. Each has its own message
  and can have its own channel.
- **Your own events.** **Events → Add an event** shows recent console lines.
  Pick one and the changing parts become placeholders, such as
  `{player} lost connection: {reason}`. An added event sends at most one message
  a second.
- **Commands.** `/status`, `/players`, `/start`, `/stop` and `/restart`, in a
  linked channel. Who started or stopped a server is in the audit log.
- **Into the game.** Messages in the linked channel show as `[Discord] name:
  text`, up to 256 characters.

Bedrock servers print no chat, deaths or advancements, so those aren't sent from
them. Messages from Discord still reach their players.

## Safety

- Commands are allowed by Discord user ID and by channel, never by name or role.
  The bridge can start, stop and restart servers and show text to players. It
  has no permission to run console commands.
- Messages to Discord can't ping anyone, and names and chat are shown as plain
  text.
- Added events don't match what players type unless you turn that on. Lines from
  chat, `/me`, `/say` and commands are recognised. A mod or Paper plugin that
  writes chat in an unusual way may not be, so a pattern has to begin with words
  from the line (a letter or number) or with `{player}`.
- The token is kept in CraftWarden's data folder, as part of the network's
  settings, and is never shown again.
