#!/usr/bin/env python3
"""Makes the fonts in web/fonts from Monocraft. Run it in the top folder:

    python3 art/font.py <the "files" folder of the npm package @fontsource/monocraft>

It needs fonttools and
brotli. Monocraft gives every letter the same width; here each is only as wide as
its pixels and one more, as text in the game is. The license is in
web/fonts/OFL.txt.
"""
import sys

from fontTools.pens.boundsPen import BoundsPen
from fontTools.pens.transformPen import TransformPen
from fontTools.pens.ttGlyphPen import TTGlyphPen
from fontTools.ttLib import TTFont

PIXEL = 120
NAME = "CraftWarden Text"
# Latin letters, and two files a browser fetches only for a name that needs them.
PARTS = ("latin", "extra", "cyrillic")
# Narrower than Monocraft's, which fill the fixed width. Bottom row first.
REDRAWN = {"i": ["#", "#", "#", "#", "#", ".", "#"], "l": [".#", "#.", "#.", "#.", "#.", "#.", "#."]}


def drawn(rows):
    pen = TTGlyphPen(None)
    for y, row in enumerate(rows):
        for x, c in enumerate(row):
            if c == "#":
                a, b = x * PIXEL, y * PIXEL
                pen.moveTo((a, b))
                for p in ((a, b + PIXEL), (a + PIXEL, b + PIXEL), (a + PIXEL, b)):
                    pen.lineTo(p)
                pen.closePath()
    return pen.glyph()


def make(source, target):
    font = TTFont(source)
    glyphs, names = font.getGlyphSet(), font.getBestCmap()
    new = {}
    for name in font.getGlyphOrder():
        box = BoundsPen(glyphs)
        glyphs[name].draw(box)
        if box.bounds is None:
            continue
        left, _, right, _ = box.bounds
        pen = TTGlyphPen(None)
        glyphs[name].draw(TransformPen(pen, (1, 0, 0, 1, -left, 0)))
        new[name] = (pen.glyph(), int(right - left) + PIXEL)
    for letter, rows in REDRAWN.items():
        if ord(letter) in names:
            new[names[ord(letter)]] = (drawn(rows), (len(rows[0]) + 1) * PIXEL)
    for name, (glyph, width) in new.items():
        font["glyf"][name] = glyph
        font["hmtx"][name] = (width, 0)
    for space in (0x20, 0xA0):
        if space in names:
            font["hmtx"][names[space]] = (4 * PIXEL, 0)
    for table in ("GSUB", "GPOS", "GDEF"):  # ligatures and marks for a fixed width
        if table in font:
            del font[table]
    font["post"].isFixedPitch = 0
    font["OS/2"].panose.bProportion = 0
    for n in font["name"].names:
        if n.nameID in (1, 4, 16):
            n.string = NAME
        elif n.nameID in (3, 6):
            n.string = NAME.replace(" ", "")
    font.flavor = "woff2"
    font.save(target)


def main(folder):
    for part in PARTS:
        make(f"{folder}/monocraft-{part}-400-normal.woff2", f"web/fonts/craftwarden-{part}.woff2")


main(sys.argv[1])
