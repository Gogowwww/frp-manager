#!/usr/bin/env bash
# Construit l'archive de transition frp-manager.zip à partir des assets d'une
# release sans zip. Les panels ≤ 1.11.0 ne connaissent que cette archive : ils
# extraient frp-manager/bin/frp-manager-linux-<arch> et install.sh ; un app.py
# optionnel fait passer les panels Python ≤ 0.0.57 au programme Go.
#
#   bash packaging/build-transition-zip.sh <assets-dir> <output-dir>
#
# L'archive n'est pas signée ici : le workflow transition-zip.yml le fait avec
# UPDATE_SIGNING_KEY, puis l'ajoute à la release.
#
# Builds the transition frp-manager.zip from the assets of a zip-free release.
# Panels ≤ 1.11.0 only know that archive: they extract
# frp-manager/bin/frp-manager-linux-<arch> and install.sh; an optional app.py
# moves Python panels ≤ 0.0.57 to the Go program.
#
#   bash packaging/build-transition-zip.sh <assets-dir> <output-dir>
#
# The archive is not signed here: transition-zip.yml signs it with
# UPDATE_SIGNING_KEY, then uploads it to the release.
set -euo pipefail

ASSETS_DIR="${1:?usage: build-transition-zip.sh <assets-dir> <output-dir>}"
OUT_DIR="${2:?usage: build-transition-zip.sh <assets-dir> <output-dir>}"

for arch in amd64 arm64 armv7; do
    [ -f "$ASSETS_DIR/frp-manager-linux-$arch" ] \
        || { echo "Binaire absent : $ASSETS_DIR/frp-manager-linux-$arch" >&2; exit 1; }
done
[ -f "$ASSETS_DIR/install.sh" ] || { echo "install.sh absent de $ASSETS_DIR" >&2; exit 1; }
[ -f "$ASSETS_DIR/SHA256SUMS" ] || { echo "SHA256SUMS absent de $ASSETS_DIR" >&2; exit 1; }
command -v zip >/dev/null || { echo "zip requis" >&2; exit 1; }

# Les sommes publiées couvrent les trois binaires ; install.sh est vérifié
# syntaxiquement, comme lors de la release normale.
# The published sums cover the three binaries; install.sh is syntax-checked as
# in the normal release.
bash -n "$ASSETS_DIR/install.sh"
(cd "$ASSETS_DIR" && sha256sum -c SHA256SUMS >/dev/null)

case "$OUT_DIR" in
    ""|"/"|"."|"..") echo "Répertoire de sortie refusé : $OUT_DIR" >&2; exit 1 ;;
esac
rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR/frp-manager/bin"
cp "$ASSETS_DIR"/frp-manager-linux-amd64 \
   "$ASSETS_DIR"/frp-manager-linux-arm64 \
   "$ASSETS_DIR"/frp-manager-linux-armv7 \
   "$OUT_DIR/frp-manager/bin/"
chmod 755 "$OUT_DIR"/frp-manager/bin/frp-manager-linux-*
cp "$ASSETS_DIR/install.sh" "$OUT_DIR/frp-manager/install.sh"
chmod 755 "$OUT_DIR/frp-manager/install.sh"
# Pont optionnel : l'ancien panel Python copie app.py puis le relance ; ce
# fichier télécharge ensuite le binaire Go de la même release.
# Optional bridge: the old Python panel copies app.py then restarts it; that
# file then downloads the Go binary of the same release.
if [ -f "$ASSETS_DIR/app.py" ]; then
    cp "$ASSETS_DIR/app.py" "$OUT_DIR/frp-manager/app.py"
    chmod 755 "$OUT_DIR/frp-manager/app.py"
fi

(cd "$OUT_DIR" && zip -qr frp-manager.zip frp-manager)
(cd "$OUT_DIR" && sha256sum frp-manager.zip > frp-manager.zip.sha256)

# Même arborescence que l'ancienne archive : le panel ≤ 1.11.0 cherche les
# entrées par suffixe (« bin/frp-manager-linux-<arch> » et « install.sh »).
# Same layout as the old archive: panel ≤ 1.11.0 matches entries by suffix
# ("bin/frp-manager-linux-<arch>" and "install.sh").
if command -v unzip >/dev/null; then
    entries=$(unzip -Z1 "$OUT_DIR/frp-manager.zip")
    for arch in amd64 arm64 armv7; do
        printf '%s\n' "$entries" | grep -qx "frp-manager/bin/frp-manager-linux-$arch" \
            || { echo "Entrée absente : frp-manager/bin/frp-manager-linux-$arch" >&2; exit 1; }
    done
    printf '%s\n' "$entries" | grep -qx 'frp-manager/install.sh' \
        || { echo "Entrée absente : frp-manager/install.sh" >&2; exit 1; }
    if [ -f "$ASSETS_DIR/app.py" ]; then
        printf '%s\n' "$entries" | grep -qx 'frp-manager/app.py' \
            || { echo "Entrée absente : frp-manager/app.py" >&2; exit 1; }
    fi
fi

size=$(wc -c < "$OUT_DIR/frp-manager.zip" | tr -d ' ')
[ "$size" -ge 1048576 ] || { echo "Archive trop petite : $size octets" >&2; exit 1; }

echo "Archive de transition créée : $OUT_DIR/frp-manager.zip ($size octets)"
cat "$OUT_DIR/frp-manager.zip.sha256"
