#!/usr/bin/env python3
"""Generate fnOS FPK icons (root ICON.PNG, ICON_256.PNG, and app/ui/images/icon_*.png).

If a source PNG path is passed as argv[1] and Pillow is available, it composites
the source logo onto a rounded-rectangle canvas. Otherwise it generates a crisp
rounded-rectangle server-monitor icon using pure Python stdlib (no extra deps).
"""

from __future__ import annotations

import math
import os
import struct
import sys
import zlib
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
FPK_DIR = ROOT / "fpk"
UI_IMG_DIR = FPK_DIR / "app" / "ui" / "images"
SIZES = [64, 128, 192, 256, 512]


def _write_png(path: Path, width: int, height: int, rgba: bytes) -> None:
    def chunk(tag: bytes, data: bytes) -> bytes:
        return (
            struct.pack(">I", len(data))
            + tag
            + data
            + struct.pack(">I", zlib.crc32(tag + data) & 0xFFFFFFFF)
        )

    raw = bytearray()
    stride = width * 4
    for y in range(height):
        raw.append(0)
        raw.extend(rgba[y * stride : (y + 1) * stride])

    ihdr = struct.pack(">IIBBBBB", width, height, 8, 6, 0, 0, 0)
    png = (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", ihdr)
        + chunk(b"IDAT", zlib.compress(bytes(raw), 9))
        + chunk(b"IEND", b"")
    )
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(png)


def _clamp01(v: float) -> float:
    return 0.0 if v < 0.0 else (1.0 if v > 1.0 else v)


def _rounded_rect_sdf(px: float, py: float, cx: float, cy: float, hw: float, hh: float, r: float) -> float:
    dx = abs(px - cx) - hw + r
    dy = abs(py - cy) - hh + r
    ox = max(dx, 0.0)
    oy = max(dy, 0.0)
    return math.hypot(ox, oy) + min(max(dx, dy), 0.0) - r


def _seg_dist(px: float, py: float, x1: float, y1: float, x2: float, y2: float) -> float:
    vx, vy = x2 - x1, y2 - y1
    wx, wy = px - x1, py - y1
    c1 = wx * vx + wy * vy
    if c1 <= 0.0:
        return math.hypot(px - x1, py - y1)
    c2 = vx * vx + vy * vy
    if c2 <= c1:
        return math.hypot(px - x2, py - y2)
    b = c1 / c2
    return math.hypot(px - (x1 + b * vx), py - (y1 + b * vy))


def _blend(dst: list[float], src_r: float, src_g: float, src_b: float, src_a: float) -> None:
    if src_a <= 0.0:
        return
    da = dst[3]
    oa = src_a + da * (1.0 - src_a)
    if oa <= 0.0:
        return
    dst[0] = (src_r * src_a + dst[0] * da * (1.0 - src_a)) / oa
    dst[1] = (src_g * src_a + dst[1] * da * (1.0 - src_a)) / oa
    dst[2] = (src_b * src_a + dst[2] * da * (1.0 - src_a)) / oa
    dst[3] = oa


def _render_default_icon(size: int) -> bytes:
    """Render a crisp rounded-rect monitoring pulse icon at exact pixel resolution."""
    out = bytearray(size * size * 4)
    aa = 1.25 / size
    margin = 0.04
    half = 0.5 - margin
    radius = 0.21

    # Pulse polyline points (normalized 0..1)
    pulse = [
        (0.16, 0.56),
        (0.30, 0.56),
        (0.38, 0.34),
        (0.47, 0.72),
        (0.56, 0.26),
        (0.65, 0.62),
        (0.72, 0.50),
        (0.84, 0.50),
    ]
    stroke = 0.032

    for y in range(size):
        py = (y + 0.5) / size
        for x in range(size):
            px = (x + 0.5) / size
            col = [0.0, 0.0, 0.0, 0.0]

            # Subtle drop shadow
            sd_shadow = _rounded_rect_sdf(px, py - 0.015, 0.5, 0.5, half, half, radius)
            if sd_shadow < 0.04:
                sa = _clamp01(1.0 - (sd_shadow + 0.01) / 0.05) * 0.28
                _blend(col, 2.0, 8.0, 23.0, sa)

            # Main rounded square background with deep slate->ocean gradient
            sd_bg = _rounded_rect_sdf(px, py, 0.5, 0.5, half, half, radius)
            bg_a = _clamp01(0.5 - sd_bg / aa)
            if bg_a > 0.0:
                t = _clamp01(px * 0.45 + py * 0.65)
                r = 12.0 + (22.0 - 12.0) * t
                g = 24.0 + (54.0 - 24.0) * t
                b = 48.0 + (98.0 - 48.0) * t
                # Soft cyan glow upper-right
                glow = math.exp(-((px - 0.72) ** 2 + (py - 0.26) ** 2) / 0.14)
                r += 20.0 * glow
                g += 108.0 * glow
                b += 140.0 * glow
                # Subtle inner border highlight
                if -0.018 < sd_bg < 0.0:
                    edge = 1.0 - abs(sd_bg + 0.008) / 0.010
                    edge = _clamp01(edge) * 0.25
                    r = r * (1.0 - edge) + 140.0 * edge
                    g = g * (1.0 - edge) + 225.0 * edge
                    b = b * (1.0 - edge) + 255.0 * edge
                _blend(col, min(r, 255.0), min(g, 255.0), min(b, 255.0), bg_a)

                # Inner subtle panel card
                sd_card = _rounded_rect_sdf(px, py, 0.5, 0.52, 0.36, 0.28, 0.07)
                card_a = _clamp01(0.5 - sd_card / aa) * 0.18
                _blend(col, 148.0, 210.0, 255.0, card_a)

                # Subtle horizontal grid lines inside card
                if sd_card < 0.0:
                    for gy in (0.39, 0.52, 0.65):
                        gd = abs(py - gy)
                        if gd < 0.008:
                            ga = _clamp01(0.5 - (gd - 0.003) / aa) * 0.16
                            _blend(col, 186.0, 230.0, 253.0, ga)

                # Top status dots (green / amber / cyan)
                dots = [
                    (0.24, 0.21, (52.0, 211.0, 153.0)),
                    (0.32, 0.21, (251.0, 191.0, 36.0)),
                    (0.40, 0.21, (56.0, 189.0, 248.0)),
                ]
                for dx, dy, (dr, dg, db) in dots:
                    dd = math.hypot(px - dx, py - dy) - 0.024
                    da = _clamp01(0.5 - dd / aa)
                    _blend(col, dr, dg, db, da)

                # Pulse line glow + crisp stroke
                min_d = 999.0
                for i in range(len(pulse) - 1):
                    d = _seg_dist(px, py, pulse[i][0], pulse[i][1], pulse[i + 1][0], pulse[i + 1][1])
                    if d < min_d:
                        min_d = d
                if min_d < stroke * 3.0:
                    pa_glow = math.exp(-((min_d / (stroke * 1.45)) ** 2)) * 0.42
                    _blend(col, 56.0, 224.0, 255.0, pa_glow)
                pa = _clamp01(0.5 - (min_d - stroke) / aa)
                if pa > 0.0:
                    pt = _clamp01((px - 0.16) / 0.68)
                    pr = 56.0 + (110.0 - 56.0) * pt
                    pg = 212.0 + (248.0 - 212.0) * pt
                    pb = 255.0 + (214.0 - 255.0) * pt
                    _blend(col, pr, pg, pb, pa)

                # Live endpoint dot
                end_d = math.hypot(px - 0.84, py - 0.50) - 0.036
                if end_d < 0.05:
                    _blend(col, 110.0, 248.0, 214.0, math.exp(-((max(end_d, 0.0)) / 0.03) ** 2) * 0.45)
                ea = _clamp01(0.5 - end_d / aa)
                _blend(col, 240.0, 253.0, 250.0, ea)

            idx = (y * size + x) * 4
            out[idx] = int(round(_clamp01(col[0] / 255.0) * 255.0))
            out[idx + 1] = int(round(_clamp01(col[1] / 255.0) * 255.0))
            out[idx + 2] = int(round(_clamp01(col[2] / 255.0) * 255.0))
            out[idx + 3] = int(round(_clamp01(col[3]) * 255.0))
    return bytes(out)


def _generate_from_source(src_path: Path) -> bool:
    try:
        from PIL import Image, ImageDraw
    except ImportError:
        return False

    logo = Image.open(src_path).convert("RGBA")
    base_size = 512
    canvas = Image.new("RGBA", (base_size, base_size), (0, 0, 0, 0))
    mask = Image.new("L", (base_size, base_size), 0)
    draw = ImageDraw.Draw(mask)
    draw.rounded_rectangle((16, 16, base_size - 16, base_size - 16), radius=104, fill=255)

    bg = Image.new("RGBA", (base_size, base_size), (15, 23, 42, 255))
    canvas.paste(bg, (0, 0), mask)

    fit = int(base_size * 0.68)
    logo.thumbnail((fit, fit), Image.Resampling.LANCZOS)
    ox = (base_size - logo.width) // 2
    oy = (base_size - logo.height) // 2
    canvas.alpha_composite(logo, (ox, oy))

    FPK_DIR.mkdir(parents=True, exist_ok=True)
    UI_IMG_DIR.mkdir(parents=True, exist_ok=True)
    for name in ("ICON.PNG", "ICON_256.PNG"):
        canvas.resize((256, 256), Image.Resampling.LANCZOS).save(FPK_DIR / name, "PNG", optimize=True)
    for size in SIZES:
        canvas.resize((size, size), Image.Resampling.LANCZOS).save(UI_IMG_DIR / f"icon_{size}.png", "PNG", optimize=True)
    return True


def main() -> None:
    if len(sys.argv) > 1 and Path(sys.argv[1]).is_file():
        if _generate_from_source(Path(sys.argv[1])):
            print(f"Generated icons from source: {sys.argv[1]}")
            return
        print("Pillow not installed; falling back to built-in icon renderer", file=sys.stderr)

    # Render highest-res or direct sizes
    for size in SIZES:
        rgba = _render_default_icon(size)
        _write_png(UI_IMG_DIR / f"icon_{size}.png", size, size, rgba)
        if size == 256:
            _write_png(FPK_DIR / "ICON.PNG", 256, 256, rgba)
            _write_png(FPK_DIR / "ICON_256.PNG", 256, 256, rgba)
    print("Generated built-in rounded-rectangle Komari icons.")


if __name__ == "__main__":
    main()
