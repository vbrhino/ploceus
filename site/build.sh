#!/usr/bin/env bash
# Puts the landing page and the demo together. The demo is the real UI with demo.js in front of it.
set -euo pipefail
out=${1:?usage: site/build.sh <output dir>}
mkdir -p "$out/demo"
out=$(cd "$out" && pwd)
cd "$(dirname "$0")/.."

cp site/index.html site/ui.png site/how-it-works.svg internal/ui/static/icon.svg "$out/"
cp internal/ui/static/* site/demo.js "$out/demo/"

line='<p class="soft" style="grid-area:2/1;padding:6px 24px;font-size:13px;background:var(--raised);border-bottom:1px solid var(--line)">Demo with made-up data and shortened waiting times. It runs in your browser only. <a href="../">About Ploceus</a></p>'
sed -e 's#<script src="app.js"#<script src="demo.js" defer></script>&#' -e "s#<p id=\"stale\"#$line&#" internal/ui/static/index.html > "$out/demo/index.html"
for added in 'src="demo.js"' 'made-up data'; do
  grep -q "$added" "$out/demo/index.html" || { echo "internal/ui/static/index.html changed: can't add $added" >&2; exit 1; }
done
