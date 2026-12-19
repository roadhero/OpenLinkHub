#!/usr/bin/env python3
"""Check stand dashboard screenshots.

Usage: check.py DIR NAME [NAME ...]

For each DIR/NAME.png:
  - the image is exactly 1024 x 600 (Firefox captures the full page, so any
    vertical overflow changes the size);
  - it has no #ff00ff pixel (the page paints a magenta bar when something
    does not fit);
  - the pixel at (5, 5) is the page background;
  - the rule that opens the Raspberry Pi band is there (y 474-475), or, for a
    screenshot of a host without the Pi's sensors, is not.

Exits 1 if any screenshot is missing or fails.
"""

import os
import sys

from PIL import Image

SIZE = (1024, 600)
BACKGROUND = (0x0C, 0x14, 0x1B)
MAGENTA = (0xFF, 0x00, 0xFF)
PROBE_AT = (5, 5)
RULE = (0x1E, 0x2B, 0x33)
PI_RULE_AT = (512, 475)
# Screenshots that must not show the Raspberry Pi band.
NO_PI_BAND = {"no-pi"}


def check(path, name):
    """Return the list of problems found in one screenshot."""
    if not os.path.isfile(path):
        return ["missing"]

    with Image.open(path) as image:
        rgb = image.convert("RGB")

    problems = []
    if rgb.size != SIZE:
        problems.append("size is %d x %d, want %d x %d" % (rgb.size + SIZE))
    magenta = sum(count for count, colour in rgb.getcolors(rgb.width * rgb.height) if colour == MAGENTA)
    if magenta:
        problems.append("%d magenta pixels: something overflows" % magenta)
    if rgb.width > PROBE_AT[0] and rgb.height > PROBE_AT[1]:
        found = rgb.getpixel(PROBE_AT)
        if found != BACKGROUND:
            problems.append("pixel at %s is #%02x%02x%02x, want #%02x%02x%02x" % ((PROBE_AT,) + found + BACKGROUND))
    if rgb.width > PI_RULE_AT[0] and rgb.height > PI_RULE_AT[1]:
        has_band = rgb.getpixel(PI_RULE_AT) == RULE
        if name in NO_PI_BAND and has_band:
            problems.append("the Raspberry Pi band is shown, want it hidden")
        if name not in NO_PI_BAND and not has_band:
            problems.append("the Raspberry Pi band rule is missing at %s" % (PI_RULE_AT,))
    return problems


def main(argv):
    if len(argv) < 3:
        print(__doc__, file=sys.stderr)
        return 2

    directory, names = argv[1], argv[2:]
    failed = 0
    for name in names:
        problems = check(os.path.join(directory, name + ".png"), name)
        if problems:
            failed += 1
            print("FAIL  %s: %s" % (name, "; ".join(problems)))
        else:
            print("ok    %s" % name)

    print("%d of %d screenshots passed" % (len(names) - failed, len(names)))
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
