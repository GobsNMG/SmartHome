#!/usr/bin/env python3
"""Face ../index.html din slides.html: fonturile și pozele intră în fișier, ca să meargă fără internet.
Rulează: python3 docs/prezentare/surse/build.py"""
import base64, pathlib, re, sys
here = pathlib.Path(__file__).resolve().parent
fonts = here.parents[2] / "web/node_modules/@fontsource-variable/manrope/files"
uri = lambda p, kind: f"data:{kind};base64," + base64.b64encode(p.read_bytes()).decode()
page = (here / "slides.html").read_text()
page = re.sub(r"\{\{img:([\w-]+)\}\}", lambda m: uri(here / f"{m[1]}.jpg", "image/jpeg"), page)
page = re.sub(r"\{\{font:([\w-]+)\}\}", lambda m: uri(fonts / f"manrope-{m[1]}-wght-normal.woff2", "font/woff2"), page)
if len(sys.argv) > 1:
    pathlib.Path(sys.argv[1]).write_text(page)  # fără antet, pentru publicare
head = '<!doctype html>\n<html lang="ro">\n<meta charset="utf-8">\n<meta name="viewport" content="width=device-width,initial-scale=1,viewport-fit=cover">\n'
(here.parent / "index.html").write_text(head + page + "\n</html>\n")
print("docs/prezentare/index.html", (here.parent / "index.html").stat().st_size // 1024, "KB")
