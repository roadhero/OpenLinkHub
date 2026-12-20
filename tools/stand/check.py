#!/usr/bin/env python3
"""Check stand dashboard screenshots.

Usage: check.py [--height N] DIR NAME [NAME ...]

N is the viewport height the screenshots were taken at, 600 (the default) to
768. The page keeps everything above the lower area where it is and keeps the
Raspberry Pi band and the footer at the bottom, so the positions below are
given for 600. The footer moves down by N - 600. The band grows with the
height, by 36 pixels at 768, so its rule moves down by that much less.

For each DIR/NAME.png:
  - the image is exactly 1024 x N (Firefox captures the full page, so any
    vertical overflow changes the size);
  - it has no #ff00ff pixel (the page paints a magenta bar when something
    does not fit);
  - the pixel at (5, 5) is the page background;
  - the rules under the header (y 84-85) and under the main row (y 278-279)
    are there: neither moves with the height;
  - the rule that opens the Raspberry Pi band is there (y 474-475), or, for a
    screenshot of a host without the Pi's sensors, is not;
  - the footer text is there (y 571-587, left);
  - the rows between the Pi band's rule and its content (y 476-481), and the
    rows below the footer (from y 590), are background only: nothing is left
    behind where the band or the footer would be at another height.

Exits 1 if any screenshot is missing or fails.
"""

import os
import sys

from PIL import Image

WIDTH = 1024
MIN_HEIGHT = 600
MAX_HEIGHT = 768
BACKGROUND = (0x0C, 0x14, 0x1B)
MAGENTA = (0xFF, 0x00, 0xFF)
PROBE_AT = (5, 5)
RULE = (0x1E, 0x2B, 0x33)
FIXED_RULES_AT = ((512, 85), (512, 279))
# At 600; all of these move down with the height.
PI_RULE_AT = (512, 475)
PI_GAP_ROWS = (476, 482)
# How much taller the band is at the maximum height; in proportion below it.
PI_BAND_MAX_GROWTH = 36
FOOTER_BOX = (33, 571, 300, 588)
BELOW_FOOTER = 590
# Screenshots that must not show the Raspberry Pi band.
NO_PI_BAND = {"no-pi"}


def only_background(rgb, top, bottom):
    """Report whether rows top to bottom - 1 hold nothing but background."""
    colours = rgb.crop((0, top, rgb.width, bottom)).getcolors(rgb.width * (bottom - top))
    return [colour for _, colour in colours] == [BACKGROUND]


def check(path, name, height):
    """Return the list of problems found in one screenshot."""
    if not os.path.isfile(path):
        return ["missing"]

    with Image.open(path) as image:
        rgb = image.convert("RGB")

    size = (WIDTH, height)
    if rgb.size != size:
        # Every position below assumes the size.
        return ["size is %d x %d, want %d x %d" % (rgb.size + size)]

    extra = height - MIN_HEIGHT
    problems = []
    magenta = sum(count for count, colour in rgb.getcolors(rgb.width * rgb.height) if colour == MAGENTA)
    if magenta:
        problems.append("%d magenta pixels: something overflows" % magenta)
    found = rgb.getpixel(PROBE_AT)
    if found != BACKGROUND:
        problems.append("pixel at %s is #%02x%02x%02x, want #%02x%02x%02x" % ((PROBE_AT,) + found + BACKGROUND))

    for at in FIXED_RULES_AT:
        if rgb.getpixel(at) != RULE:
            problems.append("the rule at %s is missing" % (at,))

    band_shift = extra - round(extra * PI_BAND_MAX_GROWTH / (MAX_HEIGHT - MIN_HEIGHT))
    pi_rule_at = (PI_RULE_AT[0], PI_RULE_AT[1] + band_shift)
    has_band = rgb.getpixel(pi_rule_at) == RULE
    if name in NO_PI_BAND and has_band:
        problems.append("the Raspberry Pi band is shown, want it hidden")
    if name not in NO_PI_BAND and not has_band:
        problems.append("the Raspberry Pi band rule is missing at %s" % (pi_rule_at,))
    if not only_background(rgb, PI_GAP_ROWS[0] + band_shift, PI_GAP_ROWS[1] + band_shift):
        problems.append("something is drawn right under the Raspberry Pi band rule")

    left, top, right, bottom = FOOTER_BOX
    footer = rgb.crop((left, top + extra, right, bottom + extra))
    if len(footer.getcolors(footer.width * footer.height)) < 2:
        problems.append("the footer text is missing at y %d" % (top + extra))
    if not only_background(rgb, BELOW_FOOTER + extra, height):
        problems.append("something is drawn below the footer")
    return problems


def main(argv):
    args = argv[1:]
    height = MIN_HEIGHT
    if len(args) >= 2 and args[0] == "--height":
        if not args[1].isdigit() or not MIN_HEIGHT <= int(args[1]) <= MAX_HEIGHT:
            print("check: height must be %d to %d" % (MIN_HEIGHT, MAX_HEIGHT), file=sys.stderr)
            return 2
        height = int(args[1])
        args = args[2:]
    if len(args) < 2:
        print(__doc__, file=sys.stderr)
        return 2

    directory, names = args[0], args[1:]
    failed = 0
    for name in names:
        problems = check(os.path.join(directory, name + ".png"), name, height)
        if problems:
            failed += 1
            print("FAIL  %s: %s" % (name, "; ".join(problems)))
        else:
            print("ok    %s" % name)

    print("%d of %d screenshots passed" % (len(names) - failed, len(names)))
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
