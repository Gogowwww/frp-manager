package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProxiesOnlyChange(t *testing.T) {
	base := "serverAddr = \"frp.example.org\"\nserverPort = 7000\n\n[[proxies]]\nname = \"web\"\nlocalPort = 8080\n"
	// Un tunnel renommé : frpc relit les proxies, rien d'autre n'a bougé.
	// A renamed tunnel: frpc rereads proxies, nothing else changed.
	if !proxiesOnlyChange(base, strings.Replace(base, `"web"`, `"site"`, 1)) {
		t.Fatal("changement de proxy non reconnu")
	}
	// Une valeur de connexion changée : frpc ne la relit pas à chaud.
	// A connection value changed: frpc does not reread it live.
	if proxiesOnlyChange(base, strings.Replace(base, "7000", "7001", 1)) {
		t.Fatal("changement de serverPort pris pour un changement de proxy")
	}
	// Commentaires et ordre des lignes : rien à recharger, mais comparables.
	// Comments and line order: nothing to reload, but comparable.
	if !proxiesOnlyChange(base, "# note\n"+base) {
		t.Fatal("commentaire pris pour un changement")
	}
}

func TestFrpcReload(t *testing.T) {
	var calls int
	var gotAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// frpc rejette POST (405) : le rechargement se demande en GET.
		// frpc rejects POST (405): the reload is asked for with GET.
		if r.Method != http.MethodGet || r.URL.Path != "/api/reload" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		user, pass, ok := r.BasicAuth()
		gotAuth = ok && user == "frp-manager" && pass == "secret"
		if !gotAuth {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		calls++
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	content := fmt.Sprintf("serverAddr = \"frp.example.org\"\n\nwebServer.addr = \"127.0.0.1\"\nwebServer.port = %s\n"+
		"webServer.user = \"frp-manager\"\nwebServer.password = \"secret\"\n", port)

	ok, msg := frpcReload(content)
	if !ok || msg != "" || calls != 1 {
		t.Fatalf("rechargement : ok=%v msg=%q appels=%d", ok, msg, calls)
	}
	if !gotAuth {
		t.Fatal("identifiants de [webServer] non envoyés")
	}

	// Sans [webServer].port : pas d'API à joindre, rien n'est tenté.
	// Without [webServer].port: no API to reach, nothing is attempted.
	ok, msg = frpcReload("serverAddr = \"frp.example.org\"\n")
	if ok || msg != "" {
		t.Fatalf("sans webServer : ok=%v msg=%q", ok, msg)
	}

	// Mauvais mot de passe : l'échec est remonté, pas avalé.
	// Wrong password: the failure is reported, not swallowed.
	ok, msg = frpcReload(strings.Replace(content, `"secret"`, `"faux"`, 1))
	if ok || msg == "" {
		t.Fatalf("mot de passe refusé : ok=%v msg=%q", ok, msg)
	}
}

// allRunning : toutes les instances découvertes tournent.
// allRunning: every discovered instance is running.
func allRunning(found map[string]J) map[string]J {
	out := map[string]J{}
	for iid := range found {
		out[iid] = J{"active": "active", "enabled": true, "running": true}
	}
	return out
}

// discoveryRunning : instances factices (setup déjà appelé) qui tournent.
// discoveryRunning: fake instances (setup already called) that are running.
func discoveryRunning(t *testing.T, insts map[string]*Instance) {
	t.Helper()
	setDiscovery(insts)
	readStatusesFn = allRunning
	invalidateCache(true)
}

// frps ne relit pas sa configuration à chaud : l'appliquer le redémarre, sans
// que l'utilisateur ait à le demander.
// frps does not reread its configuration live: applying it restarts it, without
// the user having to ask.
func TestApplyConfigFrpsRestarts(t *testing.T) {
	setup(t)
	var calls []string
	execCmd = func(args []string, _ time.Duration, _ *string) (bool, string, string) {
		calls = append(calls, strings.Join(args, " "))
		return true, "", ""
	}
	inst := &Instance{ID: "frps", Type: "frps", Source: "systemd", Service: "frps", Config: "/etc/frp/frps.toml"}
	discoveryRunning(t, map[string]*Instance{"frps": inst})

	applied, restarted, note := FR.applyConfig(inst, "bindPort = 7000\n", "bindPort = 7001\n")
	if !applied || !restarted || note == "" {
		t.Fatalf("appliqué=%v redémarré=%v note=%q", applied, restarted, note)
	}
	if len(calls) != 1 || calls[0] != "systemctl restart frps" {
		t.Fatalf("commandes : %v", calls)
	}
}

// Proxies seuls : frpc relit à chaud, aucun redémarrage.
// Proxies only: frpc rereads live, no restart.
func TestApplyConfigFrpcReloadsProxies(t *testing.T) {
	setup(t)
	var reloads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/reload" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		reloads++
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	before := fmt.Sprintf("serverAddr = \"frp.example.org\"\nwebServer.addr = \"127.0.0.1\"\nwebServer.port = %s\n", port)
	after := before + "\n[[proxies]]\nname = \"web\"\ntype = \"tcp\"\nlocalPort = 8080\nremotePort = 18080\n"
	conf := filepath.Join(t.TempDir(), "frpc.toml")
	if err := os.WriteFile(conf, []byte(after), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls []string
	execCmd = func(args []string, _ time.Duration, _ *string) (bool, string, string) {
		calls = append(calls, strings.Join(args, " "))
		return true, "", ""
	}
	inst := &Instance{ID: "frpc", Type: "frpc", Source: "systemd", Service: "frpc", Config: conf}
	discoveryRunning(t, map[string]*Instance{"frpc": inst})

	applied, restarted, note := FR.applyConfig(inst, before, after)
	if !applied || restarted || note != "" || reloads != 1 {
		t.Fatalf("appliqué=%v redémarré=%v note=%q rechargements=%d", applied, restarted, note, reloads)
	}
	if len(calls) != 0 {
		t.Fatalf("redémarrage inutile : %v", calls)
	}
}

// Réglages de connexion : frpc ne les relit pas à chaud, redémarrage automatique.
// Connection settings: frpc does not reread them live, automatic restart.
func TestApplyConfigFrpcRestartsForConnection(t *testing.T) {
	setup(t)
	var calls []string
	execCmd = func(args []string, _ time.Duration, _ *string) (bool, string, string) {
		calls = append(calls, strings.Join(args, " "))
		return true, "", ""
	}
	conf := filepath.Join(t.TempDir(), "frpc.toml")
	if err := os.WriteFile(conf, []byte("serverAddr = \"a\"\nserverPort = 7001\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	inst := &Instance{ID: "frpc", Type: "frpc", Source: "systemd", Service: "frpc", Config: conf}
	discoveryRunning(t, map[string]*Instance{"frpc": inst})

	applied, restarted, note := FR.applyConfig(inst, "serverAddr = \"a\"\nserverPort = 7000\n", "serverAddr = \"a\"\nserverPort = 7001\n")
	if !applied || !restarted || note == "" {
		t.Fatalf("appliqué=%v redémarré=%v note=%q", applied, restarted, note)
	}
	if len(calls) != 1 || calls[0] != "systemctl restart frpc" {
		t.Fatalf("commandes : %v", calls)
	}
}

func TestApplyConfigStoppedDoesNothing(t *testing.T) {
	setup(t)
	var calls []string
	execCmd = func(args []string, _ time.Duration, _ *string) (bool, string, string) {
		calls = append(calls, strings.Join(args, " "))
		return true, "", ""
	}
	inst := &Instance{ID: "frps", Type: "frps", Source: "systemd", Service: "frps", Config: "/etc/frp/frps.toml"}
	setDiscovery(map[string]*Instance{"frps": inst})
	invalidateCache(true)

	applied, restarted, note := FR.applyConfig(inst, "bindPort = 7000\n", "bindPort = 7001\n")
	if applied || restarted || note != "" || len(calls) != 0 {
		t.Fatalf("appliqué=%v redémarré=%v note=%q commandes=%v", applied, restarted, note, calls)
	}
}

// « Recharger » passe par le panel pour toutes les instances : frps redémarre
// au lieu d'appeler un systemctl reload qui n'existe pas.
// "Reload" goes through the panel for every instance: frps restarts instead of
// calling a systemctl reload that does not exist.
func TestReloadRouteRestartsFrps(t *testing.T) {
	e := setup(t)
	var calls []string
	execCmd = func(args []string, _ time.Duration, _ *string) (bool, string, string) {
		calls = append(calls, strings.Join(args, " "))
		return true, "", ""
	}
	inst := &Instance{ID: "frps", Type: "frps", Source: "systemd", Service: "frps", Config: "/etc/frp/frps.toml"}
	discoveryRunning(t, map[string]*Instance{"frps": inst})

	r := e.owner().post("/api/service/frps/reload", nil)
	expectCode(t, r, 200)
	if r.json()["restarted"] != true {
		t.Fatalf("réponse : %s", r.text())
	}
	if len(calls) != 1 || calls[0] != "systemctl restart frps" {
		t.Fatalf("commandes : %v", calls)
	}
}

// La route d'enregistrement applique d'elle-même : rechargement à chaud de frpc
// quand c'est possible, redémarrage automatique sinon (frps).
// The save route applies by itself: frpc hot reload when possible, an automatic
// restart otherwise (frps).
func TestConfigSaveRouteApplies(t *testing.T) {
	e := setup(t)
	dir := filepath.Join(e.dir, "frp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	configSearchPaths = []string{dir}

	var calls []string
	execCmd = func(args []string, _ time.Duration, _ *string) (bool, string, string) {
		calls = append(calls, strings.Join(args, " "))
		return true, "", ""
	}

	// frps : aucune relecture à chaud, la route le redémarre.
	frpsConf := filepath.Join(dir, "frps.toml")
	if err := os.WriteFile(frpsConf, []byte("bindPort = 7000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	frps := &Instance{ID: "frps", Type: "frps", Source: "systemd", Service: "frps", Config: frpsConf}
	discoveryRunning(t, map[string]*Instance{"frps": frps})
	c := e.owner()

	r := c.post("/api/config/frps", J{"content": "bindPort = 7001\n"})
	expectCode(t, r, 200)
	res := r.json()
	if res["ok"] != true || res["applied"] != true || res["restarted"] != true || res["note"] == "" {
		t.Fatalf("frps : %v", res)
	}
	if len(calls) != 1 || calls[0] != "systemctl restart frps" {
		t.Fatalf("commandes frps : %v", calls)
	}

	// frpc : un changement de proxies seuls passe par l'API d'administration.
	var reloads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/reload" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		reloads++
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	before := fmt.Sprintf("serverAddr = \"frp.example.org\"\nwebServer.addr = \"127.0.0.1\"\nwebServer.port = %s\n", port)
	after := before + "\n[[proxies]]\nname = \"web\"\ntype = \"tcp\"\nlocalPort = 8080\nremotePort = 18080\n"
	frpcConf := filepath.Join(dir, "frpc.toml")
	if err := os.WriteFile(frpcConf, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	frpc := &Instance{ID: "frpc", Type: "frpc", Source: "systemd", Service: "frpc", Config: frpcConf}
	discoveryRunning(t, map[string]*Instance{"frpc": frpc})
	calls = nil

	r = c.post("/api/config/frpc", J{"content": after})
	expectCode(t, r, 200)
	res = r.json()
	if res["ok"] != true || res["applied"] != true || res["restarted"] != false || res["note"] != "" {
		t.Fatalf("frpc : %v", res)
	}
	if reloads != 1 {
		t.Fatalf("rechargements à chaud : %d", reloads)
	}
	if len(calls) != 0 {
		t.Fatalf("redémarrage inutile : %v", calls)
	}
	if b, err := os.ReadFile(frpcConf); err != nil || !strings.Contains(string(b), "remotePort = 18080") {
		t.Fatalf("config non écrite : %v\n%s", err, b)
	}
}
