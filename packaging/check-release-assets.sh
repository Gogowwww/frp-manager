#!/bin/sh
# Vérifie les assets de release avant signature : les trois binaires ELF, un
# SHA256SUMS cohérent et un install.sh valide.
#
#   sh packaging/check-release-assets.sh dist/release
#
# Release asset check before signing: the three ELF binaries, a consistent
# SHA256SUMS and a valid install.sh.
set -eu

DIR="${1:?usage: check-release-assets.sh dist/release}"
EXPECTED='SHA256SUMS
frp-manager-linux-amd64
frp-manager-linux-arm64
frp-manager-linux-armv7
install.sh'

FILES=$(find "$DIR" -maxdepth 1 -type f -printf '%f\n' | LC_ALL=C sort)
if [ "$FILES" != "$EXPECTED" ]; then
    echo "Contenu inattendu dans $DIR" >&2
    printf 'Attendu :\n%s\nObtenu :\n%s\n' "$EXPECTED" "$FILES" >&2
    exit 1
fi

[ -s "$DIR/install.sh" ] || { echo "install.sh vide" >&2; exit 1; }
bash -n "$DIR/install.sh"

for arch in amd64 arm64 armv7; do
    member="frp-manager-linux-$arch"
    grep -Eq "^[0-9a-f]{64}[[:space:]]+\*?$member$" "$DIR/SHA256SUMS" \
        || { echo "Somme absente pour $member" >&2; exit 1; }
done
(cd "$DIR" && sha256sum -c SHA256SUMS >/dev/null)

for arch in amd64 arm64 armv7; do
    file="$DIR/frp-manager-linux-$arch"
    size=$(wc -c < "$file" | tr -d ' ')
    [ "$size" -ge 1048576 ] || { echo "Binaire trop petit : $file ($size octets)" >&2; exit 1; }

    magic=$(od -An -tx1 -N4 "$file" | tr -d ' \n')
    [ "$magic" = "7f454c46" ] || { echo "Pas un binaire ELF : $file" >&2; exit 1; }

    # e_ident[EI_CLASS] (01 = 32 bits, 02 = 64 bits), e_machine (3e00 = x86-64,
    # b700 = AArch64, 2800 = ARM, little-endian).
    class=$(od -An -tx1 -j4 -N1 "$file" | tr -d ' \n')
    machine=$(od -An -tx1 -j18 -N2 "$file" | tr -d ' \n')
    case "$arch:$class:$machine" in
        amd64:02:3e00|arm64:02:b700|armv7:01:2800) ;;
        *)
            echo "Architecture inattendue pour $file (class=$class, machine=$machine)" >&2
            exit 1
            ;;
    esac
done

echo "Assets vérifiés : $DIR"
