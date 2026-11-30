// Profils de serveur frps et pause d'un tunnel : lecture des blocs [[proxies]],
// écriture de enabled, bascule (adresse, port, jeton, ports en pause) et routes.
// frps server profiles and tunnel pause: reading [[proxies]] blocks, writing
// enabled, switching (address, port, token, paused ports) and routes.

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

const profileTestConfig = `serverAddr = "old.example"
serverPort = 7000

[auth]
method = "token"
token = "old-token"

[[proxies]]
name = "web"
type = "http"
localPort = 8080
customDomains = ["a.example.com"]

# Le SSH reste ouvert
[[proxies]]
name = "ssh"
type = "tcp"
localPort = 22
remotePort = 6000
`

func TestProxyStatesAndPaused(t *testing.T) {
	content := profileTestConfig + `
[[proxies]]
name = "db"
type = "tcp"
enabled = false
localPort = 5432
remotePort = 6432

[proxies.plugin]
type = "https2http"
`
	states, inline := proxyStates(content)
	if inline || len(states) != 3 {
		t.Fatalf("inline=%v states=%+v", inline, states)
	}
	if states[0].Name != "web" || states[0].Type != "http" || states[0].HasEnabled {
		t.Fatalf("%+v", states[0])
	}
	if states[2].Name != "db" || !states[2].HasEnabled || states[2].Enabled {
		t.Fatalf("%+v", states[2])
	}
	if got := pausedProxyNames(content); !reflect.DeepEqual(got, []string{"db"}) {
		t.Fatalf("%v", got)
	}

	// La cible ne met en pause que web : db, en pause avant, reprend.
	// The target only pauses web: db, paused before, resumes.
	out, err := applyProxyPaused(content, map[string]bool{"web": true}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "enabled = false") != 1 {
		t.Fatalf("enabled = false attendu une fois :\n%s", out)
	}
	if !strings.Contains(out, "name = \"web\"\ntype = \"http\"\nenabled = false") {
		t.Fatalf("pause de web mal placée :\n%s", out)
	}
	if strings.Contains(out, "name = \"db\"\ntype = \"tcp\"\nenabled") {
		t.Fatalf("db toujours en pause :\n%s", out)
	}
	if got := pausedProxyNames(out); !reflect.DeepEqual(got, []string{"web"}) {
		t.Fatalf("%v", got)
	}
	if !strings.Contains(out, "# Le SSH reste ouvert") || !strings.Contains(out, "[proxies.plugin]") {
		t.Fatalf("commentaire ou sous-table perdu :\n%s", out)
	}
	// L'insertion de enabled ne doit pas écraser la ligne suivante.
	// Inserting enabled must not overwrite the next line.
	if !strings.Contains(out, "localPort = 8080") || !strings.Contains(out, "localPort = 22") {
		t.Fatalf("port local perdu :\n%s", out)
	}

	// Reprise : toutes les clés enabled retirées, sans toucher au reste.
	// Resume: every enabled key removed, without touching the rest.
	out2, err := applyProxyPaused(out, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out2, "enabled =") {
		t.Fatalf("enabled resté :\n%s", out2)
	}
	if !strings.Contains(out2, "[proxies.plugin]\ntype") {
		t.Fatalf("sous-table perdue :\n%s", out2)
	}
}

func TestApplyProxyPausedHTTPAndCRLF(t *testing.T) {
	content := "serverAddr = \"x\"\r\n\r\n[[proxies]]\r\nname = \"site\"\r\ntype = \"https\"\r\nlocalPort = 443\r\n\r\n[[proxies]]\r\nname = \"ssh\"\r\ntype = \"tcp\"\r\nlocalPort = 22\r\n"
	out, err := applyProxyPaused(content, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "name = \"site\"\r\ntype = \"https\"\r\nenabled = false") {
		t.Fatalf("https non mis en pause : %q", out)
	}
	if strings.Contains(out, "name = \"ssh\"\r\ntype = \"tcp\"\r\nenabled") {
		t.Fatalf("tcp mis en pause : %q", out)
	}
	if strings.Contains(strings.ReplaceAll(out, "\r\n", ""), "\n") {
		t.Fatalf("fins de ligne CRLF perdues : %q", out)
	}
	if !strings.Contains(out, "localPort = 443") {
		t.Fatalf("port local perdu : %q", out)
	}
}

func TestApplyProxyPausedTemplateAndInline(t *testing.T) {
	tpl := "{{- range $_, $v := parseNumberRange \"8080-8081\" }}\n[[proxies]]\nname = \"web-{{ $v }}\"\ntype = \"http\"\nlocalPort = {{ $v }}\ncustomDomains = [\"app-{{ $v }}.example.com\"]\n{{- end }}\n"
	out, err := applyProxyPaused(tpl, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "type = \"http\"\nenabled = false") || !strings.Contains(out, "{{- end }}") {
		t.Fatalf("modèle de plage cassé :\n%s", out)
	}
	inline := "serverAddr = \"x\"\nproxies = [ { name = \"b\", type = \"tcp\", localPort = 1 } ]\n"
	if states, isInline := proxyStates(inline); !isInline || len(states) != 0 {
		t.Fatalf("inline=%v states=%+v", isInline, states)
	}
	if _, err := applyProxyPaused(inline, map[string]bool{"b": true}, false); err == nil {
		t.Fatal("forme en ligne acceptée pour une pause")
	}
}

func TestNormalizeServerProfiles(t *testing.T) {
	set := ServerProfiles{Profiles: []ServerProfile{
		{Name: " Hong Kong ", Addr: "[2001:db8::1]", Port: 7000, Token: "a", Paused: []string{"web", "web", "ssh"}},
		{Name: "NC", Addr: "nc.example", Port: 7001, User: "alice"},
	}}
	if err := FR.normalizeServerProfiles(&set); err != nil {
		t.Fatal(err)
	}
	if len(set.Profiles) != 2 || set.Profiles[0].Name != "Hong Kong" || set.Profiles[0].Addr != "2001:db8::1" {
		t.Fatalf("%+v", set.Profiles)
	}
	if !profileIDRe.MatchString(set.Profiles[0].ID) || set.Profiles[0].ID == set.Profiles[1].ID {
		t.Fatalf("identifiants : %+v", set.Profiles)
	}
	if !reflect.DeepEqual(set.Profiles[0].Paused, []string{"ssh", "web"}) {
		t.Fatalf("%v", set.Profiles[0].Paused)
	}

	for name, bad := range map[string]ServerProfiles{
		"nom vide":      {Profiles: []ServerProfile{{Name: "", Addr: "a", Port: 1}}},
		"nom en double": {Profiles: []ServerProfile{{Name: "A", Addr: "a", Port: 1}, {Name: "a", Addr: "b", Port: 2}}},
		"port zéro":     {Profiles: []ServerProfile{{Name: "A", Addr: "a", Port: 0}}},
		"adresse":       {Profiles: []ServerProfile{{Name: "A", Addr: "http://a", Port: 1}}},
		"adresse vide":  {Profiles: []ServerProfile{{Name: "A", Addr: "", Port: 1}}},
		"jeton":         {Profiles: []ServerProfile{{Name: "A", Addr: "a", Port: 1, Token: "a\nb"}}},
		"identifiant":   {Profiles: []ServerProfile{{Name: "A", Addr: "a", Port: 1, ID: "PAS-UN-ID"}}},
	} {
		if err := FR.normalizeServerProfiles(&bad); err == nil {
			t.Errorf("%s accepté : %+v", name, bad.Profiles)
		}
	}
	// Le profil actif inconnu est retiré, les nouveaux identifiants restent uniques.
	// An unknown active profile is cleared, new identifiers stay unique.
	set = ServerProfiles{Active: "inconnu", Profiles: []ServerProfile{{Name: "A", Addr: "a", Port: 1}}}
	if err := FR.normalizeServerProfiles(&set); err != nil || set.Active != "" {
		t.Fatalf("%v %+v", err, set)
	}
}

func TestApplyServerProfile(t *testing.T) {
	target := ServerProfile{Addr: "new.example", Port: 7001, Token: "new-token", User: "alice", NoHTTP: true, Paused: []string{"ssh"}}
	out, paused, err := applyServerProfile(profileTestConfig, target)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`serverAddr = "new.example"`, `serverPort = 7001`, `token = "new-token"`, `user = "alice"`,
		"name = \"web\"\ntype = \"http\"\nenabled = false",
		"name = \"ssh\"\ntype = \"tcp\"\nenabled = false",
		"localPort = 8080", "localPort = 22",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("« %s » absent de :\n%s", want, out)
		}
	}
	if !reflect.DeepEqual(paused, []string{"ssh", "web"}) {
		t.Fatalf("%v", paused)
	}
	// Le reste de la config est intact.
	// The rest of the config is unchanged.
	if !strings.Contains(out, "# Le SSH reste ouvert") || !strings.Contains(out, "customDomains") {
		t.Fatalf("config abîmée :\n%s", out)
	}
}

func TestServerProfileRoutes(t *testing.T) {
	e := setup(t)
	dir := filepath.Join(e.dir, "frp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "frpc.toml")
	if err := os.WriteFile(conf, []byte(profileTestConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	configSearchPaths = []string{dir}
	insts := e.fakeInstances()
	insts["frpc"].Config = conf

	e.setPassword(testPassword, "admin", false)
	c := e.client()
	expectCode(t, c.login("admin", testPassword), http.StatusOK)

	expectCode(t, c.get("/api/instance/frpc/profiles"), http.StatusOK)

	// Deux serveurs, identifiants créés par le panel.
	// Two servers, identifiers created by the panel.
	r := c.put("/api/instance/frpc/profiles", J{
		"profiles": []any{
			J{"name": "Ancien", "addr": "old.example", "port": 7000, "token": "old-token"},
			J{"name": "Nouveau", "addr": "new.example", "port": 7001, "token": "new-token", "user": "alice", "no_http": true},
		},
	})
	expectCode(t, r, http.StatusOK)
	saved := r.json()
	profiles, _ := saved["profiles"].([]any)
	if len(profiles) != 2 {
		t.Fatalf("%v", saved)
	}
	newID := profiles[1].(map[string]any)["id"].(string)
	oldID := profiles[0].(map[string]any)["id"].(string)
	// Le profil qui correspond à la config courante est actif dès l'enregistrement.
	// The profile matching the current config is active as soon as it is saved.
	if saved["active"] != oldID {
		t.Fatalf("profil actif = %v, attendu %s", saved["active"], oldID)
	}

	r = c.post("/api/instance/frpc/profiles/switch", J{"id": newID})
	expectCode(t, r, http.StatusOK)
	res := r.json()
	if res["ok"] != true || res["changed"] != true {
		t.Fatalf("%v", res)
	}
	b, _ := os.ReadFile(conf)
	text := string(b)
	for _, want := range []string{`serverAddr = "new.example"`, `serverPort = 7001`, `token = "new-token"`, `user = "alice"`,
		"name = \"web\"\ntype = \"http\"\nenabled = false", "localPort = 8080"} {
		if !strings.Contains(text, want) {
			t.Fatalf("« %s » absent de :\n%s", want, text)
		}
	}
	if strings.Contains(text, "name = \"ssh\"\ntype = \"tcp\"\nenabled") {
		t.Fatalf("ssh mis en pause sans demande :\n%s", text)
	}

	// Retour : les pauses de « Nouveau » sont mémorisées, celles d'« Ancien »
	// reprennent leur état d'avant.
	// Back: "Nouveau"'s pauses are remembered, "Ancien"'s return to their state.
	r = c.post("/api/instance/frpc/profiles/switch", J{"id": oldID})
	expectCode(t, r, http.StatusOK)
	b, _ = os.ReadFile(conf)
	text = string(b)
	if !strings.Contains(text, `serverAddr = "old.example"`) || strings.Contains(text, "enabled =") {
		t.Fatalf("retour incomplet :\n%s", text)
	}
	r = c.get("/api/instance/frpc/profiles")
	expectCode(t, r, http.StatusOK)
	got := r.json()
	list, _ := got["profiles"].([]any)
	byName := map[string]map[string]any{}
	for _, v := range list {
		p := v.(map[string]any)
		byName[p["name"].(string)] = p
	}
	if paused, _ := byName["Nouveau"]["paused"].([]any); len(paused) != 1 || paused[0] != "web" {
		t.Fatalf("pause de Nouveau : %v", byName["Nouveau"])
	}
	if paused, _ := byName["Ancien"]["paused"].([]any); len(paused) != 0 {
		t.Fatalf("pause d'Ancien : %v", byName["Ancien"])
	}
}

// La bascule redémarre frpc quand l'instance tourne : le test vérifie l'ordre
// écriture puis redémarrage, et le message renvoyé.
// A switch restarts frpc when the instance is running: the test checks the
// write-then-restart order and the returned message.
func TestServerProfileSwitchRestartsFrpc(t *testing.T) {
	e := setup(t)
	dir := filepath.Join(e.dir, "frp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "frpc.toml")
	if err := os.WriteFile(conf, []byte(profileTestConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	configSearchPaths = []string{dir}
	insts := e.fakeInstances()
	insts["frpc"].Config = conf

	// frpc tourne : la bascule doit passer par systemctl restart.
	// frpc is running: the switch must go through systemctl restart.
	readStatusesFn = func(found map[string]J) map[string]J {
		out := map[string]J{}
		for iid := range found {
			out[iid] = J{"active": "active", "enabled": true, "running": true}
		}
		return out
	}
	invalidateCache(true)
	var mu sync.Mutex
	var calls []string
	execCmd = func(args []string, _ time.Duration, _ *string) (bool, string, string) {
		mu.Lock()
		calls = append(calls, strings.Join(args, " "))
		mu.Unlock()
		return true, "", ""
	}

	e.setPassword(testPassword, "admin", false)
	c := e.client()
	expectCode(t, c.login("admin", testPassword), http.StatusOK)
	r := c.put("/api/instance/frpc/profiles", J{
		"profiles": []any{
			J{"name": "Ancien", "addr": "old.example", "port": 7000, "token": "old-token"},
			J{"name": "Nouveau", "addr": "new.example", "port": 7001, "token": "new-token"},
		},
	})
	expectCode(t, r, http.StatusOK)
	profiles := r.json()["profiles"].([]any)
	newID := profiles[1].(map[string]any)["id"].(string)

	r = c.post("/api/instance/frpc/profiles/switch", J{"id": newID})
	expectCode(t, r, http.StatusOK)
	res := r.json()
	if res["changed"] != true || res["restarted"] != true {
		t.Fatalf("bascule : %v", res)
	}
	if msg := str(res, "msg", ""); strings.Contains(msg, "did not restart") || strings.Contains(msg, "n'a pas redémarré") {
		t.Fatalf("message de redémarrage : %q", msg)
	}
	mu.Lock()
	got := append([]string(nil), calls...)
	mu.Unlock()
	if !reflect.DeepEqual(got, []string{"systemctl restart frpc"}) {
		t.Fatalf("commandes : %v", got)
	}
	b, _ := os.ReadFile(conf)
	if !strings.Contains(string(b), `serverAddr = "new.example"`) {
		t.Fatalf("config non écrite :\n%s", b)
	}
}

func TestServerProfileRoutesRefuseBadInput(t *testing.T) {
	e := setup(t)
	dir := filepath.Join(e.dir, "frp")
	os.MkdirAll(dir, 0o755)
	conf := filepath.Join(dir, "frpc.toml")
	os.WriteFile(conf, []byte(profileTestConfig), 0o644)
	configSearchPaths = []string{dir}
	insts := e.fakeInstances()
	insts["frpc"].Config = conf
	e.setPassword(testPassword, "admin", false)
	c := e.client()
	expectCode(t, c.login("admin", testPassword), http.StatusOK)

	// Liste invalide : rien n'est enregistré.
	// Invalid list: nothing is saved.
	expectCode(t, c.put("/api/instance/frpc/profiles", J{"profiles": []any{
		J{"name": "A", "addr": "a", "port": 0},
	}}), http.StatusBadRequest)
	// Serveur inconnu à la bascule.
	// Unknown server on switch.
	expectCode(t, c.post("/api/instance/frpc/profiles/switch", J{"id": "deadbeef"}), http.StatusNotFound)
	// Adresse de la config OIDC : la bascule est refusée, la config ne bouge pas.
	// OIDC config address: the switch is refused, the config does not move.
	os.WriteFile(conf, []byte(strings.Replace(profileTestConfig, `method = "token"`, `method = "oidc"`, 1)), 0o644)
	r := c.put("/api/instance/frpc/profiles", J{"profiles": []any{
		J{"name": "Nouveau", "addr": "new.example", "port": 7001, "token": "new-token"},
	}})
	expectCode(t, r, http.StatusOK)
	id := r.json()["profiles"].([]any)[0].(map[string]any)["id"].(string)
	expectCode(t, c.post("/api/instance/frpc/profiles/switch", J{"id": id}), http.StatusBadRequest)
	b, _ := os.ReadFile(conf)
	if !strings.Contains(string(b), `serverAddr = "old.example"`) {
		t.Fatalf("config modifiée :\n%s", b)
	}
}
