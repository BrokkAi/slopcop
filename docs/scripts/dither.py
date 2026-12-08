"""Dither a noir source picture into one-bit art, ordered with a 4x4 Bayer matrix like slopcop.com's pictures.

  dither.py icon SRC OUT_STEM [GRID]   a card icon: OUT_STEM.svg, ink in currentColor and the accent in #ee3c42,
                                       on a GRID-pixel square (96), plus OUT_STEM-preview.png to look at
  dither.py plate SRC OUT.png [WIDTH]  the home page's picture: white pixels on transparent, WIDTH pixels wide (720)

The source is a grayscale picture on black; in an icon's source the accent is flat saturated red. Needs Pillow and
NumPy. See src/assets/README.md.
"""
import sys

import numpy as np
from PIL import Image, ImageFilter

BAYER = (np.array([[0, 8, 2, 10], [12, 4, 14, 6], [3, 11, 1, 9], [15, 7, 13, 5]], np.float32) + 0.5) / 16
NIGHT, WHITE, RED = (21, 23, 28), (255, 255, 255), (238, 60, 66)


def ordered(lum):
    """The pixels that are ink: lum (0 to 1) against the Bayer threshold tiled over it."""
    h, w = lum.shape
    return lum > np.tile(BAYER, (h // 4 + 1, w // 4 + 1))[:h, :w]


def to_array(im):
    return np.asarray(im).astype(np.float32) / 255


def to_image(a):
    return Image.fromarray((np.clip(a, 0, 1) * 255).astype(np.uint8))


def row_runs(mask):
    """An SVG path of one-pixel-high rectangles, one for each run of set pixels in a row."""
    d = []
    for y, row in enumerate(mask):
        edges = np.flatnonzero(np.diff(np.concatenate(([0], row.astype(np.int8), [0]))))
        for start, end in zip(edges[::2], edges[1::2]):
            d.append(f"M{start} {y}h{end - start}v1h-{end - start}z")
    return "".join(d)


def icon(src, stem, grid=96, gamma=1.35, lift=1.1):
    rgb = to_array(Image.open(src).convert("RGB"))
    r, g, b = rgb[..., 0], rgb[..., 1], rgb[..., 2]
    hi, lo = rgb.max(-1), rgb.min(-1)
    sat = (hi - lo) / np.maximum(hi, 1e-6)
    is_red = (r > 0.35) & (sat > 0.45) & (r >= g * 1.6) & (r >= b * 1.4)
    lum = np.where(is_red, 0, 0.2126 * r + 0.7152 * g + 0.0722 * b)

    # A square around the object, with a small margin.
    ys, xs = np.nonzero((lum > 0.06) | is_red)
    cy, cx = (ys.min() + ys.max()) / 2, (xs.min() + xs.max()) / 2
    half = max(ys.max() - ys.min(), xs.max() - xs.min()) / 2 * 1.04
    box = (int(cx - half), int(cy - half), int(cx + half), int(cy + half))

    def shrink(a):
        return to_image(a).crop(box).resize((grid, grid), Image.LANCZOS)

    tone = to_array(shrink(lum).filter(ImageFilter.UnsharpMask(radius=1.2, percent=90, threshold=2)))
    lit = tone > 0.05
    if lit.any():
        tone = tone / max(np.percentile(tone[lit], 99), 1e-3)
    tone = np.clip(tone, 0, 1) ** gamma * lift
    red = to_array(shrink(is_red.astype(np.float32))) > 0.5
    ink = ordered(tone) & ~red

    svg = (f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {grid} {grid}" shape-rendering="crispEdges" aria-hidden="true">'
           f'<path fill="currentColor" d="{row_runs(ink)}"/><path fill="#ee3c42" d="{row_runs(red)}"/></svg>\n')
    with open(stem + ".svg", "w") as f:
        f.write(svg)

    # The icon on the night and on paper, side by side, four times its size.
    scale, gap = 4, 8
    preview = Image.new("RGB", ((grid * 2 + gap) * scale, grid * scale), WHITE)
    for i, (ground, ink_colour) in enumerate([(NIGHT, WHITE), (WHITE, NIGHT)]):
        a = np.empty((grid, grid, 3), np.uint8)
        a[:] = ground
        a[ink] = ink_colour
        a[red] = RED
        preview.paste(Image.fromarray(a).resize((grid * scale, grid * scale), Image.NEAREST), (i * (grid + gap) * scale, 0))
    preview.save(stem + "-preview.png")
    print(f"{stem}.svg: {len(svg)} bytes")


def plate(src, out, width=720, black=0.14, gamma=1.25, lift=1.05):
    gray = Image.open(src).convert("L")
    height = round(gray.height * width / gray.width)
    tone = to_array(gray.resize((width, height), Image.LANCZOS))
    tone = np.clip(tone / max(np.percentile(tone, 99.5), 1e-3), 0, 1)
    # Raise the black point, so the dark ground of the photograph is no pattern at all.
    tone = np.clip((tone - black) / (1 - black), 0, 1) ** gamma * lift
    a = np.zeros((height, width, 4), np.uint8)
    a[ordered(tone)] = (*WHITE, 255)
    Image.fromarray(a).save(out, optimize=True)
    print(f"{out}: {width}x{height}")


def main():
    args = sys.argv[1:]
    if len(args) in (3, 4) and args[0] == "icon":
        icon(args[1], args[2], *map(int, args[3:]))
    elif len(args) in (3, 4) and args[0] == "plate":
        plate(args[1], args[2], *map(int, args[3:]))
    else:
        sys.exit(__doc__)


if __name__ == "__main__":
    main()
