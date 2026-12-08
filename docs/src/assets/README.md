# SlopCop branding

The Gumshoe mark and the icons are slopcop.com's: a hat with a red band over two lapels, drawn on a
48-pixel grid. They are built by `client/scripts/logo-icons.py` in `bifrost-service` (run it with
`--docs` pointing at this folder's parent), which writes `gumshoe-light.svg`, `gumshoe-dark.svg`,
`public/favicon-light.png`, `public/favicon-dark.png`, `public/favicon.ico`, `public/icon-192.png` and
`public/apple-touch-icon.png`, and redraws the mark in `public/og.png`. The mark's ink is the
documentation theme's text colour (night `#15171c` on white, white on night) and the hat band stays
`#ee3c42`; the tab icons are night on a light tab bar and bone on a dark one. Beside the name the mark is
0.96 of the name's font size, so that one pixel of the mark is one pixel of a letter.

The header uses the same Redaction 20 Bold wordmark subset and spacing as
the public landing page. The subset and its SIL Open Font License are in
`public/fonts/Redaction_20-Bold-wordmark.woff2` and `public/fonts/Redaction-OFL.txt`.
The headline of the documentation home page is Redaction 20 Regular, text is
Overused Grotesk, and code is Commit Mono, as on slopcop.com
(`src/styles/tokens.css`).
The social card is the finished picture `public/og.png`; nothing renders it at build time.

The home page's pictures are one-bit art in the manner of the pictures on slopcop.com: greys become a
4x4 Bayer pattern of whole pixels, shown one pixel to a pixel. The cards' icons are in `icons/`, on a
96-pixel grid; their ink is `currentColor`, so they follow the theme, and their one accent is `#ee3c42`.
`hero-plate.png`, the desk beside the headline, is white pixels on transparent, which the hero uses as a
mask over the text colour; it is 720 by 480 and is cropped, never scaled. Each began as a generated noir
studio picture of its subject (grayscale on black, with an icon's accent in flat red) and was made with
`scripts/dither.py icon SOURCE.png icons/NAME` or `scripts/dither.py plate SOURCE.png hero-plate.png`.
The sources are not kept here; to redraw one, make a new source and run the script again.
`SlopCopNavCard` takes an icon's name, without `.svg`, as `icon`.
