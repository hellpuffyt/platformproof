"""Runs platformproof on real public images and draws exactly what it prints into docs/images.

Usage: see docs/images/README.md. Needs macOS (font Menlo), Pillow and the internet.
"""

import pathlib
import subprocess

from PIL import Image, ImageDraw, ImageFont

ROOT = pathlib.Path(__file__).resolve().parent.parent
IMAGES = ROOT / "docs" / "images"
SHOTS = {
    "wrong": "platformproof quay.io/oauth2-proxy/oauth2-proxy:v7.2.0",
    "clean": "platformproof --platform linux/arm64 golang:1-alpine",
}
THEMES = {
    "light": {"back": "#ffffff", "text": "#1f2328", "dim": "#59636e", "bad": "#cf222e", "good": "#1a7f37"},
    "dark": {"back": "#0d1117", "text": "#e6edf3", "dim": "#9198a1", "bad": "#ff7b72", "good": "#3fb950"},
}


def font(size, bold=False):
    return ImageFont.truetype("/System/Library/Fonts/Menlo.ttc", size, index=1 if bold else 0)


def colour(line):
    if line.startswith(("reading", "sha256:")):
        return "dim"
    if line.startswith(("WRONG", "        amd64")):
        return "bad"
    return "good" if line.startswith("ok ") else "text"


def draw(lines, theme, size, title=None, canvas=None):
    colours, step = THEMES[theme], round(size * 1.5)
    margin = 60 if canvas else size
    width = max(font(size, i == 0).getlength(line) for i, line in enumerate(lines))
    top = 250 if title else margin
    full = canvas or (round(width) + 2 * margin, top + step * len(lines) + margin)
    assert margin + width <= full[0] and top + step * len(lines) <= full[1], "the output does not fit"
    picture = Image.new("RGB", full, colours["back"])
    pen = ImageDraw.Draw(picture)
    if title:
        pen.text((margin, 50), title[0], fill=colours["text"], font=font(76, bold=True))
        pen.text((margin, 160), title[1], fill=colours["dim"], font=font(30))
    for i, line in enumerate(lines):
        pen.text((margin, top + i * step), line, fill=colours[colour(line)], font=font(size, i == 0))
    return picture


for name, command in SHOTS.items():
    run = subprocess.run([ROOT / "platformproof", *command.split()[1:]], stdout=subprocess.PIPE,
                         stderr=subprocess.STDOUT, text=True)
    lines = ["$ " + command, *run.stdout.rstrip().split("\n"), "$ echo $?", str(run.returncode)]
    assert str(pathlib.Path.home()) not in run.stdout and "platformproof: " not in run.stdout, run.stdout
    print("\n".join(lines), end="\n\n")
    for theme in THEMES:
        draw(lines, theme, 26).save(IMAGES / f"{name}-{theme}.png", optimize=True)
    if name == "wrong":
        short = [line for line in lines[:-2] if not line.startswith("reading")]
        title = ("platformproof", "Is the arm64 image really arm64 inside?")
        draw(short, "dark", 22, title, (1280, 640)).save(IMAGES / "social-preview.png", optimize=True)
