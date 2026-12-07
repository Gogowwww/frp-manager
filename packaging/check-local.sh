#!/bin/sh
# Vérifications locales avant commit, les mêmes que la CI (ci.yml et l'étape
# de test du Dockerfile).
# Local checks before committing, the same as CI (ci.yml and the Dockerfile's
# test stage).
#
#   sh packaging/check-local.sh
#
# Prérequis : Go 1.26 ou plus avec les dépendances du module (go mod
# download), Node.js pour le test de l'interface. govulncheck est lancé par
# « go run » : rien à installer.
# Requirements: Go 1.26 or later with the module's dependencies (go mod
# download), Node.js for the interface test. govulncheck runs through
# "go run": nothing to install.
#
# Sous Windows, certains tests de droits POSIX sont ignorés (modes 0600) : ils
# ne s'exécutent vraiment que dans la CI, sous Linux.
# On Windows, some POSIX permission tests are skipped (0600 modes): they only
# really run in CI, on Linux.

set -eu

cd "$(dirname "$0")/.."

step() { printf '\n==> %s\n' "$1"; }
ok() { printf '    OK\n'; }
skip() { printf '    ignoré : %s\n' "$1"; }
fail() {
	printf '    ÉCHEC : %s\n' "$1" >&2
	exit 1
}

# Fichiers suivis par git, plus tools/ quand le clone local du dépôt privé est
# là : « gofmt -l . » lirait aussi les clones ignorés (.claude/, .freebuff/).
# Git-tracked files, plus tools/ when the private repository is cloned locally:
# "gofmt -l ." would also read ignored clones (.claude/, .freebuff/).
step "gofmt (aucun fichier mal formaté)"
files=$(git ls-files --cached --others --exclude-standard '*.go')
if [ -d tools ]; then
	files="$files
$(find tools -name '*.go')"
fi
unformatted=$(printf '%s\n' "$files" | while IFS= read -r f; do
	if [ -n "$f" ]; then gofmt -l "$f"; fi
done)
if [ -n "$unformatted" ]; then
	printf '%s\n' "$unformatted"
	fail "fichiers non formatés, lancer gofmt -w"
fi
ok

step "go vet ./..."
go vet ./...
ok

step "go test ./panel/..."
go test -count=1 ./panel/...
ok

# Les outils vivent dans le dépôt privé du site : la CI les rapporte dans
# tools/ quand le secret est disponible, le clone local est ignoré par git.
# The tools live in the site's private repository: CI brings them into tools/
# when the secret is available, the local clone is ignored by git.
if [ -d tools ]; then
	step "go test ./tools/..."
	go test -count=1 ./tools/...
	ok
else
	step "go test ./tools/..."
	skip "tools/ absent (dépôt privé du site)"
fi

# Le navigateur exécute toml.js tel quel : ce test vient de l'image de test.
# The browser runs toml.js as is: this test comes from the test image.
step "test de l'interface (panel/toml.test.mjs)"
if command -v node >/dev/null 2>&1; then
	node panel/toml.test.mjs
	ok
else
	skip "node introuvable, la CI exécutera ce test"
fi

step "govulncheck (même version que ci.yml)"
if ! go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...; then
	fail "failles atteignables trouvées ou analyse impossible"
fi
ok

step "syntaxe des scripts shell"
bash -n panel/install.sh
for f in \
	packaging/check-linux.sh \
	packaging/check-release-assets.sh \
	packaging/deb/postinst \
	packaging/deb/prerm \
	packaging/deb/postrm \
	packaging/deb/build-deb.sh \
	packaging/deb/publish-pages.sh; do
	sh -n "$f"
done
ok

printf '\nTous les contrôles sont passés.\n'
