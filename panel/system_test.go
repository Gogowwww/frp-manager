package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// hostWriteFile applique les droits demandés, sur un fichier neuf comme sur un
// fichier existant plus permissif : une config frp (jeton en clair) reste en
// 0600, une unité systemd en 0644.
// hostWriteFile applies the requested mode, on a new file as on an existing
// more permissive one: an frp config (clear-text token) stays 0600, a systemd
// unit 0644.
func TestHostWriteFileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("droits POSIX")
	}
	saved := dockerEnv
	dockerEnv = false
	t.Cleanup(func() { dockerEnv = saved })

	dir := t.TempDir()
	conf := filepath.Join(dir, "frps.toml")
	if !hostWriteFile(conf, "auth.token = \"x\"\n", 0o600) {
		t.Fatal("écriture de la config refusée")
	}
	st, err := os.Stat(conf)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("config : droits %o", st.Mode().Perm())
	}

	// Fichier existant plus permissif : resserré.
	if err := os.Chmod(conf, 0o644); err != nil {
		t.Fatal(err)
	}
	if !hostWriteFile(conf, "auth.token = \"y\"\n", 0o600) {
		t.Fatal("réécriture de la config refusée")
	}
	st, err = os.Stat(conf)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("config réécrite : droits %o", st.Mode().Perm())
	}

	unit := filepath.Join(dir, "frpc.service")
	if !hostWriteFile(unit, "[Unit]\n", 0o644) {
		t.Fatal("écriture de l'unité refusée")
	}
	st, err = os.Stat(unit)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("unité : droits %o", st.Mode().Perm())
	}
}
