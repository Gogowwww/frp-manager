// Déplacement d'un tunnel entre instances frpc : lecture des blocs, plan,
// écriture, conflits, permissions et redémarrages.
// Moving a tunnel between frpc instances: block reading, plan, write, conflicts,
// permissions and restarts.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const moveSourceConfig = `serverAddr = "a.example"
serverPort = 7000

[[proxies]]
name = "web"
type = "tcp"
localIP = "127.0.0.1"
localPort = 8080
remotePort = 18080

[[proxies]]
name = "db"
type = "tcp"
localIP = "127.0.0.1"
localPort = 5432
remotePort = 15432
enabled = false
`

const moveTargetConfig = `serverAddr = "b.example"
serverPort = 7000
`

// moveEnv : deux frpc systemd avec leurs configs, dans le dossier de test.
// moveEnv: two systemd frpc instances with their configs, in the test folder.
func moveEnv(t *testing.T) (*testEnv, string, string) {
	t.Helper()
	e := setup(t)
	dir := filepath.Join(e.dir, "frp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "frpc.toml")
	dst := filepath.Join(dir, "frpc-b.toml")
	if err := os.WriteFile(src, []byte(moveSourceConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte(moveTargetConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	configSearchPaths = []string{dir}
	setDiscovery(map[string]*Instance{
		"frpc":   {ID: "frpc", Type: "frpc", Source: "systemd", Service: "frpc", Config: src},
		"frpc-b": {ID: "frpc-b", Type: "frpc", Source: "systemd", Service: "frpc-b", Config: dst},
	})
	return e, src, dst
}

func TestCleanDomains(t *testing.T) {
	cases := map[string]string{
		`["site.example"]`:                     "site.example",
		`["site.example", "www.site.example"]`: "site.example, www.site.example",
		`"site.example"`:                       "site.example",
		`[]`:                                   "",
		`["a.example", ""]`:                    "a.example",
	}
	for in, want := range cases {
		if got := cleanDomains(in); got != want {
			t.Errorf("cleanDomains(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProxyBlocksExtractAndAppend(t *testing.T) {
	content := moveSourceConfig + `
[[proxies]]
name = "ssh"
type = "tcp"
localIP = "127.0.0.1"
localPort = 22
remotePort = 2222
[proxies.transport]
proxyProtocolVersion = "v2"

[[visitors]]
name = "visitor"
type = "stcp"
serverName = "ssh"
`
	blocks, inline := proxyBlocks(content)
	if inline {
		t.Fatal("forme en ligne signalée à tort")
	}
	if len(blocks) != 3 {
		t.Fatalf("%d blocs", len(blocks))
	}
	if blocks[0].Name != "web" || blocks[1].Name != "db" || blocks[2].Name != "ssh" {
		t.Fatalf("noms : %v %v %v", blocks[0].Name, blocks[1].Name, blocks[2].Name)
	}
	if blocks[1].Enabled {
		t.Fatal("db devrait être en pause")
	}
	if !strings.Contains(blocks[2].Text, "[proxies.transport]") {
		t.Fatalf("sous-table perdue :\n%s", blocks[2].Text)
	}

	removed := removeProxyBlocks(content, []proxyBlock{blocks[0]})
	if strings.Contains(removed, `name = "web"`) || !strings.Contains(removed, `name = "db"`) {
		t.Fatalf("mauvais retrait :\n%s", removed)
	}
	appended := appendProxyBlocks("serverAddr = \"b\"\n", []proxyBlock{blocks[0]})
	conf, err := parseFrpConfig(appended)
	if err != nil {
		t.Fatalf("TOML invalide : %v\n%s", err, appended)
	}
	if len(listv(conf, "proxies")) != 1 {
		t.Fatalf("bloc non ajouté :\n%s", appended)
	}
	if _, inline := proxyBlocks(`proxies = [{ name = "web" }]`); !inline {
		t.Fatal("forme en ligne non signalée")
	}
}

func TestProxyMoveRoute(t *testing.T) {
	e, src, dst := moveEnv(t)
	beforeSrc, _ := os.ReadFile(src)
	beforeDst, _ := os.ReadFile(dst)
	c := e.owner()

	r := c.post("/api/instance/frpc/proxies/move", J{
		"to": "frpc-b", "names": []any{"db"}, "dry_run": true,
	})
	expectCode(t, r, 200)
	plan := r.json()
	if plan["dry_run"] != true || plan["same_server"] != false {
		t.Fatalf("plan : %v", plan)
	}
	server := plan["server"].(map[string]any)
	if server["addr"] != "b.example" {
		t.Fatalf("serveur cible : %v", server)
	}
	blocks := plan["blocks"].([]any)
	if len(blocks) != 1 || blocks[0].(map[string]any)["paused"] != true {
		t.Fatalf("blocs du plan : %v", blocks)
	}
	if now, _ := os.ReadFile(src); string(now) != string(beforeSrc) {
		t.Fatal("le plan a modifié la source")
	}
	if now, _ := os.ReadFile(dst); string(now) != string(beforeDst) {
		t.Fatal("le plan a modifié la cible")
	}

	r = c.post("/api/instance/frpc/proxies/move", J{
		"to": "frpc-b", "names": []any{"db"},
	})
	expectCode(t, r, 200)
	res := r.json()
	if res["ok"] != true || res["source_restarted"] != false || res["target_restarted"] != false {
		t.Fatalf("résultat : %v", res)
	}
	srcText := string(must(os.ReadFile(src)))
	if strings.Contains(srcText, `name = "db"`) {
		t.Fatalf("db toujours dans la source :\n%s", srcText)
	}
	dstText := string(must(os.ReadFile(dst)))
	if !strings.Contains(dstText, `name = "db"`) || !strings.Contains(dstText, "enabled = false") {
		t.Fatalf("db absent ou repris dans la cible :\n%s", dstText)
	}
}

func TestProxyMoveRefuses(t *testing.T) {
	e, src, dst := moveEnv(t)
	c := e.owner()

	expectCode(t, c.post("/api/instance/frpc/proxies/move", J{
		"to": "frpc", "names": []any{"web"},
	}), 400)

	// Nom déjà présent dans la cible.
	// Name already present in the target.
	os.WriteFile(dst, []byte(moveTargetConfig+`
[[proxies]]
name = "web"
type = "tcp"
localIP = "127.0.0.1"
localPort = 1
remotePort = 1
`), 0o644)
	expectCode(t, c.post("/api/instance/frpc/proxies/move", J{
		"to": "frpc-b", "names": []any{"web"},
	}), 400)

	// Forme en ligne : le panel refuse de la réécrire.
	// Inline form: the panel refuses to rewrite it.
	os.WriteFile(src, []byte(`serverAddr = "a.example"
proxies = [{ name = "web", type = "tcp", localIP = "127.0.0.1", localPort = 1, remotePort = 2 }]
`), 0o644)
	expectCode(t, c.post("/api/instance/frpc/proxies/move", J{
		"to": "frpc-b", "names": []any{"web"},
	}), 400)
}

func TestProxyMoveRestartsBoth(t *testing.T) {
	e, _, _ := moveEnv(t)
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

	c := e.owner()
	r := c.post("/api/instance/frpc/proxies/move", J{
		"to": "frpc-b", "names": []any{"web"},
	})
	expectCode(t, r, 200)
	res := r.json()
	if res["source_restarted"] != true || res["target_restarted"] != true {
		t.Fatalf("redémarrages : %v", res)
	}
	mu.Lock()
	got := append([]string(nil), calls...)
	mu.Unlock()
	want := []string{"systemctl restart frpc", "systemctl restart frpc-b"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("commandes : %v", got)
	}
}

func TestProxyMoveTargetPermission(t *testing.T) {
	e, _, _ := moveEnv(t)
	o := e.owner()
	createUser(o, J{
		"username": "limited", "role": "custom",
		"permissions": []any{"config.write", "instances.control"},
		"instances":   []any{"frpc"},
	})
	c := e.loginAs("limited", otherPassword)
	expectCode(t, c.post("/api/instance/frpc/proxies/move", J{
		"to": "frpc-b", "names": []any{"web"}, "dry_run": true,
	}), 403)
}
