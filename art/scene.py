#!/usr/bin/env python3
"""Draws web/art/night.png, the view behind the sign-in page. Run it in the top folder.

It is CraftWarden's own, as the pictures of pictures.py are. A block is 10
pixels wide. The middle is kept quiet, because the sign-in box covers it, and
the left third is what a phone shows.
"""
import random
import struct
import zlib

W, H, B = 320, 180, 10
random.seed(11)
image = [["#000000"] * W for _ in range(H)]


def rgb(c):
    return tuple(int(c[i:i + 2], 16) for i in (1, 3, 5))


def mix(a, b, t):
    return "#" + "".join(f"{round(x + (y - x) * t):02x}" for x, y in zip(rgb(a), rgb(b)))


def dot(x, y, c):
    if 0 <= x < W and 0 <= y < H:
        image[y][x] = c


def box(x, y, w, h, c):
    for j in range(y, y + h):
        for i in range(x, x + w):
            dot(i, j, c)


# --- The sky, in bands, with stars and a square moon ---
SKY = ["#061824", "#061e2a", "#0c2a36", "#0c303c", "#123c48", "#184854", "#1e5a60", "#2a666c", "#367e78"]
for y in range(H):
    box(0, y, W, 1, SKY[min(y // 13, len(SKY) - 1)])
for _ in range(95):
    x, y = random.randrange(W), random.randrange(74)
    dot(x, y, random.choice(["#54808a", "#8fb5b6", "#d6e8e2"]))
MOON = (262, 20)
for ring, c in ((10, .07), (5, .13)):
    for j in range(MOON[1] - ring, MOON[1] + 22 + ring):
        for i in range(MOON[0] - ring, MOON[0] + 22 + ring):
            image[j][i] = mix(image[j][i], "#ece2bd", c)
box(*MOON, 22, 22, "#efe8cb")
for x, y, w, h in ((3, 4, 5, 4), (13, 3, 4, 3), (11, 11, 6, 6), (4, 14, 3, 3), (18, 9, 2, 2)):
    box(MOON[0] + x, MOON[1] + y, w, h, "#d5cda9")


def cloud(x, y, *rows):
    for n, (at, w) in enumerate(rows):
        for j in range(4):
            for i in range(x + at, x + at + w):
                if 0 <= i < W:
                    image[y + n * 4 + j][i] = mix(image[y + n * 4 + j][i], "#9cc7c4", .2 if n else .28)


cloud(18, 24, (8, 28), (0, 56))
cloud(128, 14, (12, 24), (0, 48), (20, 36))
cloud(212, 52, (0, 44), (12, 48))


# --- Hills far away, in steps of a block ---
def hills(heights, colour, step):
    for n, top in enumerate(heights):
        box(n * step, top, step, H - top, colour)


hills([88, 82, 76, 76, 70, 76, 82, 88, 88, 82, 82, 76, 70, 64, 64, 70, 76, 76, 82, 88, 82, 76, 76, 70, 64, 58, 58, 64, 70, 76, 82, 82], "#1d4d54", 10)
hills([98, 98, 92, 92, 86, 86, 92, 92, 98, 98, 104, 104, 98, 98, 92, 92, 92, 98, 98, 104, 104, 98, 98, 92, 92, 92, 86, 86, 92, 92, 98, 98], "#163c44", 10)

# --- Blocks ---
BLOCKS = {
    "dirt": ("#4a3a30", "#54433a", "#3f3129", "#5d4b40"),
    "stone": ("#33454b", "#3a4d53", "#2d3e44", "#40545a"),
    "deep": ("#1b2a31", "#203139", "#17242a", "#263a42"),
    "log": ("#3c2d22", "#46362a", "#33261d", "#46362a"),
    "leaf": ("#235443", "#2b6350", "#1b4437", "#347560"),
    "plank": ("#6b5038", "#735840", "#634931", "#735840"),
    "cobble": ("#4b5d62", "#566a6f", "#3f5055", "#617579"),
}


def block(name, bx, by, light=0.0):
    """A block at (bx, by), counted in blocks from the top left."""
    shades = BLOCKS[name]
    x, y = bx * B, by * B
    for j in range(B):
        for i in range(B):
            c = random.choice(shades[:2] * 3 + shades)
            if name == "log":
                c = shades[(i // 2) % 4]
            if name == "plank":
                c = shades[2] if j % 5 == 4 else random.choice(shades[:2])
                if j % 5 != 4 and i == (3 if j < 5 else 8):
                    c = shades[2]
            if name == "cobble" and (j in (0, 5) or i == (4 if j < 5 else 8)):
                c = shades[2]
            if name == "leaf" and random.random() < .16:
                c = "#153a30"
            dot(x + i, y + j, mix(c, "#f5c56a", light) if light else c)


def grass(bx, by):
    block("dirt", bx, by)
    for i in range(B):
        deep = random.choice((2, 3, 3, 4))
        for j in range(deep):
            dot(bx * B + i, by * B + j, random.choice(("#3d8560", "#357656", "#46936b") if j < 2 else ("#357656", "#2c6549")))
        if random.random() < .16:
            box(bx * B + i, by * B - random.choice((1, 2)), 1, 2, "#357656")


GROUND = [12, 12, 12, 12, 12, 12, 12, 12, 12, 13, 13, 13, 14, 14, 14, 14, 14, 14, 13, 13, 13, 12, 12, 12, 12, 11, 11, 11, 11, 12, 12, 12]
for bx, top in enumerate(GROUND):
    for by in range(top + 1, 18):
        depth = by - top
        block("dirt" if depth < 2 else "stone" if depth < 4 else "deep", bx, by)
    grass(bx, top)


def ore(bx, by, colours):
    for i, j in ((2, 2), (3, 2), (2, 3), (6, 1), (7, 2), (4, 5), (5, 5), (5, 6), (1, 7), (2, 7), (7, 7), (8, 6)):
        dot(bx * B + i, by * B + j, random.choice(colours))


def cave(cells):
    """A hollow in the rock, lit by what grows on its floor."""
    for bx, by in cells:
        for j in range(B):
            for i in range(B):
                dot(bx * B + i, by * B + j, random.choice(("#08161b", "#0a1a20")))
    for bx, by in cells:
        if (bx, by + 1) in cells:
            continue
        for i in range(B):
            for j in range(random.choice((2, 3))):
                dot(bx * B + i, by * B + B - 1 - j, random.choice(("#0e4c50", "#116166", "#0b3a40")))
        for _ in range(3):
            x = bx * B + random.randrange(B)
            dot(x, by * B + B - 1 - random.randrange(3), "#62d9ce")
            if random.random() < .5:
                dot(x, by * B + B - 5 - random.randrange(3), "#2fb3a8")


cave({(24, 14), (25, 14), (26, 14), (23, 15), (24, 15), (25, 15), (26, 15), (27, 15), (28, 15), (25, 16), (26, 16), (27, 16)})
cave({(2, 16), (3, 16), (4, 16), (5, 16), (4, 15), (5, 15)})
ore(8, 15, ("#7fe6dc", "#b9f5ee"))
ore(9, 16, ("#7fe6dc", "#b9f5ee"))
ore(21, 15, ("#e0b04a", "#f5d27a"))
ore(30, 15, ("#c96a4c", "#e08a68"))
ore(15, 17, ("#c96a4c", "#e08a68"))


# --- Trees ---
def tree(bx, ground, tall, wide=2):
    for by in range(ground - tall, ground):
        block("log", bx, by)
    top = ground - tall
    for by, reach in ((top - 2, wide - 1), (top - 1, wide), (top, wide)):
        for x in range(bx - reach, bx + reach + 1):
            if x == bx and by == top or abs(x - bx) == wide and random.random() < .2:
                continue
            block("leaf", x, by)


tree(29, 12, 3)
tree(22, 12, 2, 1)
tree(0, 12, 3)

# --- A house with the light on ---
for bx in range(3, 8):
    block("cobble", bx, 11)
    for by in (9, 10):
        block("plank", bx, by, .05)
for bx in (3, 7):
    for by in (9, 10, 11):
        block("log", bx, by)
for by, left, right in ((8, 2, 8), (7, 3, 7), (6, 4, 6)):  # the roof
    for bx in range(left, right + 1):
        for j in range(B):
            for i in range(B):
                c = random.choice(("#2f4f57", "#35585f", "#2a474f"))
                if j in (4, 9) or i == (2 if j < 5 else 7):
                    c = "#213a42"
                dot(bx * B + i, by * B + j, c)
box(40, 90, 10, 10, "#f5c56a")  # the window
box(41, 91, 8, 8, "#ffe3a0")
box(44, 90, 2, 10, "#8a6236")
box(40, 94, 10, 2, "#8a6236")
box(60, 100, 10, 20, "#4a3322")  # the door
box(61, 101, 8, 18, "#5d432e")
box(62, 102, 6, 6, "#f0bd62")
box(64, 102, 2, 6, "#4a3322")
box(67, 111, 1, 2, "#ece2bd")


def glow(cx, cy, reach, colour, most):
    """Light falls off in steps, as it does from one block to the next."""
    for y in range(cy - reach, cy + reach):
        for x in range(cx - reach, cx + reach):
            if 0 <= x < W and 0 <= y < H:
                # Few steps, so the picture keeps to few colours.
                far = (abs(x // 5 * 5 + 2 - cx) + abs(y // 5 * 5 + 2 - cy)) / reach
                if far < 1:
                    image[y][x] = mix(image[y][x], colour, most * round((1 - far) * 5) / 5)


glow(45, 95, 45, "#f5b04a", .22)
glow(63, 106, 45, "#f5b04a", .2)
glow(256, 160, 48, "#2fb3a8", .3)
glow(46, 168, 34, "#2fb3a8", .22)

# --- Saved with a palette, which is all that so few colours need ---
seen = {}
for row in image:
    row[:] = ["#" + "".join(f"{min(255, round(v / 6) * 6):02x}" for v in rgb(c)) for c in row]
    for c in row:
        seen[c] = seen.get(c, 0) + 1
palette = sorted(seen, key=seen.get, reverse=True)[:256]
points = [rgb(c) for c in palette]
nearest = {c: i for i, c in enumerate(palette)}
for c in seen:
    if c not in nearest:
        nearest[c] = min(range(len(points)), key=lambda i: sum((a - b) ** 2 for a, b in zip(points[i], rgb(c))))


def chunk(kind, data):
    return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))


with open("web/art/night.png", "wb") as f:
    f.write(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", W, H, 8, 3, 0, 0, 0))
            + chunk(b"PLTE", b"".join(bytes(p) for p in points))
            + chunk(b"IDAT", zlib.compress(b"".join(b"\0" + bytes(nearest[c] for c in row) for row in image), 9))
            + chunk(b"IEND", b""))
