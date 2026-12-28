#!/usr/bin/env python3
"""Draws the pixel pictures in web/art and web/icon.svg. Run it in the top folder.

All of them are CraftWarden's own: nothing here comes from Minecraft's files or
from another project's logo.
"""
import random

COLOURS = {
    # stone, ink and paper
    "k": "#1b1b1f", "K": "#34343b", "d": "#4b4b52", "m": "#6e6e76", "M": "#8f8f97", "l": "#b7b7be", "w": "#e9e9ea", "W": "#ffffff",
    # wood and leather
    "b": "#4a2f1a", "B": "#6b4526", "t": "#8f6237", "T": "#b58350", "y": "#d8ab72", "Y": "#efd3a2",
    # water and sky
    "1": "#12305f", "2": "#1c4a8f", "3": "#2a68c0", "4": "#4b8fe0", "5": "#8cc4f5", "6": "#d8f0ff",
    # plants and sand
    "g": "#1f5a24", "G": "#2f7d32", "h": "#4ba04a", "H": "#79c464", "s": "#d9c483",
    # fire and gold
    "r": "#7c1f1a", "R": "#c23b22", "o": "#e0701e", "O": "#f59e2f", "a": "#ffd55a",
}

PICTURES = {
    # Plain Minecraft: a workbench with a grid on top.
    "vanilla": """
................
.yyyyyyyyyyyyyy.
.yTTbTTTbTTTbTy.
.yTTbTTTbTTTbTy.
.ybbbbbbbbbbbby.
.yTTbTTTbTTTbTy.
.bbbbbbbbbbbbbb.
.tTTTtttttTTTtt.
.tMMTtBBBtTmmtt.
.tMmBtBYBtTmBtt.
.tTBTtBYBttBTtt.
.tTBTtBBBttBTtt.
.tTBTttttttBTtt.
.BttttBBBttttBB.
.bbbbbbbbbbbbbb.
................""",
    # Paper: a written sheet with a folded corner.
    "paper": """
................
...wwwwwwww.....
...wWWWWWWwl....
...wWWWWWWwll...
...wW3333WwMMl..
...wWWWWWWWWWl..
...wW333333WWl..
...wWWWWWWWWWl..
...wW33333WWWl..
...wWWWWWWWWWl..
...wW333333WWl..
...wWWWWWWWWWl..
...wW333WWRRWl..
...wWWWWWWRRWl..
...llllllllllM..
................""",
    # Fabric: a roll of cloth.
    "fabric": """
................
...bbbbbbbbb....
..bYYYYYYYYYb...
.bYyTyYYyYyyYb..
.bYTbTYyYyYyYyb.
.bYyTyYYyYyyYyb.
..bYYYYYYYYYYyb.
...byYyYyYyYyyb.
...bYyYyYyYyYyb.
...byYyYyYyYyyb.
...bYyYyYyYyYyb.
...byYyYyYyYyyb.
...bTyTyTyTyTyb.
...btTbtTbtTbtb.
....b..b..b..b..
................""",
    # NeoForge: hot metal on an anvil.
    "neoforge": """
................
.......a........
....a..O...a....
.....aOaO.......
...oOOaaOOOo....
...oOaaaaaOo....
.MllllllllllllM.
.mMMMMMMMMMMMMm.
..dmmmmmmmmmmd..
....dMMMMMMd....
.....dmmmmd.....
.....dmmmmd.....
....dMMMMMMd....
..dMMMMMMMMMMd..
..dddddddddddd..
................""",
    # Forge: a hammer over a dark anvil.
    "forge": """
................
..MMMMM.........
..MllmMbt.......
..MllmMttbt.....
..MMMMM..ttbt...
...........tt...
.mMMMMMMMMMMMMm.
.dmmmmmmmmmmmmd.
..KddddddddddK..
....KmmmmmmK....
.....KddddK.....
.....KddddK.....
....KmmmmmmK....
..KmmmmmmmmmmK..
..KKKKKKKKKKKK..
................""",
    # Bedrock Edition: a phone with a world on it.
    "bedrock": """
................
....kkkkkkkk....
...kKKKkkKKKk...
...k55555555k...
...k56655555k...
...k55555aa5k...
...k55555aa5k...
...k5HH55555k...
...kHhhHH55Hk...
...khhhhhHHhk...
...ktttthhhhk...
...ktBttttttk...
...ktttttBttk...
...kKKKmmKKKk...
....kkkkkkkk....
................""",
    # Geyser and Floodgate: a jet of water from the rocks.
    "geyser": """
.....66..66.....
...66556655666..
..655655655556..
...55.5566.55...
..5...5665...5..
......5665......
......4665......
......4665......
......4665......
......4655......
.....44654......
.....446544.....
...mM446544Mm...
..mMMm4444mMMm..
.dmmMmddddmMmmd.
.dddddddddddddd.""",
    # A modpack: a crate of things.
    "pack": """
................
....H......4....
...HhH..a.454...
...hGh.aOa.4....
.bbbbbbbbbbbbbb.
.bTTTTTTTTTTTTb.
.bTyyyyyyyyyyTb.
.bbbbbbbbbbbbbb.
.btTttttttttTtb.
.btTtttaattttTb.
.btTtttaOttttTb.
.bbbbbbOObbbbbb.
.btTttttttttTtb.
.btTttttttttTtb.
.bbbbbbbbbbbbbb.
................""",
    # A folder of a server's files.
    "folder": """
................
................
.bbbbbb.........
bTyyyyTb........
bTttttttbbbbbbb.
bTttttttttttttTb
bbbbbbbbbbbbbbbb
bYYYYYYYYYYYYYYb
bYyyyyyyyyyyyyTb
bYyyyyyyyyyyyyTb
bYyyyyyyyyyyyyTb
bYyyyyyyyyyyyyTb
bYyyyyyyyyyyyyTb
bTTTTTTTTTTTTTTb
.bbbbbbbbbbbbbb.
................""",
    # Any other file: a plain sheet.
    "file": """
................
..kkkkkkkkk.....
..kWWWWWWWkk....
..kWWWWWWWklk...
..kWmmmmWWkkkk..
..kWWWWWWWWWlk..
..kWmmmmmmmWlk..
..kWWWWWWWWWlk..
..kWmmmmmWWWlk..
..kWWWWWWWWWlk..
..kWmmmmmmmWlk..
..kWWWWWWWWWlk..
..kWWWWWWWWWlk..
..klllllllllMk..
..kkkkkkkkkkkk..
................""",
    # A link: two rings of a chain.
    "link": """
................
................
.........kkkkk..
........kllllMk.
.......klkkkklMk
.......kk...klMk
.....kkkkk..klMk
....kllkMMk.klMk
...klMkkkMMkkMMk
..klMk..kkkMMMk.
.klMk.....kkkk..
klMk...kk.......
klMkkkklMk......
.kMlllMMk.......
..kkkkkk........
................""",
    # The tick in a checkbox.
    "tick": """
................
................
.............hh.
............hhhG
...........hhhG.
..........hhhG..
.........hhhG...
..hh....hhhG....
..hhh..hhhG.....
...hhhhhhG......
....hhhhG.......
.....hhG........
......G.........
................
................
................""",
}

# The world as a block, for a server without a picture of its own. Each side
# goes on where the one beside it ends: the Arctic is on top, the Americas are at
# the left, and Europe and Africa at the right.
EARTH = {
    "top": """
~~ggg~~~
~ggggg~~
gg~**~gg
g~****gg
g~****gg
gg~**~gg
ggg~~~gg
gggg~~~~""",
    "left": """
gggg~~~~
~gggg~~~
~~gg~~~~
~~~s~~~~
~~~ggg~~
~~~gggg~
~~~gg~~~
*~~g~~**""",
    "right": """
~ggggg~~
~g~ggggg
~sssss~g
~ssssg~~
~~ggg~~g
~~ggg~gg
~~~g~~~g
**~~~***""",
}
# Sea, land, sand and ice, each in a few shades.
GROUND = {"~": ("#2f74d0", "#3a80da", "#2a69c2"), "g": ("#5fae4c", "#6dbb57", "#529d42"),
          "s": ("#dfcb88", "#d5bf78"), "*": ("#eaf7ff", "#d3ecff")}
# Where each side is on the picture, and how much light it gets.
SIDES = {"top": ("3.125 1.6875 -3.125 1.6875 32 5", 1), "left": ("3.125 1.6875 0 3.375 7 18.5", .84),
         "right": ("3.125 -1.6875 0 3.375 32 32", .66)}


def block():
    """The earth seen from a corner, as blocks are in the game's inventory."""
    random.seed(4)
    out = ""
    for side, (matrix, light) in SIDES.items():
        rows = EARTH[side].strip("\n").split("\n")
        assert len(rows) == 8 and all(len(r) == 8 for r in rows), side
        found = {}
        for y, row in enumerate(rows):
            for x, c in enumerate(row):
                shade = random.choice(GROUND[c])
                colour = "#" + "".join(f"{round(int(shade[i:i + 2], 16) * light):02x}" for i in (1, 3, 5))
                found.setdefault(colour, []).append(f"M{x} {y}h1v1h-1z")
        out += f'<g transform="matrix({matrix})">' + "".join(f'<path fill="{c}" d="{"".join(d)}"/>' for c, d in found.items()) + "</g>"
    return ('<svg xmlns="http://www.w3.org/2000/svg" viewBox="4 4 56 56" width="128" height="128" '
            f'shape-rendering="crispEdges">{out}</svg>\n')


def paths(rows):
    """One path for each colour, a rectangle for each run of pixels."""
    found = {}
    for y, row in enumerate(rows):
        x = 0
        while x < len(row):
            c, start = row[x], x
            while x < len(row) and row[x] == c:
                x += 1
            if c != ".":
                found.setdefault(c, []).append(f"M{start} {y}h{x - start}v1H{start}z")
    return "".join(f'<path fill="{COLOURS[c]}" d="{"".join(d)}"/>' for c, d in found.items())


def svg(rows, size):
    return (f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {size} {size}" width="{size * 8}" height="{size * 8}" '
            f'shape-rendering="crispEdges">{paths(rows)}</svg>\n')


def main():
    for name, text in PICTURES.items():
        rows = text.strip("\n").split("\n")
        assert len(rows) == 16 and all(len(r) == 16 for r in rows), (name, [len(r) for r in rows])
        with open(f"web/art/{name}.svg", "w") as f:
            f.write(svg(rows, 16))
    for name in ("web/art/earth.svg", "web/icon.svg"):
        with open(name, "w") as f:
            f.write(block())


main()
