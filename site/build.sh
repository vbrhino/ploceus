#!/usr/bin/env bash
# Puts the landing page and the demo together. The demo is the real UI with demo.js in front of it.
set -euo pipefail
out=${1:?usage: site/build.sh <output dir>}
mkdir -p "$out/demo"
out=$(cd "$out" && pwd)
cd "$(dirname "$0")/.."

cp site/index.html site/ui.png site/how-it-works.svg internal/ui/static/icon.svg "$out/"
cp internal/ui/static/* site/demo.js "$out/demo/"

line='<p class="soft" style="flex:1 1 100%;font-size:13px">Demo with made-up data and shortened waiting times. It runs in your browser only. <a href="../">About Ploceus</a></p>'
sed -e 's#<script src="app.js"#<script src="demo.js" defer></script>&#' -e "s#<header id=\"bar\">#&$line#" internal/ui/static/index.html > "$out/demo/index.html"
for added in 'src="demo.js"' 'made-up data'; do
  grep -q "$added" "$out/demo/index.html" || { echo "internal/ui/static/index.html changed: can't add $added" >&2; exit 1; }
done
