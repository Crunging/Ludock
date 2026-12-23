"""Ludock's miniature landscapes. Optional offline artwork tool using Blender 4.5.

Run with Blender, giving arguments after "--". The panel only reads the WebP renders.
Use --blend to also save editable scenes in a separate output directory.
Coordinates use Z up. Boxes and cones start at the given base height.
An asterisk before a colour turns it into a light source.
"""

import math
import random
import sys
from itertools import pairwise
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


def part(name):
    # Keep the editable Blender files navigable even when a scene uses hundreds of small blocks.
    collection = bpy.data.collections.new(name)
    bpy.context.scene.collection.children.link(collection)
    layer = bpy.context.view_layer
    layer.active_layer_collection = layer.layer_collection.children[collection.name]


def obj(data, p, facing=None):
    o = bpy.data.objects.new(data.name, data)
    bpy.context.collection.objects.link(o)
    o.location = p
    if facing:
        o.rotation_euler = (Vector(facing) - Vector(p)).to_track_quat("-Z", "Y").to_euler()
    return o


def mesh(col, verts, faces, bevel=0.04):
    m = bpy.data.meshes.new(bpy.context.collection.name)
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
foam = "a8f6e4"
oak, timber, plank = "885037", "593739", "c2834d"
iron, dark, steel = "5f687d", "313548", "a8b4ba"
gold, lamp, fire, snow = "f3aa38", "*ffc151", "*ff6b19", "e3f1ff"


def slab(color, outline, bottom, top, inset=0, bevel=0.05):
    lower = [(x * (1 - inset), y * (1 - inset), bottom) for x, y in outline]
    upper = [(x, y, top) for x, y in outline]
    loft(color, lower, upper, bevel)


def ground(outline, turf, earth, rock, depth=1.55):
    slab(rock, outline, -depth, -depth * 0.53, 0.17)
    slab(earth, outline, -depth * 0.62, -0.2, 0.055)
    slab(turf, outline, -0.32, 0, 0.006)


def twig(col, a, b, start, end=0.02):
    diff = Vector(b) - Vector(a)
    o = cone(col, 0, 0, 0, start, end, diff.length, 6, bevel=0)
    o.rotation_euler = diff.to_track_quat("Z", "Y").to_euler()
    o.location = a


def snag(x, y, h, lean=1, bark="47303c"):
    def limb(*nodes):
        for (u, v, z, w), (a, b, c, d) in pairwise(nodes):
            twig(
                bark, (x + lean * u * h, y + v * h, z * h), (x + lean * a * h, y + b * h, c * h), w * h, d * h
            )

    elbow = (0.04, 0, 0.57, 0.045)
    limb((0, 0, 0, 0.096), (-0.02, -0.01, 0.32, 0.066), elbow, (-0.07, 0, 0.8, 0.024), (0.01, 0, 1, 0))
    limb((-0.02, -0.01, 0.32, 0.045), (-0.23, -0.03, 0.48, 0.022), (-0.26, 0, 0.73, 0.005))
    limb((-0.23, -0.03, 0.48, 0.02), (-0.34, 0, 0.55, 0.005))
    limb(elbow, (0.19, -0.05, 0.63, 0.022), (0.28, -0.01, 0.88, 0))
    limb((0.19, -0.05, 0.63, 0.02), (0.35, -0.04, 0.7, 0.004))
    limb((-0.07, 0, 0.8, 0.02), (-0.15, 0.08, 0.89, 0.005))


def glow(x, y, z, color, power, radius=0.6):
    source = bpy.data.lights.new("Glow", "POINT")
    source.color = rgb(color)[:3]
    source.energy = power
    source.shadow_soft_size = radius
    obj(source, (x, y, z))


def fir(x, y, h, z=0, frosted=False, blocks=False):
    box(timber, x, y, z, 0.13 * h, 0.13 * h, 0.64 * h)
    for k, c in enumerate(["1c6252", "258563", "45a167"]):
        a, radius = z + h * (0.18 + k * 0.21), h * (0.31 - 0.05 * k)
        if blocks:
            box(c, x, y, a, 1.75 * radius, 1.75 * radius, h * 0.33)
            if frosted:
                box(snow, x, y, a + h * 0.32, 1.82 * radius, 1.82 * radius, 0.26)
        else:
            cone(c, x, y, a, radius, 0, h * 0.42, 7)
            if frosted:
                cone(snow, x, y, a + 0.09 * h, radius * 0.85, 0, 0.36 * h, 7)


def broadleaf(x, y, h, z=0, colors=("317946", "60a643", "a6ce45")):
    box(oak, x, y, z, h * 0.16, h * 0.16, 0.74 * h)
    for k, (dx, dy, dz, s) in enumerate(
        [(0, 0, 0.42, 0.64), (-0.06, -0.06, 0.58, 0.59), (0.05, 0, 0.77, 0.42)]
    ):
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
    # Exposed grass and stone blocks, with the stream cut into the near bank.
    bank = (
        ("96dbe5", "d4f3fb", "525d78", "667897", "333f56")
        if bedrock
        else ("68ac3b", "91c64b", "985532", "ad623b", "624251")
    )
    for j, (start, end) in enumerate(
        [(-3, 3), (-5, 4), (-5, 5), (-5, 5), (-5, 5), (-5, 5), (-5, 5), (-5, 4), (-4, 4), (-3, 2)]
    ):
        for i in range(start, end):
            x, y = i + 0.5, j - 4.5
            h = rng.choice([0.6, 0.83, 1.06])
            base = rng.choice([-1.74, -1.95, -1.95, -2.26])
            if 0 < j < 9 and start + 1 < i < end - 2:
                base = -1.78
            pond = i >= max(1, j + 1) and j <= 3
            top = -0.25 if pond else 0
            box(bank[-1], x, y, base, 0.997, 0.997, -base - 1.09, bevel=0.015)
            box(bank[2 + (i + j) % 2], x, y, -1.27, 0.998, 0.998, 1.3 - h, bevel=0.015)
            col = bank[1] if (i + 2 * j) % 3 == 0 else bank[0]
            if pond:
                col = "83cedf" if bedrock else ("32acbe" if i % 2 else "309dc0")
            box(col, x, y, -h, 1, 1, h + top, bevel=0.017)
            if pond and j == 0:
                box("73dff6" if bedrock else "419dc9", x, y - 0.55, base - 0.13, 1, 0.18, -base - 0.13)
                box(foam, x + 0.19, y - 0.65, -1.28, 0.17, 0.08, 0.93)
            elif pond and (i + j) % 3 == 0:
                box("d1f4fe", x, y, top, 0.51, 0.13, 0.05)

    part("Woodland")
    if bedrock:
        for x, y, h in [(-3.53, 0.61, 6.48), (-2.52, 2.74, 5.16), (2.44, 3.01, 5.73), (-4.04, -2, 2.84)]:
            fir(x, y, h, frosted=True, blocks=True)
        box(snow, 3.88, 0.43, 0, 1.17, 1.4, 0.63)
    else:
        broadleaf(-3.28, 1.55, 6.2)
        broadleaf(2.46, 3.12, 4.86, colors=("205638", "347e43", "6caa39"))
        broadleaf(-3.98, -1.12, 2.92)
        box("5faa3d", 3.86, 0.43, 0, 1.31, 1.37, 1.06)
        flowers(-3.04, -2.94)
        flowers(0.59, -2.98, "ffffdf")
    for x, y in [(-1, -2), (-1, -3), (-0.51, -3.7), (-0.14, -4.5)]:
        box("948b8c" if bedrock else "e4ad54", x, y, 0.01, 1.36, 1, 0.067)

    part("Cabin")
    walls = ("50627a", "667787") if bedrock else ("b46732", "ca813b")
    box(timber, 0.35, 0.1, 0, 5.15, 4.22, 3.1)
    for k in range(6):
        box(walls[k % 2], 0.35, 0.1, k * 0.49 + 0.05, 5.26, 4.3, 0.44)
    for x in (-2.24, 2.92):
        for y in (-2, 2.25):
            box(timber, x, y, 0, 0.48, 0.48, 3.1)
    box(timber, -0.85, -2.12, 0.02, 1.21, 0.21, 2.41)
    box(oak, -0.85, -2.22, 0.1, 0.94, 0.21, 2.07)
    box(lamp, -0.85, -2.35, 1.41, 0.59, 0.1, 0.59)
    box(gold, -0.54, -2.4, 0.92, 0.15, 0.13, 0.15)
    window(1.38, -2.08, 0.98, 1.3, 1.31)
    window(3, 0.12, 0.98, 1.61, 1.31, True)
    box("a5a29a", -0.88, -2.53, 0.04, 1.78, 0.72, 0.26)

    part("Roof and chimney")
    roof = ("1d536b", "277993", "40b8bc", "58bfc3") if bedrock else ("a5391f", "c34922", "e36226", "f6892d")
    for k, c in enumerate(roof):
        box(c, 0.36, 0.1, 2.94 + k * 0.59, 6.42, 5.7 - 1.43 * k, 0.68)
        if bedrock:
            extent = 5.72 - 1.43 * k
            box(snow, 0.36, 0.1, 3.57 + k * 0.59, 6.51, extent, 0.16)
            if k < 3:
                box(snow, -0.85, 0.36 - extent / 2, 3.68 + k * 0.59, 3.31 - k * 0.57, 0.72, 0.24)
            if k == 0:
                for x, h in [(1.88, 0.47), (2.25, 1.02), (2.52, 0.71), (-2.59, 0.88)]:
                    box("a8edff", x, -2.77, 3.71 - h, 0.139, 0.18, h)
        elif k < 3:
            for i in range(3):
                box(
                    "91311f" if k == 0 else "b4411a",
                    -2.01 + i * 1.6 + k * 0.44,
                    -2.76 + 0.715 * k,
                    3.12 + k * 0.59,
                    0.72,
                    0.064,
                    0.21,
                )
    box(iron, 1.54, 0.93, 3.74, 0.88, 0.91, 2.15)
    box("8b8891", 1.54, 0.93, 5.76, 1.18, 1.21, 0.37)
    box(dark, 1.54, 0.93, 6.12, 0.76, 0.79, 0.05)
    for x, y, z, s in [(1.56, 0.94, 6.36, 0.51), (1.68, 1.06, 6.95, 0.41), (2.17, 1.09, 7.42, 0.27)]:
        box("cad4d9", x, y, z, s, s, s)
    for x, y in [(-1.9, -3.64), (0.64, -4.23), (-2.63, -3.51)]:
        box(oak, x, y, 0, 0.2, 0.2, 0.91)
        box(lamp, x, y, 0.88, 0.26, 0.26, 0.39)
    glow(-0.71, -2.46, 1.41, "ffac48", 43)
    if bedrock:
        # A pick left standing in the ice.
        rod(plank, (2.12, -3.12, -0.23), (2.71, -2.98, 1.76), 0.17)
        for s in [-1, 1]:
            rod(steel, (2.71, -2.98, 1.66), (2.71 + s * 0.68, -2.98, 1.63 - s * 0.22), 0.23)
            box(steel, 2.71 + s * 0.68, -2.98, 1.34 - s * 0.22, 0.22, 0.23, 0.43)
        light("Blue hour", (9, 6, 9), "66c7ff", 1137, 7)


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
    ground(
        [
            (-5.04, -4.26),
            (-2.83, -4.27),
            (-1.75, -4.96),
            (0.17, -4.68),
            (1.13, -4.27),
            (4.48, -4.34),
            (4.26, -3.05),
            (5.36, -1.23),
            (4.87, 1.83),
            (4.34, 2.42),
            (4.59, 3.39),
            (3.41, 4.24),
            (-3.11, 4.41),
            (-4.61, 2.83),
            (-4.43, 0.78),
            (-5.29, -0.14),
            (-4.79, -2.03),
        ],
        "986144",
        "6e4a3c",
        "453741",
    )
    for x, y, r in [
        (3.21, -0.63, 0.84),
        (4.39, 0.33, 0.76),
        (-4.36, -0.93, 0.66),
        (-1.1, -4.33, 0.49),
        (-2.1, -4.14, 0.51),
    ]:
        rock(x, y, 0, r, "443947")
    for i in range(11):
        x, y = rng.uniform(-3.94, 3.78), rng.uniform(-3.47, 3.31)
        box("b47752", x, y, 0.01, 1.21, 0.95, 0.09, 23 * i)
    glow(-2.2, -2.13, 1.66, "ff8119", 89)

    part("Furnace and tanks")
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

    part("Conveyor")
    box(dark, 0, -3.35, 0.12, 9.7, 1.48, 0.54)
    for i in range(12):
        box(iron, -4.4 + i * 0.8, -3.35, 0.6, 0.61, 1.37, 0.21)
        if i % 4 < 2:
            box("ce6923", -4.4 + i * 0.8, -3.35, 0.77, 0.7, 0.8, 0.67)
            box(gold, -4.4 + i * 0.8, -3.35, 1.37, 0.17, 0.82, 0.1)
    for x in [-4.7, 4.7]:
        box(gold, x, -3.35, 0, 0.4, 1.62, 0.89)

    part("Loader")
    # A bent pick-and-place arm reaches over the near belt.
    cone(dark, 3.56, -1.58, 0, 0.94, 0.98, 0.71)
    cone("cf6e24", 3.56, -1.58, 0.65, 0.83, 0.66, 0.56)
    for x in [3.23, 3.93]:
        rod("d0831e", (x, -1.51, 0.92), (x + 0.27, -1.97, 3.71), 0.34, 0.52)
    rod(dark, (3.53, -1.57, 0.97), (3.86, -1.98, 3.66), 0.22)
    rod(gold, (3.81, -1.96, 3.64), (2.35, -3.34, 2.63), 0.47)
    for x, y, z in [(3.85, -1.97, 3.63), (2.35, -3.34, 2.63)]:
        wheel(x, y, z, 0.47, dark, "x", 1.23)
        wheel(x + 0.63, y, z, 0.27, "d5802a", "x", 0.09)
    for s in [-1, 1]:
        rod(iron, (2.28 + s * 0.27, -3.35, 2.53), (2.23 + s * 0.62, -3.35, 1.78), 0.2)
        rod(steel, (2.23 + s * 0.62, -3.35, 1.78), (2.23 + s * 0.34, -3.35, 1.31), 0.16)
    for x, y, h in [(-3.87, 2.06, 5.21), (1.62, 3.41, 4.42)]:
        for z in (0.46, h - 0.44):
            cone("ca763b", x, y, z, 0.33, 0.33, 0.21)
        cone(iron, x, y, 0, 0.22, 0.22, h)
        rod("ac6642", (x, y, h - 0.16), (x + 1.06, y, h - 0.16), 0.29)
    for y in (2.88, 0.39):
        rod(iron, (2.97, y, 2.83), (1.33, y, 2.83), 0.33)


def sea(outline, color, deep):
    slab(deep, outline, -1.24, -0.28, 0.13)
    slab(color, outline, -0.41, 0.01, 0.015)


def crest(x, y, z, length, c=foam):
    mesh(
        c,
        [
            (x - length * 0.58, y - 0.15, z),
            (x, y - 0.24, z),
            (x + length * 0.45, y + 0.24, z),
            (x - 0.1, y + 0.13, z + 0.22),
        ],
        [(0, 1, 3), (1, 2, 3), (0, 3, 2)],
        0,
    )


def valheim():
    sea(
        [
            (-5.2, -3.14),
            (-4.31, -4.38),
            (-3.47, -4.21),
            (-2.47, -5.07),
            (-0.73, -4.93),
            (0.06, -5.63),
            (2.93, -5.46),
            (3.08, -4.85),
            (4.31, -4.69),
            (5.54, -3.46),
            (5.19, -2.31),
            (6.11, -0.94),
            (5.17, 0.02),
            (4.87, 3.17),
            (3.35, 4.28),
            (0.12, 4.28),
            (-0.96, 4.92),
            (-3.27, 4.69),
            (-5.26, 2.83),
            (-5.41, -1.38),
        ],
        "327eaf",
        "305278",
    )
    bluff = [
        (-5.26, 1.49),
        (-4.43, 0.03),
        (-3.18, -0.27),
        (-1.82, -0.89),
        (0.22, -0.07),
        (1.35, 1.12),
        (1.12, 2.49),
        (0.41, 4.29),
        (-3.42, 4.76),
        (-4.99, 3.64),
    ]
    slab("5a6a8a", bluff, -0.04, 1.18)
    slab("cee9fc", bluff, 1.08, 1.59)
    for x, y, h in [(-3, 3.11, 4), (-1.67, 3.24, 6.1), (-0.29, 2.22, 3.2)]:
        cone("7781a5", x, y, 1.4, 1.89, 0.74, h * 0.65, 5, 20)
        cone(snow, x, y, 1.4 + h * 0.61, 0.92, 0.05, h * 0.4, 5, 20)
    fir(-4.26, 0.63, 4.62, 1.51, True)
    fir(-1.52, 0.32, 3.4, 1.52, True)
    rock(3.29, 3.19, 0, 1.35, "647189")
    rock(3.17, 3.24, 0.76, 0.99, snow)
    rock(3.99, 2.51, 0, 0.63, "8492af")
    rock(2.16, 2.79, 0, 0.77, "99b0c7")
    for x, y, w in [
        (-3.26, -3.97, 0.98),
        (-1.96, -4.29, 1.27),
        (-0.17, -4.23, 1.24),
        (0.73, -5.11, 1.21),
        (2.94, -3.42, 1.56),
        (3.6, -4.14, 0.82),
        (4.12, 0.37, 0.89),
        (4.72, -2.18, 1.33),
        (2.83, 2.07, 1.17),
        (-3.67, -1.31, 1.26),
    ]:
        crest(x, y, 0.03, w)
        crest(x + 0.41, y - 0.26, 0.02, w * 0.67, "66bcd1")

    part("Hull and shields")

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
        rod("e4b87d", ship(sign * 2.6, 0, 5.89), ship(sign * 3.24, 0, 1.08), 0.073)
        crest(*ship(sign * 3.81, -0.33, 0.1), 1.3, "c1edee")
    # Carved prow leans out above the wake.
    rod("c77532", ship(4.12, 0, 2.54), ship(4.07, 0, 3.19), 0.46)
    rod("ef9933", ship(3.86, 0, 3.25), ship(4.99, 0, 3.29), 0.51)
    box(dark, *ship(4.22, -0.26, 3.29), 0.13, 0.09, 0.16)
    twig(gold, ship(4.06, 0, 3.44), ship(3.66, 0, 4.1), 0.23)
    box(gold, *ship(-4.15, 0, 2.48), 0.52, 0.45, 0.62, 12)

    part("Striped sail")
    rod(timber, ship(0, 0, 0.8), ship(0, 0, 6.59), 0.24)
    rod(timber, ship(-2.78, 0, 5.83), ship(2.78, 0, 5.83), 0.2)
    mesh(
        "ea422a",
        [
            ship(0, 0, 6.14),
            ship(0, 0, 6.74),
            ship(-0.94, 0.26, 6.71),
            ship(-2.1, 0.04, 6.97),
            ship(-1.73, 0.12, 6.61),
            ship(-2.21, 0.07, 6.31),
            ship(-0.94, 0.26, 6.12),
        ],
        [(0, 1, 2, 6), (2, 3, 4, 5, 6)],
        0,
    )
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
    sea(
        [
            (-4.73, -2.39),
            (-2.41, -4.64),
            (-0.14, -4.26),
            (1.91, -4.73),
            (3.84, -4.29),
            (5.24, -1.96),
            (4.56, 0.44),
            (5.14, 2.41),
            (3.27, 4.96),
            (-2.87, 4.34),
            (-5.46, 1.73),
        ],
        "35c3ca",
        "3162a2",
    )
    beach = [
        (-4.8, -1.92),
        (-2.65, -3.12),
        (-1.67, -3.09),
        (-0.12, -3.84),
        (2.28, -2.97),
        (2.99, -0.93),
        (2.26, 0.73),
        (3.5, 3.18),
        (-2.86, 3.91),
        (-4.92, 1.3),
    ]
    slab("ffd18e", beach, 0, 0.7)
    slab("8bd058", [(x * 0.91, y * 0.89) for x, y in beach], 0.63, 1.09)
    for x, y, h in [(-3.06, 1.86, 3.24), (-1.38, 2.84, 5), (0.49, 2.86, 5.98), (2.11, 2.24, 4.17)]:
        cone("4c9391", x, y, 1, 1.46, 1.01, h, 7)
        cone("8ad868", x, y, h + 0.81, 1.17, 0.97, 0.52, 7)
        for k in range(3):
            twig(
                "3e9a68",
                (x + 0.53 + 0.27 * k, y - 0.62, h + 1.13),
                (x + 0.77 + 0.18 * k, y - 0.77, h - 0.78 + 0.49 * k),
                0.17,
            )

    part("Falls")
    # A waterfall in two drops, feeding the lagoon below the nest.
    for x, y, z, w, h in [
        (0.88, 1.81, 4.18, 1.53, 2.86),
        (1.57, 1.24, 3.77, 1.58, 0.57),
        (2.11, 0.93, 0.13, 1.53, 3.97),
    ]:
        box("36cbe6", x, y, z, w, 1.28, h, bevel=0.15)
        box("8bf3ff", x + 0.29, y - 0.64, z, 0.24, 0.07, h - 0.21)
    for i in range(6):
        rock(2.69 + cos(i) * 0.81, 0.44 + sin(i) * 0.76, 0, 0.78, foam)
    palm(-3.47, -0.91, 4.07, 1)
    palm(3.41, 2.14, 3.32, 0)

    part("Nest")
    for i in range(11):
        a = 2 * pi * i / 11
        x, y = cos(a), sin(a)
        twig(
            "f4ba37" if i % 2 else "e7733c",
            (-0.72 + 1.14 * x, -1.21 + 1.14 * y, 1.08),
            (-0.72 + 2.22 * x, -1.21 + 2.06 * y, 1.38 + i % 3 * 0.36),
            0.54,
        )
    for i, (ra, rb, c) in enumerate(
        [
            (1.1, 1.5, "db4486"),
            (1.5, 1.58, "ff94b2"),
            (1.58, 1.41, "ffbcb8"),
            (1.41, 1.09, "fff4c2"),
            (1.09, 0.63, "fff4da"),
            (0.63, 0.04, "fff4da"),
        ]
    ):
        cone(c, -0.72, -1.21, 1.16 + i * 0.63, ra, rb, 0.63, 12, bevel=0.01)
    for a, z, r in [
        (-0.73, 2.98, 0.28),
        (0.11, 2.49, 0.21),
        (0.66, 3.55, 0.38),
        (1.54, 2.91, 0.32),
        (2.25, 2.53, 0.23),
    ]:
        size = 1.58 - 0.27 * (z - 2.42) if z < 3.05 else 1.41 - 0.51 * (z - 3.05)
        mark = cone("e24286", 0, 0, -0.11, r, r, 0.166, 4, 45, bevel=0.02)
        mark.location = (-0.72 + size * sin(a), -1.21 - size * cos(a), z)
        mark.rotation_euler = (
            Vector((sin(a), -cos(a), 0.27 if z < 3 else 0.52)).to_track_quat("Z", "Y").to_euler()
        )
    for i in [-1, 1]:
        twig("9fdb45", (-0.72, -1.21, 4.8), (-0.72 + i * 0.78, -1.3, 5.4 - i * 0.31), 0.21)
    for x, y in [(3.94, -2.66), (1.24, -3.88), (-2.24, -3.59), (4.19, -0.1)]:
        crest(x, y, 0.044, 1.22)
    flowers(1.23, -1.97, "ff708d", 1.06)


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


def crags(outline, colors, depth):
    # The exposed rock ends at a different height under each ledge.
    rim = [(x, y, -0.15) for x, y in outline]
    foot = [(x * 0.74, y * 0.74, -depth * (0.64 + 0.43 * rng.random())) for x, y in outline]
    for i in range(len(rim)):
        a, b = rim[i - 1], rim[i]
        c, d = foot[i - 1], foot[i]
        mesh(colors[i % len(colors)], [a, c, b], [(0, 1, 2)], 0)
        mesh(colors[(i + 1) % len(colors)], [b, c, d], [(0, 1, 2)], 0)
    mesh(
        colors[0],
        foot + [(-0.2, 0.1, -depth)],
        [(i, (i - 1) % len(foot), len(foot)) for i in range(len(foot))],
        0,
    )


def enshrouded():
    mesa = [
        (-4.86, -1.44),
        (-3.04, -3.21),
        (-2.47, -2.92),
        (-1.55, -3.83),
        (0.22, -3.79),
        (2.3, -3.15),
        (3.8, -1.92),
        (4.56, -0.06),
        (4.97, 3.16),
        (3.2, 4.21),
        (-0.75, 4.88),
        (-4.65, 3.22),
    ]
    crags(mesa, ("27546f", "3a6780", "38486a"), 2.63)
    slab("537a65", mesa, -0.41, 0.0)

    part("Shroud")
    # The shroud rolls up the foot of the ruined staircase.
    for i in range(16):
        x = -4.47 + i * 0.61
        y = -4.29 + 0.146 * x * x + 0.45 * (i % 3)
        for j in range(2):
            rock(
                x,
                y - 0.34 * j,
                -1.22 - 0.46 * j + rng.random() * 0.49,
                1.46 - 0.26 * j,
                ("40bdc8", "67d8d7", "84dcec")[i % 3],
            )
    glow(0.25, -4.78, 0.58, "22e6ff", 105)
    for x, y, z in [(-2.42, -3.78, 0.38), (0.23, -4.39, 0.08), (3.38, -2.47, 0.13)]:
        twig("88e9ec", (x, y, z - 0.73), (x + 0.68, y, z + 0.72), 0.49, 0.21)
        twig("88e9ec", (x + 0.68, y, z + 0.72), (x - 0.02, y, z + 1.62), 0.21)
    for x, y, h in [(-3.96, 2, 5), (-1.86, 3.72, 3.7), (3.83, 3.21, 5.6)]:
        fir(x, y, h)

    part("Shrine")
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

    part("Brazier")
    cone("313849", 0, -0.51, 1.19, 1, 0.58, 0.59)
    cone(gold, 0, -0.51, 1.75, 1.08, 1.26, 0.39)
    firepit(0, -0.53, 2.1, 1.24)
    glow(0.47, -1.18, 3.34, "ff921d", 416)
    for x, y, w in [(-2.66, 0.58, 1.17), (2.67, 0.43, 0.8), (-0.59, 0.94, 0.65)]:
        z = 5.98 if abs(x) > 1 else 7.29
        rock(x, y + 0.25, z - 0.23, w, "739741")
        for i, d in enumerate([1, 0.69, 0.48]):
            u = x - 0.31 + 0.43 * i
            twig("599155", (u, y - 0.28, z + 0.11), (u - 0.31, y - 0.49, z - 1.91 * w * d), 0.22)
    for x, y, h in [(-3.6, -2, 1.6), (-2.74, -3.43, 1), (3.88, -2, 1.29), (2.87, -2.49, 0.83)]:
        crystal(x, y, -0.53, h + 0.62, 0.39, "72e9f4")
    for i, (x, y) in enumerate([(-2.69, -2.48), (2.29, -3.39), (-2.31, -3.37)]):
        box("748899", x, y, 0.42 - i * 0.25, 1.12, 1, 0.43, 24 + i * 27)


def terraria():
    # A cutaway into the rock beneath the living tree.
    roots = [
        (-4.57, -2.38),
        (-2.85, -3.61),
        (-1.48, -4.38),
        (1.88, -4.38),
        (3.21, -3.49),
        (4.38, -2.71),
        (4.77, -0.45),
        (3.49, 3.57),
        (0.81, 4.36),
        (-1.11, 3.71),
        (-3.49, 4.14),
        (-4.8, 0.14),
    ]
    crags(roots, ("864741", "954b3e", "6e3444"), 3.69)
    slab("7c452f", roots, -0.94, -0.22, 0.018)
    slab("91c638", roots, -0.34, 0.01)
    box("261e34", 0.12, -4.37, -2.43, 2.83, 0.38, 1.74)
    for x in [-1.32, 1.54]:
        box(oak, x, -4.56, -2.47, 0.23, 0.31, 1.79)
        rock(x, -4.59, -2.31, 0.41, "77433d")
    box(plank, 0.13, -4.55, -0.87, 3.63, 0.38, 0.33)
    for x in [-0.92, -0.26]:
        rod("dab16a", (x, -4.68, 0.11), (x, -4.68, -2.45), 0.076)
    for i in range(6):
        rod(plank, (-0.99, -4.74, -i * 0.43), (-0.19, -4.74, -i * 0.43), 0.112)
    for i in range(3):
        crystal(0.29 + i * 0.32, -4.47, -2.38, 0.62 + 0.66 * (i % 2), 0.24, "20c8af")
    glow(0.69, -4.76, -1.5, "1effc4", 24)
    for x, y in [(3.25, -3.21), (4.28, -1.39), (-3.13, -3.11)]:
        rock(x, y, -1.57, 0.52, "bf7544")
    for x in [-2.96, -2.57, -1.72, 1.83, 2.57]:
        y = -4.32 + max(abs(x) - 1.7, 0) * 0.6
        twig("814632", (x, y, -0.13), (x - 0.14, y + 0.48, -2.37), 0.31)
        twig("935030", (x, y, -0.41), (x + 0.42, y + 0.01, -1.47), 0.12)

    part("Living tree")
    for i in range(5):
        box("885248", -0.8 + i * 0.37, 1.49, 0.1, 1.7, 1.7, 4.24 + i * 0.4, 13 * i)
    for x, y in [(2.51, 0.16), (-2.82, -0.93), (1.31, -1.86), (-0.99, -1.99)]:
        twig("894834", (x * 0.52, y * 0.51, 2.76), (x, y, 0), 0.56, 0.48)
        twig("884632", (x, y, 0.3), (x * 1.26, y * 1.13, 0.07), 0.37)
    for i in range(10):
        a = 2 * pi * i / 10
        x, y = cos(a) * 2.58, 1.34 + sin(a) * 1.87
        cone(["46963b", "659e29", "5faa35"][i % 3], x, y, 3.72 + i % 2 * 0.26, 1.3, 1.73, 1, 8)
        cone(["75c42b", "a4d839", "51b749"][i % 3], x, y, 4.71 + i % 2 * 0.26, 1.72, 0.48, 1.4, 8)
    for x, y, r, z in [(-1.36, 1.34, 2.56, 6.79), (1.64, 1.59, 2.22, 5.83), (0.31, 0.49, 2.48, 6.18)]:
        cone("89c732", x, y, z - 1.28, r - 0.4, r, 1.31)
        cone("a8db3e", x, y, z, r, 0.37 * r, 1.19)
    for x, y, h in [(2.21, -0.91, 1.47), (2.95, -0.68, 2.63), (-2.52, -1.16, 1.91), (-2.96, -0.49, 1.2)]:
        twig("56a638", (x, y, 4.67), (x, y, 4.1 - h), 0.21, 0.08)
        for j in range(3):
            twig(
                "83c337",
                (x, y, 4.31 - 0.27 * h * j),
                (x + 0.42 * (-1) ** j, y - 0.18, 4.19 - 0.27 * h * j),
                0.2,
            )
    box("96603d", -0.22, 0.08, 0, 2.96, 2.81, 4.48)
    window(1.31, 0.14, 1.84, 1, 1.02, True)
    box(timber, -0.17, -1.43, 0, 1.4, 0.32, 2.6)
    box(lamp, -0.17, -1.61, 1.29, 0.84, 0.18, 0.94)
    box("a34b27", -0.17, -1.63, 2.61, 2.52, 0.99, 0.45)

    part("Mushrooms")
    for x, y, h in [(-3.11, -1.94, 2.17), (2.51, -2.33, 1.48), (3.62, -1.68, 2.58)]:
        cone("fae6b0", x, y, 0, 0.18 * h, 0.14 * h, 0.62 * h)
        cone("b82735", x, y, 0.58 * h, 0.59 * h, 0.56 * h, 0.12 * h)
        cone("f43844", x, y, 0.69 * h, 0.56 * h, 0.16 * h, h * 0.32)
        box("fffcec", x - 0.06 * h, y - 0.39 * h, 0.75 * h, h * 0.25, h * 0.18, h * 0.16, 6)
    for x, y, size in [(-2.06, -3.31, 0.38), (3.55, -1.38, 0.58), (-1.83, -1.14, 0.34)]:
        rock(x, y, 0, size, "56a124")
    flowers(-1.43, -3.39)
    flowers(1.42, -3.6, "fafafa")
    glow(0.1, -2.08, 1.2, "ffab49", 57)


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


def glacier():
    sea(
        [
            (-5.56, -1),
            (-4.1, -3.89),
            (-2.71, -4.05),
            (-1.76, -5.15),
            (0.98, -4.15),
            (3.36, -5.26),
            (5.35, -2.77),
            (4.39, -1.23),
            (5.81, 0.61),
            (4.73, 3.36),
            (2.64, 4.19),
            (-3.94, 4.43),
        ],
        "327f9d",
        "273a6b",
    )
    for x, y, r, h in [
        (-3.27, 1.65, 2.37, 2.72),
        (-0.68, 1.49, 2.94, 2.1),
        (2.36, 1.99, 2.7, 2.47),
        (2.64, -1.17, 1.64, 1.39),
        (-2.36, -1.85, 2.12, 1.09),
    ]:
        cone("596282", x, y, 0, r, r * 0.81, h, 6, 12)
        cone("9acedc", x, y, 0.55 * h, r * 0.93, r * 0.82, h * 0.32, 6, 12)
        cone(snow, x, y, 0.92 * h, 0.94 * r, 0.84 * r, 0.54, 6, 12)
    for x, y, h in [(-3.56, 1.06, 4.09), (2.29, 2.41, 3.38), (-2.93, -1.72, 2.16)]:
        fir(x, y, h, 2.84 if y > 0 else 1.42, True)
    for x, y, r in [
        (-3.39, -3.44, 0.68),
        (-1.68, -4.13, 0.74),
        (2.42, -3.63, 0.78),
        (3.63, -3.41, 0.89),
        (4.69, 0.35, 0.91),
        (0.47, -2.54, 0.63),
    ]:
        cone("b8efff", x, y, 0, r, r * 0.87, 0.38, 5, x * 10)
    for x, y, h in [(3.13, 1.15, 3.49), (3.9, 1.51, 2.69), (3.25, 2.77, 4.14), (-0.94, 3.47, 4.78)]:
        crystal(x, y, 1.97, h, 0.86, "8dc6ec")
    for x, y, z, h in [(-1.53, -1.94, 1.4, 1.23), (2.06, -1.44, 1.64, 1.66), (2.81, -1.74, 1.65, 0.89)]:
        crystal(x, y, z, h, 0.43, "f5a139")


def atoll():
    sea(
        [
            (-5.51, -2.3),
            (-3.97, -4.13),
            (-2.31, -4.88),
            (-0.66, -4.76),
            (2.57, -5.52),
            (4.4, -4.33),
            (5.43, -1.48),
            (4.8, -0.29),
            (5.86, 1.07),
            (4.77, 3.41),
            (1.26, 5.02),
            (-2.59, 4.33),
            (-5.46, 1.96),
        ],
        "37bac7",
        "22628b",
    )
    for x, y, r, h in [
        (-2.8, 2.17, 2.66, 2.67),
        (-0.21, 1.67, 3.3, 1.82),
        (-2.12, -0.59, 2.36, 1.48),
        (3.14, 1.85, 2.01, 1.31),
        (3.78, 0.29, 1.24, 0.61),
    ]:
        cone("365375", x, y, -0.14, r, r * 0.83, h, 7)
        cone("a5c844", x, y, h - 0.18, r * 0.94, r * 0.79, 0.46, 7)
        cone("e3c083", x, y, 0.04, r * 1.13, r * 0.91, 0.4, 7)
    palm(-2.89, 1.47, 3.84, 2.8)
    palm(3.24, 1.56, 3.39, 1.51)
    flowers(-2.42, -1.94, "ff5729", 1.66)
    # Ribs of a giant fossil poking out of the sand.
    cone("f0c678", 1.43, -2.38, 0, 2.17, 1.83, 0.51, 8)
    for i in range(5):
        x, z = 0.15 + i * 0.72, 2.39 - 0.26 * i
        for sign in [-1, 1]:
            y = -2.33 + sign * (1.13 - i * 0.11)
            twig("f5ddb3", (x, y, 0.31), (x + 0.14, y, z - 0.63), 0.23, 0.16)
            twig("ffeaca", (x + 0.14, y, z - 0.63), (x + 0.22, y - 0.64 * sign, z), 0.16)
    for x, y in [(-3.59, -3.26), (-1.94, -3.66), (4.23, -1.37), (2.76, -4.47), (-0.06, -4.31)]:
        crest(x, y, 0.05, 1.09)
    for x, y, h in [(-2.19, -0.91, 1.97), (-1.68, -1.66, 1.18), (2.4, 1.03, 1.44)]:
        crystal(x, y, 1.46, h, 0.49, "2ed8df")


def ark(ascended):
    beam = "*ffac29" if ascended else "*29edde"
    if ascended:
        glacier()
    else:
        atoll()

    part("Obelisk")
    glow(0, -0.56, 4.55, beam[1:], 266)
    cone(dark, 0, 0.54, 1.9, 1.89, 1.49, 0.48, 6)
    cone(beam, 0, 0.54, 2.33, 1.38, 1.34, 0.24, 6)
    cone("253657", 0, 0.54, 2.56, 1.11, 0.8, 0.25, 6)
    # Split pillars frame the suspended gem.
    for sign in [1, -1]:
        x = sign * 1.41
        rod("36435b", (0.22 * sign, 0.54, 2.99), (x, 0.54, 5.5), 0.61, 0.95)
        rod(steel, (x, 0.54, 5.5), (0.32 * sign, 0.54, 8.17), 0.51, 0.87)
        rod(beam, (x, 0.051, 5.45), (0.37 * sign, 0.051, 7.99), 0.16)
    crystal(0, 0.57, 4.09, 2.91, 0.77, beam)


def cs2():
    ground(
        [
            (-4.86, -3.02),
            (-3.9, -4.07),
            (-2.17, -4.31),
            (-1.1, -4.84),
            (2.56, -4.64),
            (4.37, -4.02),
            (4.24, -2.78),
            (5.07, -2.25),
            (4.11, 0.81),
            (4.11, 3.01),
            (3.2, 4.17),
            (-2.32, 4.27),
            (-4.68, 3.31),
        ],
        "e8ae67",
        "c07d43",
        "905238",
        1.1,
    )
    for i, x in enumerate([-3.29, -1.46, 0.41, 2.29, 3.48]):
        for j in range(3):
            box(
                "de9952" if (i + j) % 3 else "efc180",
                x,
                -1.4 - j * 0.97,
                0,
                1.72 if i < 4 else 0.67,
                0.89,
                0.048,
            )
    for i in range(5):
        box("a05839", 3.36 - 1.65 * i, -2.14, 0.046, 1.36, 0.085, 0.04)

    part("Courtyard")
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
        box(cream, 3.68, y, 1.49, 0.32, 0.81, 0.13)
    box("256fbc", 2.1, 2.61, 4.08, 2.13, 1.13, 0.65)
    rod(timber, (0.3, 2.87, 4), (0.3, 2.87, 6.94), 0.16)
    mesh(
        "e7472d",
        [
            (0.29, 2.81, 6.92),
            (1.33, 2.51, 6.72),
            (2.58, 2.88, 7.06),
            (2.46, 2.87, 6.04),
            (1.25, 2.51, 5.74),
            (0.29, 2.82, 5.94),
        ],
        [(0, 1, 4, 5), (1, 2, 3, 4)],
        0,
    )
    # A hand-painted letter on the plaster and a striped canvas awning.
    for x in (-3.3, -1.91):
        rod("bf291e", (x, -1.19, 1.71), (-2.64, -1.19, 3.08), 0.22)
    box("bf291e", -2.64, -1.2, 2.18, 0.88, 0.17, 0.17)
    for i in range(8):
        x = -0.49 + i * 0.38
        c = "185582" if i % 2 else "faf2d7"
        rod(c, (x, -0.84, 3.66), (x, -1.85, 3.28), 0.39, 0.14)
        box(c, x, -1.82, 3.07, 0.382, 0.13, 0.27)
    palm(-3.43, 2.55, 5.03)

    part("Supplies")
    crate(-2.79, -2.33, 0, 1.98)
    crate(-1.29, -3.31, 0, 1.38)
    barrel(3.26, -2.27, 0, 0.83, blue)
    barrel(3.74, -3.65, 0, 0.59, blue)


def conan():
    mesa = [
        (-4.83, -2.41),
        (-3.56, -2.86),
        (-2.63, -4.21),
        (-0.79, -4.68),
        (1.84, -4.14),
        (3.31, -4.52),
        (4.77, -2.57),
        (4.28, -0.91),
        (5.19, 1.41),
        (4.34, 3.67),
        (2.18, 4.75),
        (-2.45, 5.13),
        (-4.74, 3.69),
        (-5.38, -0.37),
    ]
    crags(mesa, ("8b3836", "ad5141", "c66d3c"), 2.23)
    slab("e3a459", mesa, -0.43, 0.01)
    light("Dusk", (8, 2, 6), "ff9b41", 941, 7)

    part("Temple")
    for i in range(6):
        c = ["984323", "df8945", "c97c44"][i % 3]
        cone(c, -0.45, 1.27, i * 0.74, 5.04 - 0.63 * i, 4.87 - 0.63 * i, 0.75, 4)
    box("af4924", -0.45, 1.27, 4.4, 2.42, 2.37, 1.35)
    box(dark, -0.45, 0.041, 4.45, 0.97, 0.18, 1.22)
    box(gold, -0.45, 1.27, 5.74, 2.89, 2.84, 0.36)
    for i in range(12):
        box("f9cd86", -0.45, -3.74 + i * 0.33, i * 0.365, 1.65, 0.45, 0.39)
    # A stone lintel with a horned crest, and wind-torn banners.
    box("e9d195", -0.45, 0.48, 6.11, 0.91, 0.54, 0.74)
    for s in [-1, 1]:
        twig("fff1c9", (-0.45 + s * 0.27, 0.51, 6.34), (-0.45 + s * 1.04, 0.51, 6.59), 0.26, 0.15)
        twig("fff1c9", (-0.45 + s * 1.04, 0.51, 6.59), (-0.45 + s * 1.42, 0.51, 7.38), 0.15)
        box(timber, -0.45 + s * 0.21, 0.2, 6.43, 0.19, 0.11, 0.18)
        x = -0.45 + s * 1.09
        mesh(
            "ae1c2f",
            [
                (x - 0.29, -0.02, 5.77),
                (x + 0.29, -0.02, 5.77),
                (x + 0.29, -0.67, 3.72),
                (x - 0.1, -0.86, 3.02),
                (x - 0.09, -0.84, 3.52),
                (x - 0.33, -0.63, 3.34),
            ],
            [(0, 1, 2, 3, 4, 5)],
            0,
        )
        box(gold, x, -0.45, 4.89, 0.52, 0.21, 0.17)

    part("Ruins")
    for x, y, h in [(3.23, -1.94, 1.13), (3.52, 2.73, 4.41), (-3.24, -2.47, 1.36)]:
        box("aa4c2c", x, y, 0, 1.35, 1.33, 0.59)
        cone("e28b4e", x, y, 0.55, 0.64, 0.56, h, 10)
        for z in [h + 0.31, h + 0.7]:
            box("982d2b", x, y, z, 1.51, 1.54, 0.37)
        cone("ffc453", x, y, h + 0.53, 0.79, 0.79, 0.26)
    for i in range(4):
        wheel(3.76, 0.73 - 0.51 * i, 0.69, 0.66, "c06a3b" if i % 2 else "e28845", depth=0.49)
    palm(-3.91, -0.07, 4.53)
    for x in [-1.99, 1.12]:
        cone("6e3b30", x, -3.22, 0, 0.4, 0.31, 1.31)
        firepit(x, -3.22, 1.29, 0.52)
        glow(x, -3.19, 2.31, "ff7508", 62)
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
    ground(
        [
            (-5, -3.3),
            (-4.1, -4.4),
            (-2.4, -4.5),
            (-2, -4.11),
            (-0.31, -4.85),
            (3.6, -4.37),
            (4.7, -2.89),
            (4, -1.56),
            (4.94, -0.65),
            (4.79, 3.34),
            (3.5, 4.3),
            (-3.03, 4.43),
            (-4.81, 3.03),
        ],
        "91654a",
        "714338",
        "49313e",
    )
    red, deep, trim = "b33734", "60242d", "df9766"
    snag(-4.17, -0.61, 6.28, 1, "7b4441")

    part("Barn")
    # Only the front and one side of the old barn roof still have shingles.
    box("301e2a", -0.93, 1.03, 0, 4.81, 5.69, 3.55)
    for i in range(14):
        x = -3.21 + i * 0.35
        box(
            [red, "952b32", "aa342b", "87222b"][i % 4],
            x,
            -1.85,
            0,
            0.34,
            0.19,
            3.58 + 2.03 * (1 - abs(i - 6.5) / 7),
        )
    for i in range(9):
        y = -2 + i * 0.74
        rod(timber, (-0.93, y, 5.58), (1.8, y, 3.32), 0.25)
        rod("494252", (-0.93, y, 5.67), (-3.77, y, 3.29), 0.34, 0.79)
        if i not in (2, 3, 4):
            rod("393545" if i % 2 else "443946", (-0.93, y, 5.72), (1.8, y, 3.45), 0.28, 0.73)
        elif i == 3:
            rod("4b3940", (-0.84, y, 5.67), (0.21, y, 5.02), 0.22, 0.69)
    rod(trim, (-3.67, -2.23, 3.31), (-0.93, -2.23, 5.73), 0.21)
    rod(trim, (-0.93, -2.23, 5.73), (1.76, -2.23, 3.41), 0.21)
    rod(dark, (-0.93, -2.26, 5.78), (-0.93, 4.17, 5.78), 0.29)
    for x in [-3.19, 1.37]:
        box(trim, x, -1.94, 0, 0.24, 0.24, 3.51)
    for x, z, w, h in [(-0.94, 0, 2.78, 2.75), (-0.95, 3.52, 1.19, 0.83)]:
        box(deep, x, -1.99, z, w + 0.31, 0.16, h + 0.29)
        box("291925", x, -2.09, z + 0.1, w, 0.15, h)
        box(fire, x, -2.17, z + 0.11, w * 0.89, 0.12, h * 0.93)
        for i in range(3):
            box("3a1e26", x + w * (i - 1) * 0.28, -2.24, z + 0.1, w * 0.18, 0.13, h)
    for i, (a, b) in enumerate([(0.72, 0.26), (1.33, 2.03), (1.89, 1.24), (2.56, 2.24), (3.85, 4.17)]):
        w = 1 if i == 4 else 1.59
        rod([plank, oak, "db954d"][i % 3], (-0.93 - w, -2.34, a), (-0.93 + w, -2.39, b), 0.31)
    for y in [-0.79, 0.85, 2.53]:
        window(1.49, y, 1.41, 1, 1.17, True, fire)
        rod(timber, (1.8, y - 0.55, 1.26), (1.8, y + 0.64, 2.59), 0.21)
    glow(-0.55, -2.8, 2, "ff5c12", 139)
    glow(0.29, 0.94, 4.98, "ff450d", 192)

    part("Silo")
    # Patchy corrugated metal and seven marks scratched into the silo.
    for i in range(6):
        cone(["85605a", "966058", "70616a", "876358"][i % 4], 2.93, 2.2, 0.8 * i, 1.28, 1.28, 0.8, 12)
        cone("463947", 2.93, 2.2, 0.8 * i, 1.35, 1.35, 0.11, 12)
    cone("793132", 2.93, 2.2, 4.79, 1.49, 0.38, 1.12, 12)
    cone(dark, 2.93, 2.2, 5.85, 0.45, 0.48, 0.33)
    for i in range(6):
        a = -0.3 + i * 0.24 + (0.18 if i > 3 else 0)
        x, y = 2.93 + 1.3 * sin(a), 2.2 - 1.3 * cos(a)
        rod("f8e3bc", (x - 0.05, y, 2.08), (x + 0.06, y, 3.57 - i % 2 * 0.2), 0.119)
    rod("f8e3bc", (2.36, 0.85, 2.15), (3.69, 0.91, 3.34), 0.126)

    part("Barricade")
    barrel(3.25, -1.02, 0, 0.83, "be2824")
    firepit(3.25, -1.02, 1.3, 0.62)
    glow(3.31, -0.97, 2.6, "ff750d", 113)
    for x, y in [(-3.31, -3.36), (1.39, -3.41), (3.12, -3.39)]:
        for i in range(3):
            u = x + 0.56 * (i - 1)
            tip = (u + 0.26 * (i - 1), y - 0.61, 1.9 - 0.39 * (i % 2))
            twig("642d23", (u, y + 0.45, 0), tip, 0.3, 0.18)
            twig("f1b46c", tip, (tip[0] + 0.09 * (i - 1), tip[1] - 0.21, tip[2] + 0.44), 0.19)
        rod(timber, (x - 0.96, y, 0.65), (x + 0.96, y, 0.85), 0.26)
    for x, y in [(-1.61, -3.75), (-0.92, -4.33), (-0.73, -3.07), (-0.22, -3.69)]:
        cone("7a2727", x, y, 0.02, 0.42, 0.36, 0.056, 6)
    for x, y in [(-3.8, -2.01), (4.01, 0.31), (2.52, -2.08)]:
        rock(x, y, 0, 0.65, "574147")

    part("Blood moon")
    moon = cone("*ef301c", 0, 0, -0.05, 1.85, 1.85, 0.1, 18)
    moon.rotation_euler = Vector((15, -19, 14.2)).to_track_quat("Z", "Y").to_euler()
    moon.location = (-4.91, 2.66, 4.42)
    light("Red dusk", (-5, 4, 5), "ff3924", 1460, 4)


def wheel(x, y, z, r, col, axis="y", depth=0.37):
    w = cone(col, 0, 0, -depth / 2, r, r, depth, 12)
    w.rotation_euler[1 if axis == "x" else 0] = pi / 2
    w.location = (x, y, z)


def zomboid():
    ground(
        [
            (-5.51, -4.9),
            (3.66, -4.9),
            (5.13, -4.43),
            (5.13, -1.22),
            (4.69, -0.29),
            (4.93, 3.59),
            (3.2, 4.24),
            (1.94, 3.86),
            (-3.26, 4.83),
            (-4.46, 2.21),
            (-4.28, -0.56),
            (-5.51, -1.39),
        ],
        "877f47",
        "704b40",
        "473946",
        1.17,
    )
    box(iron, 0, -3.18, 0, 9.89, 3.42, 0.07)
    box(steel, 0, -1.48, 0, 9.96, 0.59, 0.2)
    for x in [-4, -1.35, 1.32, 4]:
        box("efe9aa", x, -4.46, 0.08, 1.4, 0.2, 0.08)

    part("Safe house")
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

    part("Street")
    rod(dark, (-4, -1.85, 0.17), (-4.55, -2.43, 5.36), 0.23)
    rod(dark, (-4.55, -2.43, 5.32), (-3.09, -2.39, 5.13), 0.25)
    cone(dark, -3.09, -2.39, 4.67, 0.72, 0.27, 0.47)
    cone(lamp, -3.09, -2.39, 4.24, 0.32, 0.47, 0.49)
    glow(-3.09, -2.43, 4.33, "ff9137", 236)
    rod(iron, (3.61, -0.84, 0.14), (4.44, -0.44, 3.41), 0.24)
    sign = cone("e34830", 0, 0, -0.07, 0.89, 0.89, 0.19, 8)
    sign.rotation_euler[0] = pi / 2
    sign.location = (4.44, -0.56, 3.48)
    box("ffead1", 4.44, -0.73, 3.38, 1.13, 0.12, 0.27)
    for x, y in [(2.81, -0.62), (4.12, 0.03), (-4.21, -2.17), (-3.44, -1.52), (4.71, -1.23)]:
        for j in [-1, 0, 1]:
            twig("c29542", (x, y, 0.17), (x + j * 0.29, y + 0.11, 0.97 - 0.31 * abs(j)), 0.11)
    for i in range(10):
        x, y = rng.choice([(-3.6, -3.29), (3.54, 0.41), (4.11, -3.69)])
        box(
            "ca6125",
            x + rng.uniform(-0.77, 0.71),
            y + rng.uniform(-0.53, 0.71),
            0.12,
            0.32,
            0.21,
            0.13,
            i * 39,
        )

    part("Pickup truck")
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
    box("3b3545", 2.96, -3.15, 1.72, 0.89, 1.96, 0.14)
    for i in range(8):
        y = -4.17 + i * 0.29
        rod("924021" if i in (0, 7) else "f49d23", (2.53, y, 1.76), (3.07, y, 2.9), 0.31, 0.14)
    for x, y in [(-2.04, -3.06), (-1.31, -2.55)]:
        box("9a4234", x, y, 1.79, 0.71, 0.78, 0.58, 8)
        box("c7ad71", x, y, 2.32, 0.16, 0.81, 0.13, 8)
    for s in [-1, 1]:
        box(lamp if s < 0 else dark, 3.49, -3.15 + s * 0.77, 1.22, 0.17, 0.57, 0.36)
        for x in [-1.39, 2.5]:
            wheel(x, -3.15 + 1.18 * s, 0.67, 0.62, dark)
            wheel(x, -3.15 + 1.37 * s, 0.67, 0.32, steel, depth=0.08)


def vampire():
    cliff = [
        (-4.18, -2.21),
        (-3.51, -2.04),
        (-2.73, -3.39),
        (-0.04, -4.44),
        (2.38, -3.61),
        (3.31, -2.3),
        (4.52, -2.18),
        (4.37, -0.13),
        (4.94, 1.34),
        (3.49, 3.33),
        (1.41, 4.02),
        (-2.87, 3.94),
        (-4.48, 2.43),
        (-5.07, 0.14),
    ]
    crags(cliff, ("4c3b64", "523b78", "372d51", "472e56"), 3.21)
    slab("624069", cliff, -0.51, 0.02)
    # The castle sits above the last twists of a stone stair.
    for i in range(4):
        box("6c5586", 0.21 * i, -4.45 - 0.4 * i, -0.24 * (i + 1), 3.42 - i * 0.15, 0.65, 0.29, i * 4)
        box("9b1e43", 0.21 * i, -4.45 - 0.4 * i, -0.24 * (i + 1) + 0.28, 1.27, 0.62, 0.06, i * 4)
    glow(-0.3, -3.6, 2.43, "ff2021", 94)
    light("Rose light", (-7, -2, 12), "ff477b", 1324, 5)

    part("Castle")
    wall, roof, stained_glass = "665e86", "ca1845", "*ff6236"
    for x, y, h, r in [(-2.67, 1.94, 4.15, 1.31), (0.13, 2.18, 5.78, 1.58), (2.91, 1.71, 3.56, 1.19)]:
        cone(wall, x, y, 0, r, r, h)
        for z in [0.12, h - 0.69, h - 0.29]:
            cone("9b86b3", x, y, z, r + 0.14, r + 0.14, 0.27)
        cone(roof, x, y, h, 1.31 * r, 0.14, 2.06 * r, 8)
        cone(gold, x, y, h + 2 * r, 0.16, 0, 0.64)
        for i in range(-1, 2):
            a = i * pi / 4
            box(
                stained_glass, x + 0.92 * r * sin(a), y - 0.92 * r * cos(a), h - 2.41, 0.43, 0.25, 1.4, i * 45
            )
    box(wall, 0, -0.55, 0.05, 5.8, 3.13, 3.62)
    for i in range(6):
        box("998abb", -2.51 + i, -1.83, 3.55, 0.64, 0.68, 0.77)
    for i in [-1, 1]:
        box("8c81a8", 1.53 * i, -2.22, 0.19, 0.52, 0.51, 3.11)
        cone(roof, i * 1.53, -2.22, 3.27, 0.61, 0.04, 1.46, 6)
        for j, h in enumerate((3.32, 4.54, 2.31)):
            cone("322347", (3.71 + 0.44 * (j % 2)) * i, -1.5 + 0.72 * j, 0, 0.69, 0.06, h, 7)
        box("8d7ca7", i * 2.31, -3.18, 0.13, 0.62, 0.39, 0.93, -11 * i)
        wheel(i * 2.31, -3.18, 1.03, 0.32, "837498")
        for j in range(3):
            rock(i * (2.39 + 0.31 * j), -3.07, 0.05, 0.53, "a91b42")

    part("Bats")
    for x, y, z, w in [(-3.35, -1.57, 6.14, 0.97), (-3.39, -0.08, 7.86, 0.67), (4.29, 1.11, 8.89, 0.94)]:
        for side in [-1, 1]:
            mesh(
                "95527f",
                [
                    (x, y, z),
                    (x + 0.42 * side * w, y, z + 0.49 * w),
                    (x + side * w, y, z + 0.53 * w),
                    (x + 0.39 * side * w, y, z + 0.26 * w),
                    (x, y, z - 0.22 * w),
                ],
                [(0, 1, 2, 3, 4)],
                0,
            )

    part("Gate")
    box("271e42", 0, -2.17, 0.07, 2.36, 0.33, 2.17)
    wheel(0, -2.19, 2.1, 1.16, "271e42")
    for x in [-0.52, 0.52]:
        box("9f1b36", x, -2.42, 0.07, 0.96, 0.19, 2.26)
        box(lamp, x * 0.45, -2.57, 1.19, 0.17, 0.14, 0.18)
    crystal(0, -2.59, 2.46, 1.11, 0.37, stained_glass)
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
        if rust and i == 3:
            continue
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
    ground(
        [
            (-4.68, -3.81),
            (-2.06, -4.2),
            (-1.19, -3.48),
            (0.21, -3.76),
            (1.14, -4.84),
            (3.39, -4.14),
            (4.29, -3.14),
            (5.14, -1.03),
            (4.77, 1.32),
            (4.99, 2.23),
            (2.6, 4.51),
            (-1.86, 4.42),
            (-4.2, 3.52),
            (-4.59, 1.37),
            (-5.28, -0.86),
        ],
        "a68d53",
        "8c5043",
        "4c373d",
        1.03,
    )

    part("Workshop")
    box("743930", 0, 1.07, 0.06, 5.82, 4.61, 3.23)
    for i in range(9):
        x = -2.59 + 0.65 * i
        box(["ab492b", "be5131", "823b2c"][i % 3], x, -1.27, 0.14, 0.61, 0.27, 3.22)
    for i in range(6):
        box("c3562f" if i % 2 else iron, 2.91, -0.83 + 0.77 * i, 0.22, 0.23, 0.7, 3.07)
    box(dark, 0, 1.07, 3.21, 6.15, 5.1, 0.32)
    for i in range(9):
        x = -2.89 + 0.72 * i
        box([iron, "b65a3b", "96736a", "a0654e"][i % 4], x, 1.08, 3.47, 0.71, 5.3 + 0.21 * (i % 3), 0.25)
        box("ab7756", x, 1.08, 3.71, 0.12, 5.4, 0.07)
    box(steel, -2.51, 0.2, 3.72, 0.12, 3.4, 0.11)
    for i in range(6):
        rod("864029", (0.73, -1.74, 0.54 + 0.43 * i), (2.62, -1.73, 0.54 + 0.43 * i), 0.075)
    # A patched roof and a clipped road sign as armour.
    plate = cone("bc342b", 0, 0, 0, 0.75, 0.75, 0.11)
    plate.rotation_euler[1] = pi / 2
    plate.location = (3.12, 2.17, 1.86)
    box("fbe6c6", 3.26, 2.17, 1.86, 0.16, 1.08, 0.24)

    part("Turbine")
    for x in [-1.23, 1.23]:
        rod(iron, (x, 0.47, 3.53), (0, 0.47, 6.71), 0.34)
    rod(dark, (-1.06, 0.47, 4.26), (1.06, 0.47, 4.26), 0.16)
    windblades(0, -0.05, 6.53, 2.74, 9, True)
    part("Entrance")
    window(1.27, -1.44, 1.37, 1.42, 0.75)
    box(steel, -0.99, -1.48, 0.07, 1.26, 0.23, 2.55)
    box(dark, -0.99, -1.62, 1.82, 0.77, 0.12, 0.43)

    part("Yard")
    barrel(3.45, -1.53, 0, 0.84, "2767a0")
    barrel(2.32, -3.19, 0, 0.73, "317099")
    crate(-3, -2.84, 0, 1.86)
    for j in range(5):
        box(iron, 3.07, 0.49, 0.33 + j * 0.55, 0.19, 1.09, 0.12)
    rock(-4.15, 1.87, 0, 0.87)
    for i in range(5):
        x, y = -4.17, i * 0.88 - 1.77
        rod(timber, (x, y, 0), (x - 0.26, y + 0.15, 2.31 - 0.37 * (i % 2)), 0.37)
        twig(
            "e6af6e",
            (x - 0.26, y + 0.15, 2.29 - 0.37 * (i % 2)),
            (x - 0.35, y + 0.19, 2.94 - 0.37 * (i % 2)),
            0.23,
        )
    for z in [0.31, 1.29]:
        rod(plank, (-4.14, -1.84, z), (-4.14, 1.98, z + 0.33), 0.19)
    box("be4f29", 0.28, -2.39, 0.16, 1.49, 0.68, 0.13, 24)
    box(iron, 0.73, -3.08, 0.19, 1.09, 0.54, 0.13, 7)
    glow(0.93, -1.91, 1.52, "ff5912", 71)


def vintage():
    field = [
        (-4.64, -4.04),
        (-2.84, -5.04),
        (-1.34, -5.07),
        (-0.37, -4.63),
        (1.29, -5.22),
        (3.74, -4.56),
        (4.89, -2.41),
        (4.49, 0.14),
        (5.41, 1.53),
        (4.64, 3.56),
        (2.19, 4.59),
        (-1.13, 4.24),
        (-2.84, 3.41),
        (-4.1, 3.94),
        (-4.61, 1.64),
        (-3.93, -0.51),
    ]
    ground(field, "a5ac49", "a35f3d", "6f463d", 1.27)

    part("Windmill")
    for i in range(7):
        cone(
            "ffe6ad" if i else "97766a", 0, 1.2, i * 0.69, 2.34 - i * 0.116, 2.34 - (i + 1) * 0.116, 0.69, 12
        )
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

    part("Harvest")
    # A hillside mill with a stone path down to the harvest.
    for j, dx in enumerate([0, 0.19, 0.16, -0.03, -0.15, 0.17]):
        box(["deb475", "d09c68", "eab977"][j % 3], dx, -1.47 - j * 0.62, 0, 1.32, 0.6, 0.17, 7 - 3 * j)
    wheel(2.1, 1.45, 1.05, 1.02, "88694d", "x", 0.71)
    wheel(2.47, 1.45, 1.05, 0.24, oak, "x", 0.83)
    for i in range(8):
        a = pi * i / 4
        rod("b07342", (2.53, 1.45, 1.05), (2.53, 1.45 + 0.93 * cos(a), 1.05 + 0.93 * sin(a)), 0.13)
        rod(
            plank,
            (2.17, 1.45 + 1.08 * cos(a), 1.05 + 1.08 * sin(a)),
            (2.89, 1.45 + 1.08 * cos(a), 1.05 + 1.08 * sin(a)),
            0.26,
        )
    pond = [(1.84, 0.62), (2.68, -0.42), (3.87, -0.23), (4.57, 0.75), (4.56, 2.11), (3.41, 2.91), (1.68, 2)]
    slab("56abc6", pond, 0.01, 0.12)
    for x, y in [(2.56, -0.23), (4.31, 0.46), (4.58, 1.23)]:
        rock(x, y, 0, 0.39, "917660")
    for x, y in [(3.12, 0.36), (3.52, 1.08), (3.76, 2.29)]:
        box(foam, x, y, 0.12, 0.57, 0.09, 0.059)
    for y in [-1.41, -2.12]:
        wheel(3.36, y, 0.71, 0.77, "be7929", depth=0.87)
        wheel(3.36, y - 0.34, 0.71, 0.67, "ffe491", depth=0.16)
        wheel(3.36, y - 0.45, 0.71, 0.38, "da8c23", depth=0.08)
    wheel(3.25, -1.56, 1.71, 0.61, "d49532", depth=0.992)
    wheel(3.25, -2.08, 1.71, 0.51, "ffe491", depth=0.13)
    for s in [-1, 1]:
        for u in range(6):
            for v in range(6):
                if (u + v > 9) or (s == 1 and u > 1 and v < 4):
                    continue
                x, y = s * (1.38 + u * 0.56), -0.96 - v * 0.63
                h = rng.uniform(0.64, 1.23)
                box("b67525", x, y, 0.05, 0.19, 0.19, h)
                box(rng.choice(["f2a225", "ffdf69", "e8ab24"]), x, y, h - 0.41, 0.35, 0.34, 0.52)
        for y in [-3.17, -1.91]:
            box(timber, s * 0.99, y, 0.1, 0.19, 0.25, 0.73)
        box(plank, s * 0.99, -2.51, 0.59, 0.16, 1.89, 0.21)
    flowers(-2.98, -4.53, "e01b22")


def camp():
    ground(
        [
            (-4.8, -2.7),
            (-3.6, -3.9),
            (-2.7, -3.7),
            (-1.3, -4.6),
            (1.4, -4.9),
            (2.3, -4.2),
            (4.6, -3.6),
            (4.2, -2.7),
            (5.2, -1.7),
            (4.8, 1.3),
            (3.1, 3.9),
            (0.4, 4.5),
            (-3.5, 4.1),
            (-4.4, 2),
            (-5.4, 1.3),
            (-5.1, -1),
        ],
        "66504b",
        "43363b",
        "393040",
        1.14,
    )
    for x, y, h, lean in [(-4.06, 0.35, 6.73, 1), (-2.7, 3.15, 4.8, -1), (3.54, 1.77, 7.32, -1)]:
        snag(x, y, h, lean, "735064")
        for i in range(3):
            twig("352533", (x, y, 0.74), (x + cos(2 * i) * 1.31, y + sin(2 * i), 0), 0.31)
    for x, y, h in [(-2.55, 2.6, 4.7), (1.22, 3.21, 6.8), (4.27, 0.2, 3.83)]:
        for i in range(3):
            cone(
                ["241e32", "38304a", "4e4156"][i],
                x - 0.13 * i,
                y,
                h * i * 0.21,
                h * (0.29 - 0.055 * i),
                0,
                h * 0.58,
                5,
            )

    part("Tent")
    # A sagging flysheet with a patch stitched into the lit side.
    box("402234", 0, 1, 0, 5.18, 4, 0.19)
    for s in [-1, 1]:

        def panel(t, v, s=s):
            return (
                0.4 - 0.51 * v + s * (1 - t) * 2.75,
                -1.29 + 4.4 * v,
                0.15 + t * (4.6 - 0.72 * sin(v * pi)),
            )

        for j in range(4):
            p, q = j / 4, (j + 1) / 4
            mesh(
                ["b85a30", "903535", "843339", "752938"][j],
                [panel(0, p), panel(0, q), panel(1, q), panel(1, p)],
                [(0, 1, 2), (0, 2, 3)],
                0,
            )
        rod("543033", panel(0, 0), panel(1.17, 0), 0.21)
        for v in [0, 0.75]:
            foot = (s * 3.58, -0.98 + v * 3.9 - 1.14, 0.16)
            rod("e1ba84", panel(0.27, v), foot, 0.058)
            rod(timber, foot, (foot[0] + s * 0.12, foot[1], 0.52), 0.17)
    mesh("190f23", [(-2.26, -1.28, 0.15), (3, -1.28, 0.15), (0.4, -1.28, 4.69)], [(0, 1, 2)], 0)
    for s in [-1, 1]:
        mesh(
            "e89054",
            [
                (0.4, -1.32, 4.57),
                (0.4 + s * 2.72, -1.32, 0.16),
                (0.4 + s * 2.01, -1.42, 0.17),
                (0.4 + s * 0.94, -1.48, 2.62),
            ],
            [(0, 1, 2), (0, 2, 3)],
            0,
        )
        twig("*ffde8f", (0.45 + s * 0.76, -1.51, 2.24), (0.45 + s * 0.26, -1.55, 2.1), 0.16, 0.065)
    for t in [0.28, 0.54]:
        rod("402033", panel(t, 0.17), panel(t, 0.44), 0.12)
    for v in [0.17, 0.44]:
        rod("402033", panel(0.28, v), panel(0.54, v), 0.12)
        for t in [0.32, 0.46]:
            rod("edbc88", panel(t, v - 0.045), panel(t, v + 0.045), 0.092)

    part("Campfire")
    cone("38232f", -0.14, -3, 0.01, 1.57, 1.49, 0.1)
    for i in range(9):
        a = 2 * pi * i / 9
        rock(-0.14 + 1.29 * cos(a), -3 + 1.11 * sin(a), 0, 0.39, "665463")
    firepit(-0.14, -3, 0.07, 1.14)
    glow(-0.11, -3, 2.04, "ff9b26", 750, 0.98)
    light("Twilight", (-6, 3, 8), "ffd198", 925, 5)
    for i in range(6):
        box("*ffaa28", -0.4 + sin(i) * 0.52, -3.31, 2.5 + i * 0.37, 0.1, 0.12, 0.24, i * 23)
    # Cooking pot on a tripod.
    for x, y in [(1.86, -3.4), (3.55, -3.02), (2.6, -1.63)]:
        rod("221929", (x, y, 0.07), (2.63, -2.72, 2.46), 0.13)
    rod(iron, (2.63, -2.72, 2.32), (2.63, -2.72, 1.51), 0.1)
    cone("242433", 2.63, -2.72, 0.64, 0.45, 0.81, 0.77)
    cone("615165", 2.63, -2.72, 1.31, 0.86, 0.86, 0.2)
    cone("281c32", 2.63, -2.72, 1.51, 0.72, 0.72, 0.04)
    for x, y in [(-3.2, -2.02), (-3.73, -1.42), (3.64, -1.22)]:
        for k in [-1, 0, 1]:
            twig("c49744", (x, y, 0.03), (x + 0.49 * k, y + 0.22 * k, 1.25 - 0.36 * abs(k)), 0.14)


def keeper():
    cavern = [
        (-4.94, -2.93),
        (-4.73, -4.19),
        (-2.84, -4.65),
        (-1.81, -4.31),
        (-0.29, -4.69),
        (1.72, -4.02),
        (2.8, -4.3),
        (3.83, -2.04),
        (4.74, -0.57),
        (5.19, 0.71),
        (4.39, 3.3),
        (2.71, 4.91),
        (-3.53, 4.34),
        (-5.01, 1.93),
    ]
    crags(cavern, ("3e3766", "533c77", "392753"), 2.51)
    slab("503a65", cavern, -0.46, 0)
    for i, (x, r, h) in enumerate(
        [(-3.56, 1.8, 3.8), (-1.71, 1.14, 5.28), (-0.21, 1.34, 4.57), (1.51, 1.5, 4.71), (3.42, 1.46, 3.92)]
    ):
        cone("45315f", x, 3.3, 0, r, 0.76 * r, h, 7)
        cone("8465a2", x, 3.3, h - 0.29, 0.94 * r, 0.84 * r, 0.48, 7)

    part("Shaft")
    # The mine entrance recedes into the rock behind the cart.
    box("130c24", 1.18, 1.71, 0, 2.56, 0.42, 3.69)
    for s in [-1, 1]:
        x = 1.18 + 1.31 * s
        rod(oak, (x + 0.18 * s, 1.43, 0), (x, 1.48, 3.85), 0.39)
        rod(plank, (x, 1.31, 2.6), (x - 0.91 * s, 1.31, 3.54), 0.28)
    rod("ac683d", (-0.58, 1.34, 3.82), (2.97, 1.36, 3.82), 0.46)
    for x, h in [(0.11, 0.62), (0.68, 0.9), (1.24, 0.45), (2.19, 1.13)]:
        twig("705184", (x, 1.76, 4.49), (x, 1.76, 4.49 - h), 0.29)
    glow(-1.37, -0.89, 3.16, "15dafe", 111)
    glow(2.39, -1.18, 1.73, "ec52ff", 63)
    for x, y, z, h, r, c in [
        (-2.33, 1.65, 0, 6.91, 1.41, "00bdda"),
        (-3.24, -0.05, 0, 3.82, 1, "13bbd1"),
        (-1.03, 0.68, 0, 4.51, 0.81, "719eef"),
        (3.33, 0.32, 0, 3.22, 0.93, "b941cb"),
        (2.76, -0.75, 0, 1.92, 0.57, "e34bd8"),
        (-3.9, -3.32, 0.1, 1.55, 0.52, "339acc"),
    ]:
        crystal(x, y, z, h, r, c)

    part("Rails and cart")
    for i in range(7):
        box(oak, -3.99 + 1.33 * i, -2.7, 0.04, 0.56, 2.82, 0.3)
    for y in [-3.73, -1.67]:
        box(steel, 0, y, 0.35, 9.87, 0.27, 0.23)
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
    glow(0.42, -3.26, 3.15, "ffac1d", 117)
    for x, y in [(-0.48, 1.07), (-3.97, -0.95)]:
        box(oak, x, y, 0, 0.3, 0.31, 2.58)
        box(gold, x, y, 2.39, 0.66, 0.66, 0.33)
        crystal(x, y, 2.55, 1.34, 0.37, fire)


def satisfactory():
    orange, yellow, led = "ff7223", "ffc532", "*33e5ed"
    deck = [
        (-5.13, -2.43),
        (-4.48, -3.1),
        (-2.07, -3.1),
        (-2.07, -4.68),
        (-1.41, -5.31),
        (1.46, -5.31),
        (2.16, -4.69),
        (2.16, -4.02),
        (4.38, -4.02),
        (5.21, -3.16),
        (5.21, 2.86),
        (4.16, 3.94),
        (-4.37, 3.94),
        (-5.13, 3.18),
    ]
    slab("3c4559", deck, -0.84, 0.1)
    slab("a6abae", deck, -0.12, 0.18)
    for x in [-3.64, 3.64]:
        box(dark, x, 0.39, -1.34, 1.79, 5.44, 0.55)
        box(orange, x, 0.39, -1.17, 1.91, 5.52, 0.18)
        for j in range(4):
            y = -1.86 + j * 1.32
            rod(steel, (x * 1.25, y, -1.06), (x * 1.25, y + 0.91, -0.44), 0.16)
    for x in [-0.91, 0.91]:
        box("4cc3d7", x, -5.31, -0.61, 0.93, 0.12, 0.36)
    for s in [-1, 1]:
        for y in [-2.21, -0.74, 0.73, 2.2]:
            box("828b94", s * 4.73, y, 0.19, 0.83, 1.37, 0.06)

    part("Gantry")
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
    for x in [-1.12, 1.12]:
        rod("aa4e28", (x, 0.01, 5.54), (x, 0.01, 4.71), 0.45)
        rod(steel, (x, 0.01, 4.83), (x * 0.53, 0.01, 4.13), 0.28)
    box(led, 0, 1.31, 5.54, 2.62, 0.18, 0.25)
    glow(0.1, 0.04, 4.89, "60e9f9", 113)

    part("Belt and rollers")
    box(dark, 0, -1.68, 0.18, 2.9, 6.21, 0.99)
    for i in range(7):
        box(steel, 0, -4.34 + i * 0.9, 1.09, 2.65, 0.7, 0.18)
    for i in range(2):
        box(orange, 0, -3.37 + i * 2.66, 1.27, 1.89, 1.8, 1.36)
        for x in [-0.59, 0.59]:
            box(dark, x, -3.37 + i * 2.66, 1.32, 0.19, 1.96, 1.43)
    # A roller and service rail at the discharge end.
    for x in [-1.54, 1.54]:
        rod(yellow, (x, -4.51, 0.24), (x, -4.51, 1.87), 0.13)
        rod(yellow, (x, -4.51, 1.87), (x, -1.23, 1.87), 0.13)
        rod(yellow, (x, -1.23, 0.24), (x, -1.23, 1.87), 0.13)
    wheel(0, -4.72, 0.71, 0.49, iron, "x", 2.94)
    for y in [1.62, 2.69]:
        rod(iron, (4.15, y, 2.28), (4.41, y, 5.32), 0.32)
        rod(orange, (4.41, y, 5.32), (3.23, y, 5.78), 0.34)
    for x in [-3.16, 3.16]:
        for i in range(2 if x < 0 else 3):
            y = -1.36 - i * 1.17
            box(yellow, x, y, 0.18, 2.21, 0.45, 0.13)
        rod(dark, (x, -2.49, 0.2), (x, -2.49, 2.17), 0.24)
        box(orange, x, -2.49, 1.85, 0.41, 0.41, 0.56)
        box(led, x, -2.49, 2.35, 0.31, 0.31, 0.42)


def outpost():
    ground(
        [
            (-4.51, -1.87),
            (-3.64, -3.76),
            (-1.38, -4.39),
            (1.39, -4.01),
            (3.48, -4.34),
            (4.86, -2.73),
            (4.37, 0.96),
            (5.1, 2.26),
            (3.43, 4.3),
            (0.16, 4.74),
            (-1.72, 3.83),
            (-3.51, 4.39),
            (-5, 1.66),
        ],
        "63a77d",
        "4c6871",
        "413851",
        1.67,
    )
    for x, y, h in [(-3.52, 2.56, 5.15), (-3.62, -1.76, 3.42), (3.62, 2.83, 4.19), (3.06, 3.67, 3.47)]:
        fir(x, y, h)

    part("Server racks")
    box("75787b", 0, 0, 0, 6.18, 5.01, 0.41, bevel=0.22)
    for x, y, n in [(-1.33, 0.41, 3), (1.44, -0.29, 2)]:
        box(dark, x, y, 0.31, 2.41, 3.38, n * 1.38 + 0.35)
        for i in range(n):
            z = i * 1.38 + 0.49
            box("cebea2", x, y, z, 2.57, 3.62, 1.27, bevel=0.15)
            box("2c3743", x, y - 1.81, z + 0.22, 2.21, 0.14, 0.82, bevel=0.08)
            for j in [0, 1]:
                box(
                    "*6aeeac" if j or i % 2 else lamp,
                    x - 0.69 + j * 0.56,
                    y - 1.9,
                    z + 0.45,
                    0.31,
                    0.13,
                    0.34,
                )
            box("c7d4dd", x + 0.64, y - 1.91, z + 0.48, 0.56, 0.13, 0.27)
        box("f2b543", x, y, 0.43 + n * 1.38, 2.6, 3.63, 0.36, bevel=0.13)

    part("Receiver")
    rod(dark, (-1.41, 0.56, 4.92), (-1.41, 0.56, 6.22), 0.21)
    cone(iron, -1.41, 0.56, 4.93, 0.91, 0.47, 0.61)
    up = Vector((-0.49, -0.74, 0.83)).normalized()
    foot = Vector((-1.41, 0.56, 5.96))

    def dish_rim(r, h):
        return [(r * cos(i * pi / 8), r * sin(i * pi / 8), h) for i in range(16)]

    rings = dish_rim(0.49, 0.04) + dish_rim(1.82, 0.72) + dish_rim(1.82, 0.84) + dish_rim(0.48, 0.22)
    sides = [
        (i + j * 16, (i + 1) % 16 + j * 16, (i + 1) % 16 + (j + 1) * 16, i + (j + 1) * 16)
        for j in range(3)
        for i in range(16)
    ]
    dish = mesh("e6e4d5", rings, sides + [list(reversed(range(16))), list(range(48, 64))], 0.03)
    dish.rotation_euler = up.to_track_quat("Z", "Y").to_euler()
    dish.location = foot
    rod(dark, foot, foot + up * 1.87, 0.16)
    box("f8ab32", *(foot + up * 1.93), 0.41, 0.46, 0.38)
    box("4b5362", 1.93, 0.93, 3.38, 0.11, 0.11, 2.14)
    cone("*ff5545", 1.93, 0.93, 5.43, 0.21, 0.17, 0.34)

    part("Side emblem and vents")
    box("333945", 2.76, -0.38, 0.82, 0.15, 1.97, 2.0, bevel=0.08)
    letter = [(-1.1, 1.1), (0.33, 1.1), (0.33, 1.68), (-0.52, 1.68), (-0.52, 2.53), (-1.1, 2.53)]
    loft("ffae33", [(2.8, y, z) for y, z in letter], [(2.99, y, z) for y, z in letter])
    for i in range(3):
        box("313541", 2.74, 1.01, 1.02 + i * 0.50, 0.1, 0.42, 0.17)
        box("795731", 1.44, -1.38 + i * 0.38, 3.53, 1.53, 0.16, 0.14)

    part("Ground cable and path")
    cable = [
        (2.71, -1.61, 1.32),
        (3.16, -1.81, 0.92),
        (3.18, -2.3, 0.08),
        (1.56, -3.33, 0.08),
        (0.46, -3.27, 0.08),
        (-0.42, -2.77, 0.2),
        (-0.51, -1.48, 0.87),
    ]
    for a, b in pairwise(cable):
        rod("d76e27", a, b, 0.14)
    for x in range(-2, 3):
        box("d6c4a9", -0.56 + x * 0.72, -2.83 + 0.23 * abs(x), 0, 0.58, 0.68, 0.15)
    flowers(-2.87, -3.38, "f77641")
    rock(3.52, -2.84, 0, 0.71)
    flowers(2.71, -3.67, "f6be37")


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


def render(key, build, out, blend=False):
    bpy.ops.wm.read_factory_settings(use_empty=True)
    scene = bpy.context.scene
    scene.name = key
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
    sky = scene.world.node_tree.nodes["Background"].inputs
    sky["Color"].default_value = (0.60, 0.69, 0.97, 1)
    sky["Strength"].default_value = 0.54
    if key in ("dont-starve-together", "v-rising", "core-keeper", "enshrouded"):
        sky["Strength"].default_value = 0.28
        light("Moon", (-3, -8, 13), "bbc6ff", 1.8)
        light("Horizon", (6, 7, 7), "acb3ff", 1250, 6)
    elif key in ("7-days-to-die", "project-zomboid", "rust", "factorio"):
        light("Low sun", (-9, -8, 7), "ffcb92", 3.6)
        light("Horizon", (1, 8, 6), "ff9a59", 1600, 6)
    else:
        light("Sun", (-6, -8, 12), "fff0d5", 2.54)
        light("Rim", (-3, 7, 11), "ffe5b6", 1050, 7)
    light("Bounce", (10, -4, 6), "c5d5ff", 510, 10)
    rng.seed(110)
    part("Terrain")
    build()
    layer = bpy.context.view_layer
    layer.active_layer_collection = layer.layer_collection
    center = Vector((0, 0, 1.38))
    camera = bpy.data.cameras.new("Isometric")
    camera.type = "ORTHO"
    scene.camera = obj(camera, center + Vector((15, -19, 14.2)), center)
    bpy.context.view_layer.update()
    local = scene.camera.matrix_world.inverted()
    points = [
        local @ ob.matrix_world @ v.co for ob in scene.objects if ob.type == "MESH" for v in ob.data.vertices
    ]
    # Frame the actual silhouette, including the overhanging parts of each scene.
    left, right = min(v.x for v in points), max(v.x for v in points)
    low, high = min(v.y for v in points), max(v.y for v in points)
    camera.ortho_scale = max((high - low + 0.86) * 288 / 252, right - left + 0.81)
    offset = Vector(((left + right) / 2, (high + low) / 2, 0))
    scene.camera.location += scene.camera.rotation_euler.to_matrix() @ offset
    if blend:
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
    # Blender keeps its own arguments in sys.argv and leaves what follows "--" to the script.
    args = sys.argv[sys.argv.index("--") + 1 :] if "--" in sys.argv else []
    blend = "--blend" in args
    args = [arg for arg in args if arg != "--blend"]
    if not args:
        sys.exit("usage: blender --background --python scripts/worlds.py -- OUTPUT_DIRECTORY [--blend] [GAME ...]")
    output = Path(args[0]).resolve()
    output.mkdir(exist_ok=True, parents=True)
    for key in args[1:] or worlds:
        render(key, worlds[key], output, blend)
