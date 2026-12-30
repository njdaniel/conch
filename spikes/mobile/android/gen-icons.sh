#!/usr/bin/env bash
# The app's icon files (#3005), cut from the browser app's icon,
# web/public/pwa-512.png (the white shell on the dark teal tile). Nothing is
# drawn here: the shell is lifted off its tile, scaled and placed.
#
#   ic_launcher_foreground  the shell alone, for the adaptive icon's
#                           foreground, its monochrome layer (Android tints
#                           it) and the splash; 108 dp, the shell inside the
#                           66 dp every mask keeps
#   ic_launcher             the tile as it is, 48 dp
#   ic_launcher_round       the same on a disc, 48 dp
#   src/app/assets/conch.png  the tile, for the sign-in and loading screens
#
# The tile's colour is ic_launcher_background in res/values/colors.xml. Needs
# ImageMagick 6 or 7; run it again only when the artwork changes, and commit
# what it writes.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(git -C "$here" rev-parse --show-toplevel)
art=$root/web/public/pwa-512.png
res=$here/android/app/src/main/res
tile='#0e323d'
im=$(command -v magick || command -v convert) || { echo "gen-icons: ImageMagick is missing" >&2; exit 1; }
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# The picture alone, without dates, so that the same artwork gives the same files.
out=(-strip -define png:exclude-chunk=all)

# The shell: how far each pixel is from the tile's colour to white is how
# much of the shell it holds. Its box in the artwork is 284x332 at 119,85.
"$im" "$art" -crop 284x332+119+85 +repage -alpha off -colorspace Gray -level 17%,97% "$tmp/mask.png"
"$im" -size 284x332 xc:white "$tmp/mask.png" -alpha off -compose CopyOpacity -composite "$tmp/shell.png"

for d in mdpi:1 hdpi:1.5 xhdpi:2 xxhdpi:3 xxxhdpi:4; do
    name=${d%%:*}
    px() { awk -v dp="$1" -v k="${d##*:}" 'BEGIN { printf "%d", dp * k }'; }
    dir=$res/mipmap-$name
    mkdir -p "$dir"
    "$im" "$tmp/shell.png" -filter Lanczos -resize "x$(px 48)" -background none -gravity center \
        -extent "$(px 108)x$(px 108)" "${out[@]}" "PNG32:$dir/ic_launcher_foreground.png"
    "$im" "$art" -filter Lanczos -resize "$(px 48)x$(px 48)" "${out[@]}" "PNG32:$dir/ic_launcher.png"
    "$im" -size 384x384 xc:none -fill "$tile" -draw "circle 192,192 192,2" \
        \( "$tmp/shell.png" -resize x240 \) -gravity center -composite \
        -filter Lanczos -resize "$(px 48)x$(px 48)" "${out[@]}" "PNG32:$dir/ic_launcher_round.png"
done

mkdir -p "$here/src/app/assets"
"$im" "$art" -filter Lanczos -resize 192x192 "${out[@]}" "PNG32:$here/src/app/assets/conch.png"
