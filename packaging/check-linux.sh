#!/bin/sh
# Vérifications Go sous Linux, depuis Windows : la suite tourne dans WSL, sur
# une copie du dépôt placée dans le système de fichiers Linux. Les tests que
# Windows ignore (droits POSIX 0600/0644, liens symboliques, superviseur
# autonome) y sont réellement exécutés. Sans Docker, c'est la façon de couvrir
# ce que la cible « test » du Dockerfile vérifie.
# Go checks on Linux, from Windows: the suite runs in WSL, on a copy of the
# repository placed in the Linux filesystem. The tests Windows skips (POSIX
# 0600/0644 modes, symlinks, standalone supervisor) really run there. Without
# Docker, this is how to cover what the Dockerfile's "test" target checks.
#
#   sh packaging/check-linux.sh
#
# Prérequis : Windows avec WSL et Go dans WSL (sinon « apt install golang-go »
# ou l'archive officielle). Sur Linux, la suite tourne directement dans le
# dépôt.
# Requirements: Windows with WSL and Go in WSL (otherwise "apt install
# golang-go" or the official archive). On Linux, the suite runs directly in the
# repository.

set -eu

cd "$(dirname "$0")/.."

if [ "$(uname -s)" = Linux ]; then
	echo "==> Linux natif : go vet ./... puis go test -count=1 ./..."
	CGO_ENABLED=0 go vet ./...
	CGO_ENABLED=0 go test -count=1 ./...
	echo "Tests Go Linux : OK"
	exit 0
fi

if ! command -v wsl.exe >/dev/null 2>&1; then
	echo "WSL introuvable : installer WSL, ou lancer la cible « test » du Dockerfile." >&2
	exit 1
fi

# Le tar part dans un fichier de WSL, puis le script WSL arrive par l'entrée
# standard : les guillemets et les $() ne traversent pas la ligne de commande
# Windows, qui les abîme.
# The tar goes to a WSL file, then the WSL script comes through standard input:
# quotes and $() do not go through the Windows command line, which mangles them.
echo "==> copie du dépôt dans WSL"
tar -cf - \
	--exclude=.git \
	--exclude=.agents \
	--exclude=.claude \
	--exclude=.freebuff \
	--exclude=dist \
	--exclude=panel.exe \
	. | wsl.exe -- bash -lc 'cat > /tmp/frp-manager-check.tar'

echo "==> suite Go (Linux)"
wsl.exe -- bash -s <<'WSL'
set -eu
tarfile=/tmp/frp-manager-check.tar
trap 'rm -f "$tarfile"' EXIT
dst="$HOME/.cache/frp-manager/check-linux"
rm -rf "$dst"
mkdir -p "$dst"
tar -C "$dst" -xf "$tarfile"
cd "$dst"
if ! command -v go >/dev/null 2>&1; then
	go_bin=$(find "$HOME/toolchains" -maxdepth 3 -type f -name go -perm -u+x 2>/dev/null | sort -V | tail -n 1)
	if [ -n "$go_bin" ]; then
		PATH="$(dirname "$go_bin"):$PATH"
	fi
fi
command -v go >/dev/null 2>&1 || {
	echo "Go introuvable dans WSL : installer Go 1.26, ou lancer la cible « test » du Dockerfile." >&2
	exit 1
}
export PATH
export CGO_ENABLED=0
go version
go vet ./...
go test -count=1 ./...
echo "Tests Go Linux : OK"
WSL
