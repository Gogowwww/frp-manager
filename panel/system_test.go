package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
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

// Adresse et port du serveur lus dans une config frpc : TOML, INI, YAML, port
// absent (7000), IPv6 avec ou sans crochets, commentaires ignorés.
// Server address and port read from an frpc config: TOML, INI, YAML, missing
// port (7000), IPv6 with or without brackets, comments ignored.
func TestFrpcServerLabel(t *testing.T) {
	cases := []struct {
		text, want string
	}{
		{"serverAddr = \"vps.example.net\"\nserverPort = 7443\n", "vps.example.net:7443"},
		{"serverAddr = \"vps.example.net\"\n", "vps.example.net:7000"},
		{"[common]\nserver_addr = 203.0.113.5\nserver_port = 7001\n", "203.0.113.5:7001"},
		{"serverAddr: \"frp.example.org\"\nserverPort: 7002\n", "frp.example.org:7002"},
		{"serverAddr = \"[2001:db8::1]\"\nserverPort = 7100\n", "[2001:db8::1]:7100"},
		{"serverAddr = \"2001:db8::1\"\n", "[2001:db8::1]:7000"},
		{"serverAddr = \"vps.example.net\"\nserverPort = 7_443\n", "vps.example.net:7443"},
		{"serverPort = 7000\n", ""},
		{"# serverAddr = \"vps.example.net\"\n", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := frpcServerLabel(c.text); got != c.want {
			t.Errorf("frpcServerLabel(%q) = %q, attendu %q", c.text, got, c.want)
		}
	}
}

// La découverte ajoute l'adresse du serveur aux seuls clients frpc qui en ont
// une, lue dans leur config.
// Discovery adds the server address to frpc clients that have one only, read
// from their config.
func TestDiscoverFrpcServer(t *testing.T) {
	setup(t)
	saved := struct {
		standalone                  bool
		conf, embedded, bin, logDir string
		search                      []string
	}{standalone, frpConfDir, frpEmbeddedDir, frpBinDir, frpLogDir, configSearchPaths}
	t.Cleanup(func() {
		standalone, frpConfDir, frpEmbeddedDir, frpBinDir, frpLogDir, configSearchPaths =
			saved.standalone, saved.conf, saved.embedded, saved.bin, saved.logDir, saved.search
	})
	standalone = true
	dir := configSearchPaths[0]
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	frpConfDir, frpLogDir = dir, filepath.Join(dir, "log")
	frpEmbeddedDir, frpBinDir = filepath.Join(dir, "embedded"), filepath.Join(dir, "bin")
	binarySearchPaths = []string{frpBinDir, frpEmbeddedDir}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("frpc-rcforb.toml", "serverAddr = \"frps.example.org\"\nserverPort = 7443\n")
	write("frpc.toml", "serverAddr = \"203.0.113.9\"\n")
	write("frpc-empty.toml", "serverPort = 7000\n")
	write("frps.toml", "bindPort = 7000\n")

	_, cache := discover()
	if got := cache["frpc-rcforb"]["server"]; got != "frps.example.org:7443" {
		t.Fatalf("frpc-rcforb server = %v", got)
	}
	if got := cache["frpc"]["server"]; got != "203.0.113.9:7000" {
		t.Fatalf("frpc server = %v", got)
	}
	if _, ok := cache["frpc-empty"]["server"]; ok || cache["frpc-empty"]["configured"] != false {
		t.Fatalf("frpc-empty = %v", cache["frpc-empty"])
	}
	if _, ok := cache["frps"]["server"]; ok {
		t.Fatalf("frps ne doit pas porter d'adresse serveur : %v", cache["frps"])
	}
}

// Mode Docker : le fichier est créé sous umask 077 (0600 dès le départ), jamais
// par tee avec l'umask 0644 du shell, puis chmod applique les droits demandés.
// Docker mode: the file is created under umask 077 (0600 from the start), never
// by tee with the shell's 0644 umask, then chmod applies the requested mode.
func TestHostWriteFileDocker(t *testing.T) {
	savedDocker, savedExec := dockerEnv, execCmd
	t.Cleanup(func() { dockerEnv, execCmd = savedDocker, savedExec })
	dockerEnv = true

	const path, content = "/etc/frp/frps.toml", "auth.token = \"x\"\n"
	var calls [][]string
	execCmd = func(args []string, _ time.Duration, input *string) (bool, string, string) {
		calls = append(calls, append([]string(nil), args...))
		if len(calls) == 1 && (input == nil || *input != content) {
			t.Fatalf("contenu transmis : %v", input)
		}
		return true, "", ""
	}
	if !hostWriteFile(path, content, 0o600) {
		t.Fatal("écriture Docker refusée")
	}
	if len(calls) != 2 {
		t.Fatalf("commandes : %v", calls)
	}
	write := strings.Join(calls[0], " ")
	if strings.Contains(write, "tee") || !strings.Contains(write, "umask 077") || !strings.HasSuffix(write, " "+path) {
		t.Fatalf("écriture : %s", write)
	}
	if chmod := strings.Join(calls[1], " "); !strings.HasSuffix(chmod, "chmod 600 -- "+path) {
		t.Fatalf("chmod : %s", chmod)
	}
}
