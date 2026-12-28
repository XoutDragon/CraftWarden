# World map (beta)

**This plugin is in beta.** Expect bugs and missing features.

A CraftWarden plugin: a 3D map of your worlds in the browser, drawn by
[BlueMap](https://bluemap.bluecolored.de). It works with vanilla, Paper, Fabric,
NeoForge and Forge. Bedrock worlds are stored in another way, which BlueMap can't read.

## Set it up

1. Open the server's **Extensions** tab and press **Add** beside **World map
   (beta)**.
2. Read what it says about the download and accept it, if you agree. BlueMap
   takes Minecraft's textures from Minecraft's own program, which it downloads
   from Mojang. Nothing is downloaded or drawn before that. It is asked once for
   the whole panel.
3. Turn on **Draw a map**, choose the worlds and the area, and press **Save**.

## Who can see it

People with an account who may see the server. In a network of linked worlds,
that means every world of it.

**Anyone with the link can see it**, under the map, makes a link that needs no
account. A map shows every base, so ask your players first. Turning it off ends
the link for good; turning it on again makes a new one. The link only works where the panel itself can be reached.

## What it costs

- **Disk.** 200 by 200 blocks took 14 MB in a test. Everything a busy server has explored can take many gigabytes. Drawing
  stops while less than 2 GB is free.
- **Processor.** The first drawing of a large area takes hours. After that only
  what changed is drawn. One server is drawn at a time, at low priority, and not
  during an update or restore of it.
- **Memory.** 2 GB while drawing, more with **Fastest**.
- **Downloads.** BlueMap (checked against a fixed checksum), Java 25 if the
  computer has none, and about 40 MB from Mojang for each Minecraft version.

## Good to know

- It doesn't show where players are. BlueMap reads the saved world, not the
  running game, so new buildings appear after the game saves and the next
  drawing.
- It only reads the world. It adds nothing to the Minecraft server, sends BlueMap's
  authors no statistics, and opens no port.
- Leaving out a world, or choosing a smaller area or another middle, hides the
  map at once. It comes back without what you left out. After a change of area it
  is drawn anew.
- Turning the map off keeps its files for 30 days, so that turning it on again
  is quick. **Delete the map** removes them at once.
- The mods' own blocks are drawn too, from the server's `mods` folder.
- If you already use BlueMap as a mod or plugin on the server, that one goes on
  working beside this one.
