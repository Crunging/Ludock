"""Ludock's miniature landscapes. Optional offline artwork tool using Blender 4.5.

Run as a standalone Python script. The panel only reads the WebP renders.
Use --blend to also save editable scenes in a separate output directory.
Coordinates use Z up. Boxes and cones start at the given base height.
An asterisk before a colour turns it into a light source.
"""

import math
import random
import sys
from math import cos, pi, sin
from pathlib import Path

import bpy
from mathutils import Vector


def rgb(hex_color):
    def linear(byte):
        c = int(byte, 16) / 255
        return c / 12.92 if c < 0.04045 else ((c + 0.055) / 1.055) ** 2.4

    return tuple(linear(hex_color[i : i + 2]) for i in range(0, 6, 2)) + (1,)


def material(color):
    m = bpy.data.materials.get(color)
    if not m:
        m = bpy.data.materials.new(color)
        m.use_nodes = True
        bsdf = m.node_tree.nodes.get("Principled BSDF")
        base = rgb(color.lstrip("*"))
        m.diffuse_color = base
        bsdf.inputs["Base Color"].default_value = base
        bsdf.inputs["Roughness"].default_value = 0.8
        bsdf.inputs["Specular IOR Level"].default_value = 0.16
        if color.startswith("*"):
            bsdf.inputs["Emission Color"].default_value = base
            bsdf.inputs["Emission Strength"].default_value = 1.5
    return m


def obj(data, p, facing=None):
    o = bpy.data.objects.new(data.name, data)
    bpy.context.collection.objects.link(o)
    o.location = p
    if facing:
        o.rotation_euler = (Vector(facing) - Vector(p)).to_track_quat("-Z", "Y").to_euler()
    return o


def mesh(col, verts, faces, bevel=0.04):
    m = bpy.data.meshes.new("Model")
    m.from_pydata(verts, [], faces)
    m.materials.append(material(col))
    o = obj(m, (0, 0, 0))
    if bevel:
        mod = o.modifiers.new("Edge", "BEVEL")
        mod.width = bevel
        mod.segments = 2
    return o


def loft(col, lower, upper, bevel=0.04):
    n = len(lower)
    sides = [(i, (i + 1) % n, (i + 1) % n + n, i + n) for i in range(n)]
    return mesh(col, lower + upper, sides + [list(reversed(range(n))), list(range(n, 2 * n))], bevel)


def box(col, x, y, z, w, d, h, angle=0, bevel=0.04):
    a = math.radians(angle)
    ring = [(x + i * w * cos(a) - j * d * sin(a), y + j * d * cos(a) + i * w * sin(a)) for i, j in corners]
    return loft(col, [(u, v, z) for u, v in ring], [(u, v, z + h) for u, v in ring], bevel)


def cone(col, x, y, z, r, r2, h, n=8, angle=0, bevel=0.03):
    def rim(radius, level):
        angles = (2 * pi * (i + 0.5) / n + math.radians(angle) for i in range(n))
        return [(x + radius * cos(a), y + radius * sin(a), level) for a in angles]

    return loft(col, rim(r, z), rim(max(0.01, r2), z + h), min(r, r2, bevel))


def rod(col, a, b, width, depth=None, bevel=0.03):
    depth = depth or width
    diff = Vector(b) - Vector(a)
    o = box(col, 0, 0, -diff.length / 2, width, depth, diff.length, bevel=bevel)
    o.rotation_euler = diff.to_track_quat("Z", "Y").to_euler()
    o.location = (Vector(b) + Vector(a)) / 2


def rock(x, y, z, s, c="8590a1"):
    cone(c, x, y, z, s, 0.63 * s, 0.68 * s, 6, x * 10)
    cone(c, x, y, z + 0.66 * s, 0.64 * s, 0.1 * s, 0.25 * s, 6, x * 10)


corners = [(-0.5, -0.5), (0.5, -0.5), (0.5, 0.5), (-0.5, 0.5)]
water, foam = "409bbc", "a8f6e4"
oak, timber, plank = "885037", "593739", "c2834d"
iron, dark, steel = "5f687d", "313548", "a8b4ba"
gold, lamp, fire, snow = "f3aa38", "*ffc151", "*ff6b19", "e3f1ff"
grass, pine, leaf = "86be4d", "23755c", "54a744"


def island(top=grass, edge="aa6948", base="67505a"):
    box(base, 0, 0, -1.72, 9.5, 9.5, 0.76, bevel=0.19)
    box(edge, 0, 0, -1.23, 9.94, 9.94, 0.92, bevel=0.15)
    box(top, 0, 0, -0.54, 10, 10, 0.54, bevel=0.11)


def fir(x, y, h, z=0, frosted=False, blocks=False):
    box(timber, x, y, z, 0.13 * h, 0.13 * h, 0.64 * h)
    for k, c in enumerate(["1c6252", "258563", "45a167"]):
        a, radius = z + h * (0.18 + k * 0.21), h * (0.31 - 0.05 * k)
        if blocks:
            box(c, x, y, a, 1.75 * radius, 1.75 * radius, h * 0.33)
        else:
            cone(c, x, y, a, radius, 0, h * 0.42, 7)
            if frosted:
                cone(snow, x, y, a + 0.09 * h, radius * 0.85, 0, 0.36 * h, 7)


def broadleaf(x, y, h, z=0, colors=("317946", "60a643", "a6ce45")):
    box(oak, x, y, z, h * 0.16, h * 0.16, 0.74 * h)
    for k, (dx, dy, dz, s) in enumerate([(0, 0, 0.42, 0.64), (-0.06, -0.06, 0.58, 0.59), (0.05, 0, 0.77, 0.42)]):
        box(colors[k], x + dx * h, y + dy * h, z + dz * h, h * s, h * s, h * 0.27, bevel=0.075)


def flowers(x, y, col="ff5535", z=0):
    for i in range(3):
        xx, yy = x + (i - 1) * 0.35, y + (i % 2) * 0.3
        h = 0.35 + 0.25 * (i % 2)
        box("438432", xx, yy, z, 0.12, 0.12, h)
        box(col if i != 1 else "ffdc65", xx, yy, z + h - 0.11, 0.35, 0.35, 0.29)


def window(x, y, z, w=0.97, h=1.03, side=False, color=lamp):
    def frame(col, dx, dy, dz, width, depth, height):
        if side:
            box(col, x - dy, y + dx, z + dz, depth, width, height)
        else:
            box(col, x + dx, y + dy, z + dz, width, depth, height)

    frame(timber, 0, 0, -0.13, w + 0.37, 0.24, h + 0.27)
    frame(color, 0, -0.13, 0, w, 0.07, h)
    frame(oak, 0, -0.16, 0, 0.11, 0.1, h)
    frame(oak, 0, -0.16, h * 0.5, w, 0.1, 0.09)
    frame(plank, 0, -0.23, -0.14, w + 0.4, 0.28, 0.14)


def minecraft(bedrock=False):
    island("84c84d" if not bedrock else "a1c64c")
    for a in range(-4, 5):
        h = rng.choice([0.25, 0.43, 0.64])
        box("995b3b", a, -4.94, -0.5 - h, 0.86, 0.23, h)
        box("97563f", 4.94, a, -0.5 - h, 0.23, 0.86, h)
    for x, y in [(-1, -2), (-1, -3), (-0.2, -3.7), (0.4, -4.5)]:
        box("eaba62", x, y, 0.01, 1.35, 1, 0.05)
    for i in range(4):
        for j in range(i + 1):
            box("399bbd" if j % 2 else "48afc9", 4.5 - j, -4.5 + i - j, 0.02, 1, 1, 0.1)
    broadleaf(-3.42, 1.9, 5.85)
    broadleaf(2.75, 3.12, 4.8, colors=("205638", "347e43", "6caa39"))
    box(timber, 0.35, 0.1, 0, 5.15, 4.22, 3.1)
    for k in range(6):
        box("cd8945" if k % 2 else "bd6f39", 0.35, 0.1, k * 0.49 + 0.05, 5.26, 4.3, 0.44)
    for x in (-2.24, 2.92):
        for y in (-2, 2.25):
            box(timber, x, y, 0, 0.48, 0.48, 3.1)
    box(timber, -0.85, -2.12, 0.02, 1.21, 0.21, 2.41)
    box(oak, -0.85, -2.22, 0.1, 0.94, 0.21, 2.07)
    box(lamp, -0.85, -2.35, 1.41, 0.59, 0.1, 0.59)
    window(1.38, -2.08, 1.05, 1.30, 1.18)
    window(3, 0.12, 1.05, 1.61, 1.18, True)
    box("a5a29a", -0.88, -2.53, 0.04, 1.78, 0.72, 0.26)
    for k, c in enumerate(["ac3923", "d14c22", "ef6328", "ff8c32"]):
        if bedrock:
            c = ["285476", "2a7e94", "48afae", "7fd9bd"][k]
        box(c, 0.36, 0.1, 2.94 + k * 0.59, 6.42, 5.7 - 1.43 * k, 0.68)
    box(iron, 1.54, 0.93, 3.74, 0.88, 0.91, 2.15)
    box("8b8891", 1.54, 0.93, 5.76, 1.18, 1.21, 0.37)
    box(dark, 1.54, 0.93, 6.12, 0.76, 0.79, 0.05)
    flowers(-3.1, -3.2)
    flowers(1.31, -2.95, "ffffdf")
    broadleaf(-3.98, -1.28, 2.8)
    box("5faa3d", 3.86, 0.12, 0, 1.31, 1.37, 1.06)


def smokestack(x, y, z, h, col):
    cone(iron, x, y, z, 0.92, 0.75, 0.24 * h)
    cone(col, x, y, z + 0.2 * h, 0.72, 0.53, 0.8 * h)
    for dz in (0.6, 0.82):
        cone("fff0cf", x, y, z + dz * h, 0.65, 0.62, 0.105 * h)
    cone(iron, x, y, z + h - 0.15, 0.66, 0.66, 0.26)
    cone(dark, x, y, z + h + 0.1, 0.45, 0.45, 0.04)
    for i in range(3):
        s = 0.56 - i * 0.1
        box("c3c6ca", x + 0.32 * i * i, y, z + h + 0.53 + 0.73 * i, s, s, s, 30 * i, 0.12)


def factorio():
    island("aa7652", "724f43", dark)
    for i in range(4):
        for j in range(4):
            box(rng.choice(["9d6d54", "ba8558"]), -3.6 + 2.4 * i, -3.6 + 2.4 * j, 0.001, 2.36, 2.36, 0.12)
    box(dark, -1, 0.7, 0.1, 5.35, 4.5, 3.6)
    for x in [-2.73, -1, 0.73]:
        box("ec8526", x, -1.56, 0.38, 1.58, 0.36, 2.84)
        for k in range(3):
            box(lamp, x, -1.8, 1.01 + 0.57 * k, 1.09, 0.16, 0.37)
    box("bb5e26", 1.51, 0.69, 0.37, 0.53, 4.42, 2.81)
    box(gold, -1, 0.7, 3.25, 5.62, 4.71, 0.43)
    box(iron, -1, 0.7, 3.67, 5.33, 4.4, 0.28)
    for x, h in [(-2.5, 3.2), (-0.45, 2.4)]:
        smokestack(x, 1.43, 3.92, h, "c94e25")
    for x in (-2.8, -1.65, -0.5, 0.65):
        box(steel, x, -0.59, 3.93, 0.68, 0.96, 0.29)
    for y in (2.85, 0.39):
        cone(iron, 3, y, 0.3, 1.15, 1.15, 2.55)
        for z in (0.37, 2.16):
            cone(gold, 3, y, z, 1.24, 1.24, 0.31)
        cone(steel, 3, y, 2.76, 1.17, 0.58, 0.46)
        cone(dark, 3, y, 3.16, 0.58, 0.58, 0.25)
    box(dark, 0, -3.35, 0.12, 9.7, 1.48, 0.54)
    for i in range(12):
        box(iron, -4.4 + i * 0.8, -3.35, 0.6, 0.61, 1.37, 0.21)
        if i % 4 < 2:
            box("ce6923", -4.4 + i * 0.8, -3.35, 0.77, 0.7, 0.8, 0.67)
            box(gold, -4.4 + i * 0.8, -3.35, 1.37, 0.17, 0.82, 0.1)
    for x in [-4.7, 4.7]:
        box(gold, x, -3.35, 0, 0.4, 1.62, 0.89)


def valheim():
    island("549dc3", "377497", "424c69")
    box("697593", -1.98, 2.14, 0.01, 6.1, 5.62, 1.1, bevel=0.31)
    box(snow, -2, 2.14, 1, 6.03, 5.59, 0.56, bevel=0.18)
    for x, y, h in [(-3, 3.11, 4), (-1.67, 3.24, 6.1), (-0.29, 2.22, 3.2)]:
        cone("7781a5", x, y, 1.4, 1.89, 0.74, h * 0.65, 5, 20)
        cone(snow, x, y, 1.4 + h * 0.61, 0.92, 0.05, h * 0.4, 5, 20)
    fir(-3.89, 1.03, 4.46, 1.52, True)
    fir(-1.52, 0.32, 3.4, 1.52, True)
    rock(3.29, 3.19, 0, 1.35, "647189")
    rock(3.17, 3.24, 0.76, 0.99, snow)
    for i in range(13):
        x, y = rng.uniform(-4.6, 4.6), rng.uniform(-4.46, -0.74)
        box("9cd9e3", x, y, 0.044, rng.uniform(0.3, 0.85), 0.13, 0.055)

    # Curved hull and a billowing striped sail, broadside to the viewer.
    def ship(x, y, z):
        return (x + 0.12, y - 2.33 + x * 0.21, z)

    for i in range(-5, 6):
        z = 0.54 * (abs(i) / 5) ** 3
        x = 0.71 * i
        box(oak, *ship(x, 0, z), 0.76, max(0.65, 2.43 - x * x * 0.134), 1, 12)
        box(timber, *ship(x, 0, z + 0.84), 0.76, max(0.86, 2.69 - x * x * 0.134), 0.28, 12)
        if abs(i) < 4:
            box(plank, *ship(x, 0, z + 1.07), 0.55, 1.94 - x * x * 0.134, 0.11, 12)
            shield = cone(gold if i % 2 else "b43824", 0, 0, -0.1, 0.4, 0.4, 0.2, 10)
            shield.rotation_euler[0] = pi / 2
            shield.location = ship(x, -1.28 + x * x * 0.067, z + 0.73)
    for sign in (1, -1):
        rod(timber, ship(sign * 3.32, 0, 0.72), ship(sign * 4.15, 0, 2.73), 0.4)
        box(gold, *ship(sign * 4.15, 0, 2.48), 0.6, 0.5, 0.66, 12)
    rod(timber, ship(0, 0, 0.8), ship(0, 0, 6.59), 0.24)
    rod(timber, ship(-2.78, 0, 5.83), ship(2.78, 0, 5.83), 0.2)
    box("e54c32", *ship(-0.59, 0, 6.23), 1.33, 0.13, 0.55, 12)
    for i in range(7):
        c = "d93535" if i % 2 == 0 else "fff1d6"

        def sail(u, t):
            return ship((u - 3.5) * (0.67 - 0.05 * t), -0.53 * math.sin(t * pi), 5.83 - t * 3.73)

        for k in range(6):
            a, b = k / 6, (k + 1) / 6
            mesh(c, [sail(i, a), sail(i, b), sail(i + 1, b), sail(i + 1, a)], [(0, 1, 2, 3)], 0)


def crystal(x, y, z, h, r, color):
    cone(color, x, y, z, r * 0.38, r, h * 0.22, 5, 17)
    cone(color, x, y, z + h * 0.22, r, r * 0.83, h * 0.5, 5, 17)
    cone(color, x, y, z + h * 0.72, r * 0.83, 0, h * 0.31, 5, 17)


def palm(x, y, h, z=0):
    tilt = 0.16 if x > 0 else -0.16
    for i in range(6):
        box("a05d36", x + i * tilt, y, z + i * h / 6, 0.39, 0.44, h / 5, i * 24)
    for i in range(8):
        a = pi * i / 4
        u, v = cos(a), sin(a)
        r = 2.28 - i % 2 * 0.6
        c = ["339751", "76c638", "349959", "9ecc35"][i % 4]
        p = (x + tilt * 5, y, z + h)
        tip = (p[0] + u * r, p[1] + v * r, p[2] - 0.76 + (i % 2) * 0.48)
        left = (p[0] + u * 1.3 + v * 0.53, p[1] + v * 1.3 - u * 0.53, p[2] + 0.1)
        b = (left[0] - v * 1.06, left[1] + u * 1.06, left[2])
        m = (p[0] + u * 1.1, p[1] + v * 1.1, p[2] + 0.58)
        mesh(c, [p, left, m, b, tip], [(0, 1, 2), (1, 4, 2), (4, 3, 2), (3, 0, 2)], 0)


def palworld():
    island("3dd6d6", "298fb5", "37629f")
    box("efc979", -0.85, 0.96, -0.16, 8.3, 7.89, 0.65, bevel=0.45)
    box("8cd253", -1.21, 1.5, 0.38, 7.7, 6.75, 0.81, bevel=0.4)
    for x, y, h in [(-2.81, 2.37, 3.84), (-0.58, 3.03, 5.28), (1.41, 2.96, 3.28)]:
        cone("6cb8ad", x, y, 1.07, 1.4, 0.9, h, 6)
        cone("71d574", x, y, h + 0.76, 1.13, 0.92, 0.55, 6)
    for i in range(3):
        box("42dbe0", -0.7 - 0.11 * i, 1.92 - 0.38 * i, 4.81 - i, 1.2, 0.53, 1.5, bevel=0.12)
    palm(2.94, 0.2, 4.75, 0.38)
    palm(-3.14, -1.5, 3.2, 0.75)
    # A speckled treasure with a warm halo of leaves.
    for i in range(8):
        a = 2 * pi * i / 8
        cone(
            "fac548" if i % 2 else "f78336", -0.59 + 1.42 * cos(a), -0.85 + 1.42 * sin(a), 1, 0.61, 0.14, 0.77, 5
        )
    for i, (r1, r2, c) in enumerate(
        [
            (0.62, 1.12, "e86796"),
            (1.12, 1.32, "ffbeda"),
            (1.32, 1.2, "f45091"),
            (1.2, 0.96, "ffcee7"),
            (0.96, 0.62, "fff1bf"),
            (0.62, 0.08, "fff1bf"),
        ]
    ):
        cone(c, -0.6, -0.77, 1.37 + i * 0.54, r1, r2, 0.54, 10)
    for x, y in [(3.94, -2.66), (1.24, -3.88), (-2.24, -3.59), (3.19, 3.5)]:
        box(foam, x, y, 0.01, 1.29, 0.18, 0.09)
    flowers(0.99, -1.6, "ff708d", 1.22)


def firepit(x, y, z, size):
    cone(iron, x, y, z, 1.05 * size, 0.95 * size, 0.36 * size)
    for i in range(5):
        a = 2 * pi * i / 5
        box(
            oak,
            x + 0.68 * size * cos(a),
            y + 0.68 * size * sin(a),
            z + 0.31 * size,
            0.83 * size,
            0.31 * size,
            0.29 * size,
            90 + 72 * i,
        )
    for i, (xx, yy, h, c) in enumerate(
        [
            (-0.43, 0.15, 1.13, "*eb3810"),
            (0, 0.15, 2.1, "*ff6710"),
            (0.52, 0.16, 1.52, fire),
            (0, -0.36, 1.25, "*ffd528"),
        ]
    ):
        cone(c, x + xx * size, y + yy * size, z + 0.44 * size, 0.46 * size, 0, h * size, 6)
    for i in range(3):
        box(
            lamp,
            x + (i - 1) * size * 0.42,
            y,
            z + (2.81 + 0.44 * i) * size,
            0.17 * size,
            0.14 * size,
            0.21 * size,
            20 * i,
        )


def enshrouded():
    island("5a9576", "62748e", "45445a")
    for x, y, h in [(-3.96, 2, 5), (-1.86, 3.72, 3.7), (3.83, 3.21, 5.6)]:
        fir(x, y, h)
    for i, c in enumerate(["45526b", "6c7392", "8a94a5"]):
        box(c, 0, 0, 0.39 * i, 6.6 - i * 0.97, 6.58 - i * 0.97, 0.45, bevel=0.12)
    for i, x in enumerate([-2.59, 2.59]):
        for j in range(5):
            box("707d96" if j % 2 else "909db2", x, 1.02, 0.48 + j, 1.21, 1.29, 0.97, j % 2 * 6, 0.09)
        for z in [1.13, 4.69]:
            box("b9af96", x, 1.04, z, 1.56, 1.59, 0.43)
        box("3b526a", x, 0.36, 2.4, 0.46, 0.11, 1.65)
        box("*42f5e4", x, 0.26, 2.66, 0.2, 0.14, 1.24)
        for j in range(3):
            box("8f9aa8", x * (1 - 0.283 * j), 1.04, 5.42 + 0.49 * j, 1.32, 1.58, 0.64)
    box("5a6378", 0, 1.04, 6.44, 1.31, 1.7, 1.17)
    crystal(0, 0.09, 6.18, 1.6, 0.37, "*31eeda")
    cone("313849", 0, -0.51, 1.19, 1, 0.58, 0.59)
    cone(gold, 0, -0.51, 1.75, 1.08, 1.26, 0.39)
    firepit(0, -0.53, 2.1, 1.24)
    for x, y, h in [(-3.6, -2, 1.6), (-2.74, -3.43, 1), (3.88, -2, 1.29), (2.87, -2.49, 0.83)]:
        crystal(x, y, 0, h, 0.53, "6cd4e4")
    for x in [-3.1, -1.75, 0, 1.52, 3.52]:
        rock(x, -4.3, 0.01, 0.67, "99c3d6")


def terraria():
    island("9fda4e", "b56947", "714a57")
    for i in range(5):
        box("885248", -0.8 + i * 0.37, 1.49, 0.1, 1.7, 1.7, 4.24 + i * 0.4, 13 * i)
    for i in range(10):
        a = 2 * pi * i / 10
        x, y = cos(a) * 2.4, 1.25 + sin(a) * 1.83
        cone(["46963b", "659e29", "5faa35"][i % 3], x, y, 3.72 + i % 2 * 0.26, 1.3, 1.73, 1, 8)
        cone(["75c42b", "a4d839", "51b749"][i % 3], x, y, 4.71 + i % 2 * 0.26, 1.72, 0.48, 1.4, 8)
    cone("93ce37", -0.21, 1.43, 5.16, 2.61, 1.6, 1.36)
    cone("c2e454", -0.17, 1.43, 6.44, 1.92, 0.15, 1.13)
    box("96603d", -0.22, 0.08, 0, 2.96, 2.81, 4.48)
    window(1.31, 0.14, 1.84, 1, 1.02, True)
    box(timber, -0.17, -1.43, 0, 1.4, 0.32, 2.6)
    box(lamp, -0.17, -1.61, 1.29, 0.84, 0.18, 0.94)
    box("a34b27", -0.17, -1.63, 2.61, 2.52, 0.99, 0.45)
    for x, y, h in [(-3.11, -1.94, 2.17), (2.51, -2.33, 1.48), (3.62, -1.68, 2.58)]:
        cone("fae6b0", x, y, 0, 0.18 * h, 0.14 * h, 0.62 * h)
        cone("b82735", x, y, 0.58 * h, 0.59 * h, 0.56 * h, 0.12 * h)
        cone("f43844", x, y, 0.69 * h, 0.56 * h, 0.16 * h, h * 0.32)
        box("fffcec", x - 0.06 * h, y - 0.39 * h, 0.75 * h, h * 0.25, h * 0.18, h * 0.16, 6)
    flowers(-1.45, -3.47)
    flowers(1.42, -3.6, "fafafa")


def crate(x, y, z, s):
    box("935737", x, y, z, s, s, s, bevel=0.07)
    for i in [-1, 1]:
        box(plank, x, y - s * 0.5, z + s * (0.44 + i * 0.42), s, 0.11, 0.15 * s)
        box(plank, x + s * 0.5, y, z + s * (0.44 + i * 0.42), 0.11, s, 0.15 * s)
        rod(
            "eab571",
            (x + i * 0.4 * s, y - s * 0.51, z + 0.12 * s),
            (x - i * 0.4 * s, y - s * 0.51, z + 0.88 * s),
            s * 0.13,
        )
    for pos in [-0.38, 0.38]:
        box("e3a066", x + pos * s, y, z + s * 0.99, 0.16 * s, s, 0.12)


def barrel(x, y, z, r, col):
    cone(col, x, y, z, r, r, 1.65 * r, 12)
    for h in [0.22, 1.25]:
        cone(dark, x, y, z + h * r, r * 1.04, r * 1.04, 0.19 * r, 12)
    cone(steel, x + r * 0.42, y, z + 1.64 * r, r * 0.16, r * 0.16, r * 0.16)


def ark(ascended):
    light, land, cliff = ("*ffac29", "dcc06f", "aa5940") if ascended else ("*25efef", "9cc944", "456589")
    island("3fbcc7" if not ascended else "4baccb", "298197", "214669")
    for x, y, r, h in [
        (-2.29, 1.84, 2.81, 2.34),
        (0.74, 1.55, 3.53, 1.77),
        (2.61, -1.26, 2.2, 0.79),
        (-1.83, -1.2, 2.34, 1.14),
    ]:
        cone(cliff, x, y, -0.1, r, r * 0.79, h, 8)
        cone(land, x, y, h - 0.22, r * 0.86, r * 0.8, 0.45, 8)
    for x, y in [(-3.83, -1.99), (2.4, -3.47), (0.05, -3.12), (3.97, 2.37)]:
        rock(x, y, 0, 0.79, cliff)
        box(foam, x, y - 0.74, 0.025, 0.72, 0.15, 0.066)
    if ascended:
        fir(-3.31, 1.73, 4.02, 2.27, True)
        fir(2.7, 0.74, 3.4, 1.97, True)
        fir(-2.68, -1, 2.46, 1.3, True)
    else:
        palm(-3.28, 1.94, 3.87, 2.49)
        palm(3.49, -0.58, 3.53, 1.02)
        flowers(-2.18, -1.81, "ff774c", 1.3)
    cone(dark, 0, 0.54, 1.9, 1.89, 1.49, 0.48, 6)
    cone(light, 0, 0.54, 2.33, 1.38, 1.34, 0.24, 6)
    cone("253657", 0, 0.54, 2.56, 1.11, 0.8, 0.25, 6)
    # Split pillars frame the suspended gem.
    for sign in [1, -1]:
        x = sign * 1.41
        rod("36435b", (0.22 * sign, 0.54, 2.99), (x, 0.54, 5.5), 0.61, 0.95)
        rod(steel, (x, 0.54, 5.5), (0.32 * sign, 0.54, 8.17), 0.51, 0.87)
        rod(light, (x, 0.051, 5.45), (0.37 * sign, 0.051, 7.99), 0.16)
    crystal(0, 0.57, 4.09, 2.91, 0.77, light)
    for x, y, z, h in [(-0.73, -1.51, 1.3, 1.67), (1.65, -2.18, 1, 1.39), (2.45, -2.38, 1, 0.81)]:
        crystal(x, y, z, h, 0.36, light)


def cs2():
    island("ebb872", "ba7542", "854737")
    # Sun-bleached stronghold with an arched, painted double door.
    ochre, cream, blue = "df8e43", "ffe1a7", "277fba"
    box(ochre, -0.33, 1.45, 0.03, 7.78, 4.3, 3.55)
    box(cream, -0.33, 1.45, 3.48, 7.96, 4.48, 0.42)
    box("c77338", -0.33, 1.45, 3.89, 7.51, 3.94, 0.21)
    box("eca050", -2.56, 0.71, 0.04, 3.21, 3.68, 5.64)
    box(cream, -2.56, 0.71, 5.37, 3.5, 4, 0.49)
    for i in [-1, 0, 1]:
        for j in [-1, 1]:
            box(ochre, -2.56 + i * 1.38, 0.71 + j * 1.59, 5.84, 0.69, 0.6, 0.77)
    for i in [-2.98, -2.11]:
        box(timber, i, -1.14, 3.39, 0.42, 0.19, 1.23)
    for i in range(5):
        box(cream, 0.79 + i * 0.57, -0.81, 2.22 + 0.67 * sin(pi * i / 4), 0.61, 0.29, 0.48)
    for x in (-0.37, 1.89):
        box(cream, x, -0.8, 0, 0.52, 0.35, 2.28)
    for i in range(6):
        x = -0.085 + i * 0.337
        box(blue if i % 2 else "2368a9", x, -0.81, 0, 0.33, 0.23, 2.25 + 0.68 * sin(pi * i / 5))
    for z in [0.61, 1.83]:
        box("203959", 0.76, -0.98, z, 1.91, 0.14, 0.12)
    for y in [0.14, 1.62, 2.98]:
        box(blue, 3.57, y, 1.56, 0.16, 0.75, 1.05)
    box("256fbc", 2.1, 2.61, 4.08, 2.13, 1.13, 0.65)
    rod(timber, (0.3, 2.87, 4), (0.3, 2.87, 6.94), 0.16)
    box("e9442e", 1.24, 2.87, 6.03, 1.91, 0.17, 0.9)
    crate(-2.79, -2.33, 0, 1.98)
    crate(-1.29, -3.31, 0, 1.38)
    barrel(3.26, -2.27, 0, 0.83, blue)
    barrel(3.74, -3.65, 0, 0.59, blue)


def conan():
    island("f2b76b", "c66f46", "7d4338")
    for i in range(6):
        c = ["c86936", "ffb34c", "e98a38"][i % 3]
        cone(c, -0.45, 1.27, i * 0.74, 5.04 - 0.63 * i, 4.87 - 0.63 * i, 0.75, 4)
    box("af4924", -0.45, 1.27, 4.4, 2.42, 2.37, 1.35)
    box(dark, -0.45, 0.041, 4.45, 0.97, 0.18, 1.22)
    box(gold, -0.45, 1.27, 5.74, 2.89, 2.84, 0.36)
    for i in range(12):
        box("f9cd86", -0.45, -3.74 + i * 0.33, i * 0.365, 1.65, 0.45, 0.39)
    for x, y, h in [(3.23, -1.94, 3.55), (3.52, 2.73, 4.41), (-3.24, -2.47, 1.36)]:
        box("aa4c2c", x, y, 0, 1.35, 1.33, 0.59)
        cone("e28b4e", x, y, 0.55, 0.64, 0.56, h, 10)
        for z in [h + 0.31, h + 0.7]:
            box("982d2b", x, y, z, 1.51, 1.54, 0.37)
        cone("ffc453", x, y, h + 0.53, 0.79, 0.79, 0.26)
    palm(-3.91, -0.07, 4.53)
    for x in [-1.99, 1.12]:
        cone("6e3b30", x, -3.22, 0, 0.4, 0.31, 1.31)
        firepit(x, -3.22, 1.29, 0.44)
    rock(3.31, -3.73, 0, 0.61, "aa6645")


def gable(x, y, z, width, depth, height, wall, roof):
    def end(d):
        return [(x - width / 2, y + d, z), (x + width / 2, y + d, z), (x, y + d, z + height)]

    loft(wall, end(depth / 2), end(-depth / 2), 0.018)
    for s in [-1, 1]:

        def panel(dz, s=s):
            return [
                (x, y - depth / 2 - 0.21, z + height + dz),
                (x + s * (width / 2 + 0.35), y - depth / 2 - 0.21, z - 0.21 + dz),
                (x + s * (width / 2 + 0.35), y + depth / 2 + 0.21, z - 0.21 + dz),
                (x, y + depth / 2 + 0.21, z + height + dz),
            ][::s]

        loft(roof, panel(0), panel(0.38), 0.07)


def days():
    island("b09453", "846145", "564447")
    red, deep, trim = "c73335", "84232e", "ffe0ad"
    box(red, -0.93, 1.09, 0.04, 4.79, 5.85, 3.53)
    gable(-0.93, 1.09, 3.48, 4.79, 5.85, 2.03, red, dark)
    for i in [-1, 1]:
        box(trim, -0.93 + 2.29 * i, -1.88, 0, 0.29, 0.26, 3.53)
        box(deep, -0.93 + 0.73 * i, -1.87, 0, 1.41, 0.25, 2.61)
        rod(trim, (-0.93 + 1.36 * i, -2.04, 0.2), (-0.93 - 1.36 * i, -2.04, 2.52), 0.18)
    box(trim, -0.93, -1.90, 2.65, 3.28, 0.28, 0.21)
    box(dark, -0.93, -1.88, 3.57, 1.14, 0.24, 0.82)
    for y in [-0.71, 0.97, 2.65]:
        window(1.49, y, 1.41, 0.84, 0.77, True, fire)
        rod(timber, (1.8, y - 0.47, 1.43), (1.8, y + 0.48, 1.98), 0.17)
    # Galvanized grain silo.
    cone("9599a0", 2.83, 1.77, 0, 1.36, 1.36, 4.67, 12)
    for i in range(4):
        cone(iron, 2.83, 1.77, 0.56 + i * 1.27, 1.4, 1.4, 0.15, 12)
    cone("ac3727", 2.83, 1.77, 4.62, 1.56, 0.37, 0.96, 12)
    cone(steel, 2.83, 1.77, 5.51, 0.46, 0.46, 0.36)
    for i in range(8):
        x, y = -4 + 1.1 * i, -3.94 + 0.1 * i
        if i in [2, 3]:
            continue
        cone(oak, x, y, 0, 0.35, 0.28, 1.31)
        cone("ffbe84", x, y, 1.3, 0.29, 0, 0.64)
    barrel(3.56, -0.76, 0, 0.73, "b4222e")
    box("925033", -0.67, -3.46, 0.01, 1.8, 2.61, 0.07)
    rock(-3.94, -1.36, 0, 0.75)
    fir(-3.97, 2.86, 4.28)


def wheel(x, y, z, r, col, axis="y", depth=0.37):
    w = cone(col, 0, 0, -depth / 2, r, r, depth, 12)
    w.rotation_euler[1 if axis == "x" else 0] = pi / 2
    w.location = (x, y, z)


def zomboid():
    island("849642", "775241", "554345")
    box(iron, 0, -3.18, 0, 9.89, 3.42, 0.07)
    box(steel, 0, -1.48, 0, 9.96, 0.59, 0.2)
    for x in [-4, -1.35, 1.32, 4]:
        box("efe9aa", x, -4.46, 0.08, 1.4, 0.2, 0.08)
    box("b4b193", -0.83, 1.93, 0, 5.28, 4.7, 3.56)
    gable(-0.83, 1.93, 3.52, 5.28, 4.7, 1.77, "d9d4a9", "464764")
    box("9b4738", 0.86, 2.23, 3.81, 0.87, 1.28, 1.84)
    box(dark, 0.86, 2.23, 5.64, 1.09, 1.46, 0.27)
    for x in [-2.33, 0.59]:
        window(x, -0.46, 1.36, 1.17, 1.31, color="242636")
        for k in [-1, 1]:
            rod("b77942", (x - 0.82, -0.85, 2 + k * 0.58), (x + 0.82, -0.85, 2 - k * 0.58), 0.26)
    box("475864", -0.93, -0.53, 0, 1.04, 0.29, 2.49)
    box("ecc691", -0.62, -0.71, 1, 0.14, 0.1, 0.14)
    window(1.86, 1.6, 1.27, 1.33, 1.32, True, lamp)
    broadleaf(3.62, 2.72, 4.19, colors=("713923", "ca4e20", "ff973b"))
    box(dark, -4, -1.85, 0.17, 0.23, 0.23, 4.72)
    box(dark, -3.34, -1.85, 4.82, 1.54, 0.23, 0.26)
    cone(dark, -2.66, -1.85, 4.55, 0.68, 0.23, 0.47)
    cone(lamp, -2.66, -1.85, 4.37, 0.45, 0.43, 0.29)
    # A little yellow pickup parked with one wheel over the line.
    box("d88917", 0.55, -3.15, 0.67, 5.88, 2.41, 1.09, bevel=0.14)
    box("ffba27", 1.08, -3.15, 1.67, 2.55, 2.38, 1.44)
    box("34516a", 1.14, -3.15, 1.86, 2.47, 2.44, 0.94)
    for x in [0.11, 1.46, 2.24]:
        box("ffab22", x, -3.15, 1.8, 0.17, 2.51, 1.08)
    box("ffb22e", 1.11, -3.15, 2.83, 2.8, 2.54, 0.33, bevel=0.06)
    box("ffcf57", 1.11, -3.15, 3.12, 2.28, 2.16, 0.13, bevel=0.04)
    box("4f6266", 0.8, -4.4, 1.6, 0.39, 0.16, 0.13)
    box("503835", -1.24, -3.15, 1.74, 1.95, 2.04, 0.15)
    box(steel, 3.46, -3.15, 0.74, 0.35, 2.59, 0.32)
    for s in [-1, 1]:
        box(lamp, 3.49, -3.15 + s * 0.77, 1.22, 0.17, 0.57, 0.36)
        for x in [-1.39, 2.5]:
            wheel(x, -3.15 + 1.18 * s, 0.67, 0.62, dark)
            wheel(x, -3.15 + 1.37 * s, 0.67, 0.32, steel, depth=0.08)


def vampire():
    island("644c86", "47355e", "332b54")
    wall, roof, glow = "5a527c", "ab133a", "*ff5530"
    for x, y, h, r in [(-2.67, 1.94, 4.15, 1.31), (0.13, 2.18, 5.78, 1.58), (2.91, 1.71, 3.56, 1.19)]:
        cone(wall, x, y, 0, r, r, h)
        for z in [0.12, h - 0.69, h - 0.29]:
            cone("9b86b3", x, y, z, r + 0.14, r + 0.14, 0.27)
        cone(roof, x, y, h, 1.31 * r, 0.14, 2.06 * r, 8)
        cone(gold, x, y, h + 2 * r, 0.16, 0, 0.64)
        for i in range(-1, 2):
            a = i * pi / 4
            box(glow, x + 0.92 * r * sin(a), y - 0.92 * r * cos(a), h - 2.41, 0.43, 0.25, 1.4, i * 45)
    box(wall, 0, -0.55, 0.05, 5.8, 3.13, 3.62)
    for i in range(6):
        box("998abb", -2.51 + i, -1.83, 3.55, 0.64, 0.68, 0.77)
    for i in [-1, 1]:
        box("8c81a8", 1.53 * i, -2.22, 0.19, 0.52, 0.51, 3.11)
        cone(roof, i * 1.53, -2.22, 3.27, 0.61, 0.04, 1.46, 6)
        fir(3.93 * i, -1.46, 3.07)
        crystal(2.27 * i, -3.14, 0.06, 2, 0.67, "e42b54")
    box("271e42", 0, -2.17, 0.07, 2.36, 0.33, 2.17)
    wheel(0, -2.19, 2.1, 1.16, "271e42")
    for x in [-0.52, 0.52]:
        box("9f1b36", x, -2.42, 0.07, 0.96, 0.19, 2.26)
        box(lamp, x * 0.45, -2.57, 1.19, 0.17, 0.14, 0.18)
    crystal(0, -2.59, 2.46, 1.11, 0.37, glow)
    for i in range(3):
        box("ada5bc", 0, -3.93 + i * 0.56, i * 0.24, 3.36 - i * 0.21, 0.65, 0.31)
        box("cb1641", 0, -3.93 + i * 0.56, i * 0.24 + 0.28, 1.26, 0.65, 0.1)


def windblades(x, y, z, length, n, rust=False):
    for i in range(n):
        a = 0.37 + 2 * pi * i / n
        u, v = cos(a), sin(a)

        def pos(radius, offset, u=u, v=v):
            return (x + radius * u + offset * v, y, z + radius * v - offset * u)

        rod(timber, pos(0, 0), pos(length, 0), 0.19)
        blade = ("c04b2d" if i % 2 else "cdbe96") if rust else "f3dfae"
        d = 0.3 if rust else 0.47

        def wing(r, u=u, v=v, d=d, pos=pos):
            px, py, pz = pos(r * length, 0.58 * d)
            return [
                (px + s * v * d * r**0.5, py + t * 0.143, pz - s * u * d * r**0.5)
                for s, t in [(-1, -1), (1, -1), (1, 1), (-1, 1)]
            ]

        loft(blade, wing(0.36), wing(1), 0.026)
        if not rust:
            for j in range(3, 8):
                rod(oak, pos(length * j / 8, -0.06), pos(length * j / 8, d * 1.78), 0.09)
    wheel(x, y - 0.13, z, 0.54, dark)
    wheel(x, y - 0.34, z, 0.36, gold, depth=0.23)


def rust():
    island("ada461", "895036", "6a483f")
    box("743930", 0, 1.07, 0.06, 5.82, 4.61, 3.23)
    for i in range(9):
        x = -2.59 + 0.65 * i
        box(["ab492b", "be5131", "823b2c"][i % 3], x, -1.27, 0.14, 0.61, 0.27, 3.22)
    for i in range(6):
        box("c3562f" if i % 2 else iron, 2.91, -0.83 + 0.77 * i, 0.22, 0.23, 0.7, 3.07)
    box(dark, 0, 1.07, 3.21, 6.15, 5.1, 0.32)
    box(steel, 0, 1.07, 3.49, 6.33, 5.31, 0.21)
    for x in [-1.23, 1.23]:
        rod(iron, (x, 0.47, 3.53), (0, 0.47, 6.71), 0.34)
    rod(dark, (-1.06, 0.47, 4.26), (1.06, 0.47, 4.26), 0.16)
    windblades(0, -0.05, 6.53, 2.74, 9, True)
    window(1.27, -1.44, 1.37, 1.42, 0.75)
    box(steel, -0.99, -1.48, 0.07, 1.26, 0.23, 2.55)
    box(dark, -0.99, -1.62, 1.82, 0.77, 0.12, 0.43)
    barrel(3.45, -1.53, 0, 0.84, "2767a0")
    barrel(2.32, -3.19, 0, 0.73, "317099")
    crate(-3, -2.84, 0, 1.86)
    for j in range(5):
        box(iron, 3.07, 0.49, 0.33 + j * 0.55, 0.19, 1.09, 0.12)
    rock(-4.15, 1.87, 0, 0.87)


def vintage():
    island("c0ba51", "ae7754", "694b42")
    for i in range(7):
        cone("ffe6ad" if i else "97766a", 0, 1.2, i * 0.69, 2.34 - i * 0.116, 2.34 - (i + 1) * 0.116, 0.69, 12)
    cone(oak, 0, 1.2, 1.44, 2.37, 2.37, 0.26, 12)
    cone(timber, 0, 1.2, 4.69, 1.83, 1.77, 0.42, 12)
    cone("965035", 0, 1.2, 5.02, 2.06, 0.18, 1.74, 12)
    cone(plank, 0, 1.2, 6.65, 0.42, 0, 0.44)
    box(oak, 0, -1, 0.01, 1.12, 0.32, 1.59)
    window(1.89, 1.1, 2.16, 0.7, 1.01, True)
    windblades(0, -1.18, 4.68, 3.57, 4)
    wheel(0, -0.71, 4.68, 0.33, timber, depth=1.26)
    fir(-3.09, 2.31, 4.05)
    broadleaf(3.21, 3.12, 3.7)
    box("eaad5d", 0, -3.01, 0.04, 1.46, 3.81, 0.09)
    for s in [-1, 1]:
        for u in range(6):
            for v in range(6):
                x, y = s * (1.38 + u * 0.56), -0.96 - v * 0.63
                h = rng.uniform(0.64, 1.23)
                box("b67525", x, y, 0.05, 0.19, 0.19, h)
                box(rng.choice(["f2a225", "ffdf69", "e8ab24"]), x, y, h - 0.41, 0.35, 0.34, 0.52)
        for y in [-3.17, -1.91]:
            box(timber, s * 0.99, y, 0.1, 0.19, 0.25, 0.73)
        box(plank, s * 0.99, -2.51, 0.59, 0.16, 1.89, 0.21)
    flowers(-2.98, -4.53, "e01b22")


def camp():
    island("ada24c", "9d583b", "523b48")
    for i, (x, y, h) in enumerate(
        [(-3.68, 1.35, 4.71), (-2.43, 3.28, 5.52), (2.89, 3.12, 3.76), (3.94, 1.58, 2.74)]
    ):
        if i % 2:
            fir(x, y, h)
        else:
            broadleaf(x, y, h, colors=("992711", "dd6421", "ffa128"))
    gable(0.23, 1.03, 0.32, 4.96, 4.67, 3.93, "d68226", "ffb632")
    box("a2722a", 0.2, 1.03, 0.01, 5.52, 4.9, 0.35)
    mesh("433143", [(-1.29, -1.42, 0.3), (1.75, -1.42, 0.3), (0.23, -1.42, 3.5)], [(0, 1, 2)], 0)
    for s in [-1, 1]:
        rod(oak, (0.23 + s * 2.52, -1.61, 0.16), (0.23 - s * 0.48, -1.61, 4.87), 0.21)
        rod("edd3aa", (0.23 + s * 2.38, -0.88, 0.8), (0.23 + s * 3.54, -2.35, 0.17), 0.077)
        box(oak, 0.23 + s * 3.54, -2.35, 0.11, 0.24, 0.23, 0.49)
    firepit(-0.44, -3.35, 0.07, 1.04)
    for u in range(2):
        for v in range(3 - u):
            x = 2.1 + 0.51 * v + u * 0.25
            rod(oak, (x, -3.92, 0.29 + u * 0.42), (x, -2.46, 0.29 + u * 0.42), 0.48)
            wheel(x, -3.93, 0.29 + u * 0.42, 0.2, "eaa465", depth=0.07)
    for x, y in [(-3.77, -2.74), (-2.64, -3.69), (3.8, 0.24)]:
        rock(x, y, 0, 0.69, "66627c")
    flowers(-3.63, -1.32, "e64121")


def keeper():
    island("564682", "382856", "29203f")
    for i in range(7):
        x, y, r, h = -3.89 + 1.27 * i, 3.48, 1.39, 1.32 + 2.63 * (0.5 + 0.5 * sin(i * 2.32))
        cone("50416c", x, y, 0, r, 0.73 * r, h, 7)
        cone("796498", x, y, h - 0.15, 0.84 * r, 0.74 * r, 0.4, 7)
    for x, y, z, h, r, c in [
        (-2.33, 1.65, 0, 6.91, 1.41, "00bdda"),
        (-3.24, -0.05, 0, 3.82, 1, "*1cccd1"),
        (-1.03, 0.68, 0, 4.51, 0.81, "719eef"),
        (3.33, 0.32, 0, 3.22, 0.93, "b941cb"),
        (2.76, -0.75, 0, 1.92, 0.57, "*ef52dc"),
        (-3.9, -3.32, 0.1, 1.55, 0.52, "339acc"),
    ]:
        crystal(x, y, z, h, r, c)
    for i in range(7):
        box(oak, -3.99 + 1.33 * i, -2.7, 0.04, 0.56, 2.82, 0.3)
    for y in [-3.73, -1.67]:
        box(steel, 0, y, 0.35, 9.87, 0.27, 0.23)
    # Loaded mine cart.
    for x in [-0.72, 1.29]:
        for y in [-3.78, -1.68]:
            wheel(x, y, 0.97, 0.49, dark)
            wheel(x, y - 0.16, 0.97, 0.24, steel, depth=0.13)
    box("994922", 0.33, -2.72, 1, 3.17, 2.38, 1.57)
    for z in (1.18, 2.41):
        box("df7631", 0.33, -2.72, z, 3.36, 2.55, 0.28)
    for x in [-0.9, 1.57]:
        box("505169", x, -2.7, 1, 0.24, 2.74, 1.71)
    for i in range(5):
        rock(0.29 + cos(i * 1.42) * 0.79, -2.69 + sin(i * 1.4) * 0.39, 2.64, 0.63, "fcad27")
    crystal(0.45, -2.67, 2.39, 1.43, 0.58, "*ffb824")
    for x, y in [(1.21, 1.7), (-3.97, -0.95)]:
        box(oak, x, y, 0, 0.3, 0.31, 2.58)
        box(gold, x, y, 2.39, 0.66, 0.66, 0.33)
        crystal(x, y, 2.55, 1.34, 0.37, fire)


def satisfactory():
    orange, yellow, led = "ff7223", "ffc532", "*33e5ed"
    island("757f93", "495263", "363646")
    for i in [-1, 1]:
        for j in [-1, 1]:
            box("abb0b5", i * 2.43, j * 2.43, 0.01, 4.72, 4.72, 0.15)
    for s in [-1, 1]:
        x = 2.83 * s
        box(dark, x, 1.4, 0.15, 2.37, 3.21, 0.77)
        box(iron, x, 1.4, 0.8, 1.83, 2.68, 4.9)
        box(orange, x, 1.42, 1.33, 2.17, 2.85, 3.29)
        box(dark, x, -0.01, 1.62, 1.16, 0.17, 2.79)
        for k in range(4):
            box(led if k == 3 else steel, x, -0.13, 1.96 + 0.54 * k, 0.98, 0.16, 0.23)
    box(orange, 0, 1.41, 5.61, 8.21, 3.2, 1.22)
    box(dark, 0, 1.41, 6.79, 6.71, 2.75, 0.34)
    box(iron, 0, -0.18, 5.9, 3.22, 0.3, 0.63)
    box(led, 0, -0.39, 6.03, 2.46, 0.1, 0.33)
    for x in [-1, 1]:
        box(snow, 3 * x, 1.49, 6.79, 1.63, 3.24, 0.53)
        for i in range(2):
            y = 0.59 + i * 1.83
            wheel(4.15 * x, y, 2.68, 0.53, dark, "x", 0.55)
            wheel(4.39 * x, y, 2.68, 0.41, yellow, "x", 0.24)
    box(dark, 0, -1.68, 0.18, 2.9, 6.21, 0.99)
    for i in range(7):
        box(steel, 0, -4.34 + i * 0.9, 1.09, 2.65, 0.7, 0.18)
    for i in range(2):
        box(orange, 0, -3.37 + i * 2.66, 1.27, 1.89, 1.8, 1.36)
        for x in [-0.59, 0.59]:
            box(dark, x, -3.37 + i * 2.66, 1.32, 0.19, 1.96, 1.43)
    for x in [-3.16, 3.16]:
        for i in range(3):
            y = -1.36 - i * 1.17
            box(yellow, x, y, 0.18, 2.21, 0.45, 0.13)
        rod(dark, (x, -2.49, 0.2), (x, -2.49, 2.17), 0.24)
        box(orange, x, -2.49, 1.85, 0.41, 0.41, 0.56)
        box(led, x, -2.49, 2.35, 0.31, 0.31, 0.42)


def outpost():
    island("67aa84", "547785", "424769")
    for x, y, h in [(-3.52, 2.56, 5.15), (-3.62, -1.76, 3.42), (3.62, 2.83, 4.19), (3.06, 3.67, 3.47)]:
        fir(x, y, h)
    box("898caf", 0, 0, 0, 6.18, 5.01, 0.41, bevel=0.22)
    for x, y, n in [(-1.33, 0.41, 3), (1.44, -0.29, 2)]:
        box(dark, x, y, 0.31, 2.41, 3.38, n * 1.38 + 0.35)
        for i in range(n):
            z = i * 1.38 + 0.49
            box("8b80d5", x, y, z, 2.57, 3.62, 1.27, bevel=0.15)
            box("292c51", x, y - 1.81, z + 0.22, 2.21, 0.14, 0.82, bevel=0.08)
            for j in [0, 1]:
                box("*6dfcd3" if j or i % 2 else lamp, x - 0.69 + j * 0.56, y - 1.9, z + 0.45, 0.31, 0.13, 0.34)
            box("d1baf9", x + 0.64, y - 1.91, z + 0.48, 0.56, 0.13, 0.27)
        box("c6bbff", x, y, 0.43 + n * 1.38, 2.6, 3.63, 0.36, bevel=0.13)
    for x, y, z in [(-2.39, 1.42, 4.91), (-1.72, 1.42, 4.91)]:
        h = 1.39 if x < -2 else 0.83
        box(dark, x, y, z, 0.21, 0.21, h)
        cone("*f46156", x, y, z + h - 0.03, 0.21, 0.17, 0.26)
    for x in range(-2, 3):
        box("c4c3db", -0.56 + x * 0.72, -2.83 + 0.23 * abs(x), 0, 0.58, 0.68, 0.15)
    flowers(-2.87, -3.38, "f77641")
    rock(3.52, -2.84, 0, 0.71)
    flowers(2.71, -3.67, "aa63de")


def light(name, p, color, energy, size=None):
    source = bpy.data.lights.new(name, "AREA" if size else "SUN")
    source.color = rgb(color)[:3]
    source.energy = energy
    if size:
        source.shape = "DISK"
        source.size = size
    else:
        source.angle = 0.2
    obj(source, p, (0, 0, 0))


def render(key, build, out):
    bpy.ops.wm.read_factory_settings(use_empty=True)
    scene = bpy.context.scene
    scene.render.engine = "CYCLES"
    scene.cycles.samples = 28
    scene.cycles.use_denoising = True
    scene.cycles.max_bounces = 4
    scene.cycles.use_adaptive_sampling = False
    scene.render.threads_mode = "FIXED"
    scene.render.threads = 5
    scene.render.film_transparent = True
    scene.render.resolution_x, scene.render.resolution_y = 288, 252
    scene.render.resolution_percentage = 100
    scene.render.image_settings.file_format = "WEBP"
    scene.render.image_settings.color_mode = "RGBA"
    scene.render.image_settings.quality = 96
    scene.view_settings.view_transform = "Standard"
    scene.world = bpy.data.worlds.new("Skylight")
    scene.world.use_nodes = True
    scene.world.node_tree.nodes["Background"].inputs["Color"].default_value = (0.60, 0.69, 0.97, 1)
    scene.world.node_tree.nodes["Background"].inputs["Strength"].default_value = 0.91
    light("Sun", (-6, -8, 12), "fff1cd", 3)
    light("Bounce", (10, -4, 6), "c5ccff", 810, 11)
    light("Rim", (-3, 7, 11), "ffe5b6", 1350, 7)
    rng.seed(110)
    build()
    center = Vector((0, 0, 1.38))
    camera = bpy.data.cameras.new("Isometric")
    camera.type = "ORTHO"
    scene.camera = obj(camera, center + Vector((15, -19, 14.2)), center)
    bpy.context.view_layer.update()
    local = scene.camera.matrix_world.inverted()
    points = [
        local @ ob.matrix_world @ v.co for ob in scene.objects if ob.type == "MESH" for v in ob.data.vertices
    ]
    low, high = min(v.y for v in points), max(v.y for v in points)
    camera.ortho_scale = max(14.8, (high - low + 1) * 288 / 252, max(abs(v.x) for v in points) * 2 + 0.72)
    scene.camera.location += scene.camera.rotation_euler.to_matrix() @ Vector((0, (high + low) / 2, 0))
    if "--blend" in sys.argv:
        for area in bpy.context.screen.areas:
            if area.type == "VIEW_3D":
                space = area.spaces.active
                space.overlay.show_overlays = False
                space.shading.color_type = "MATERIAL"
                space.region_3d.view_perspective = "CAMERA"
        scene.render.filepath = "//" + key + ".webp"
        bpy.ops.wm.save_as_mainfile(filepath=str(out / (key + ".blend")), compress=True)
    scene.render.filepath = str(out / (key + ".webp"))
    bpy.ops.render.render(write_still=True)


rng = random.Random()
worlds = {
    "7-days-to-die": days,
    "ark-survival-ascended": lambda: ark(True),
    "ark-survival-evolved": lambda: ark(False),
    "conan-exiles": conan,
    "core-keeper": keeper,
    "cs2": cs2,
    "dont-starve-together": camp,
    "enshrouded": enshrouded,
    "factorio": factorio,
    "minecraft": minecraft,
    "minecraft-bedrock": lambda: minecraft(True),
    "palworld": palworld,
    "project-zomboid": zomboid,
    "rust": rust,
    "satisfactory": satisfactory,
    "terraria": terraria,
    "unknown": outpost,
    "v-rising": vampire,
    "valheim": valheim,
    "vintage-story": vintage,
}


if __name__ == "__main__":
    if len(sys.argv) < 2:
        sys.exit("usage: worlds.py OUTPUT_DIRECTORY [--blend] [GAME ...]")
    output = Path(sys.argv[1]).resolve()
    output.mkdir(exist_ok=True, parents=True)
    for key in [k for k in sys.argv[2:] if k != "--blend"] or worlds:
        render(key, worlds[key], output)
