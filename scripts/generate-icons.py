#!/usr/bin/env python3
"""Generate fnOS FPK icons (root ICON.PNG, ICON_256.PNG, and app/ui/images/icon_*.png)
from a source PNG file or URL (defaults to Komari's official docs logo).
"""

from __future__ import annotations

import shutil
import subprocess
import sys
import tempfile
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
FPK_DIR = ROOT / "fpk"
UI_IMG_DIR = FPK_DIR / "app" / "ui" / "images"
SIZES = [64, 128, 192, 256, 512]
DEFAULT_LOGO_URL = "https://komari-document.pages.dev/assets/favicon.png"


def _resize_with_pil(src_path: Path) -> bool:
    try:
        from PIL import Image
    except ImportError:
        return False

    logo = Image.open(src_path).convert("RGBA")
    FPK_DIR.mkdir(parents=True, exist_ok=True)
    UI_IMG_DIR.mkdir(parents=True, exist_ok=True)
    for size in SIZES:
        out = logo.resize((size, size), Image.Resampling.LANCZOS)
        out.save(UI_IMG_DIR / f"icon_{size}.png", "PNG", optimize=True)
        if size == 256:
            out.save(FPK_DIR / "ICON.PNG", "PNG", optimize=True)
            out.save(FPK_DIR / "ICON_256.PNG", "PNG", optimize=True)
    return True


def _resize_with_ffmpeg(src_path: Path) -> bool:
    ffmpeg = shutil.which("ffmpeg")
    if not ffmpeg:
        return False

    FPK_DIR.mkdir(parents=True, exist_ok=True)
    UI_IMG_DIR.mkdir(parents=True, exist_ok=True)
    for size in SIZES:
        dest = UI_IMG_DIR / f"icon_{size}.png"
        subprocess.run(
            [
                ffmpeg,
                "-y",
                "-loglevel",
                "error",
                "-i",
                str(src_path),
                "-vf",
                f"scale={size}:{size}:flags=lanczos",
                "-frames:v",
                "1",
                str(dest),
            ],
            check=True,
        )
    shutil.copy2(UI_IMG_DIR / "icon_256.png", FPK_DIR / "ICON.PNG")
    shutil.copy2(UI_IMG_DIR / "icon_256.png", FPK_DIR / "ICON_256.PNG")
    return True


def _resize_with_sips(src_path: Path) -> bool:
    sips = shutil.which("sips")
    if not sips:
        return False

    FPK_DIR.mkdir(parents=True, exist_ok=True)
    UI_IMG_DIR.mkdir(parents=True, exist_ok=True)
    for size in SIZES:
        dest = UI_IMG_DIR / f"icon_{size}.png"
        subprocess.run(
            [sips, "-s", "format", "png", "-z", str(size), str(size), str(src_path), "--out", str(dest)],
            check=True,
            stdout=subprocess.DEVNULL,
        )
    shutil.copy2(UI_IMG_DIR / "icon_256.png", FPK_DIR / "ICON.PNG")
    shutil.copy2(UI_IMG_DIR / "icon_256.png", FPK_DIR / "ICON_256.PNG")
    return True


def main() -> None:
    target = sys.argv[1] if len(sys.argv) > 1 else DEFAULT_LOGO_URL
    tmp_file: Path | None = None
    try:
        if target.startswith(("http://", "https://")):
            fd, tmp_name = tempfile.mkstemp(suffix=".png", prefix="komari-logo-")
            import os

            os.close(fd)
            tmp_file = Path(tmp_name)
            req = urllib.request.Request(target, headers={"User-Agent": "fn-komari-icon-gen/1.0"})
            with urllib.request.urlopen(req, timeout=20) as resp:
                tmp_file.write_bytes(resp.read())
            src_path = tmp_file
        else:
            src_path = Path(target).resolve()
            if not src_path.is_file():
                raise SystemExit(f"Source image not found: {src_path}")

        if _resize_with_pil(src_path) or _resize_with_ffmpeg(src_path) or _resize_with_sips(src_path):
            print(f"Generated all FPK icons from: {target}")
            return

        raise SystemExit("Neither Pillow, ffmpeg, nor sips is available to resize PNG icons.")
    finally:
        if tmp_file and tmp_file.exists():
            tmp_file.unlink()


if __name__ == "__main__":
    main()
