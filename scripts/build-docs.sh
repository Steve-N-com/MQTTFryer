#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-only
# Render the explicit list of public project guides; never inspect runtime config or source declarations.
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
out=${1:-"$root/docs/site"}
mkdir -p -- "$out"
out=$(cd -- "$out" && pwd)
if [[ -n $(find "$out" -mindepth 1 -maxdepth 1 -print -quit) ]]; then
  printf 'Documentation output directory must be empty: %s\n' "$out" >&2
  exit 1
fi

tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT

cat > "$tmp/links.lua" <<'LUA'
local pages = {
  ["README.md"] = "index.html",
  ["CONTRIBUTING.md"] = "contributing.html",
  ["SECURITY.md"] = "security.html",
  ["RELEASING.md"] = "releasing.html",
  ["THIRD_PARTY_NOTICES.md"] = "third-party-notices.html",
}
function Link(link)
  local path, fragment = link.target:match("^([^#]+)(.*)$")
  if path and pages[path] then
    link.target = pages[path] .. fragment
  end
  return link
end
LUA

cat > "$tmp/nav.html" <<'HTML'
<nav aria-label="Project documentation">
  <a href="index.html">Usage</a> |
  <a href="contributing.html">Development</a> |
  <a href="security.html">Security</a> |
  <a href="releasing.html">Releases</a> |
  <a href="third-party-notices.html">Third-party notices</a> |
  <a href="https://github.com/Steve-N-com/MQTTFryer">GitHub</a>
</nav>
HTML

# Copy only the two public branding assets, preserving README image paths.
mkdir -p -- "$out/internal/web"
cp -- "$root/internal/web/mqttfryer-icon.svg" "$root/internal/web/mqttfryer-icon.png" "$out/internal/web/"
cat > "$tmp/favicon.html" <<'HTML'
<link rel="icon" type="image/svg+xml" href="internal/web/mqttfryer-icon.svg">
HTML

render() {
  pandoc --from=gfm --to=html5 --standalone \
    --metadata "pagetitle=$3 | MQTTFryer" \
    --lua-filter="$tmp/links.lua" --include-before-body="$tmp/nav.html" \
    --include-in-header="$tmp/favicon.html" \
    --output="$out/$2" "$root/$1"
}

render README.md index.html Usage
render CONTRIBUTING.md contributing.html Development
render SECURITY.md security.html Security
render RELEASING.md releasing.html Releases
render THIRD_PARTY_NOTICES.md third-party-notices.html 'Third-party notices'
cp -- "$root/LICENSE" "$out/LICENSE"
