package main

import (
	"reflect"
	"testing"
)

const (
	logLoginOK = "2026-06-05 08:36:30.522 [I] [client/service.go:328] [abc] login to server success, get run id [abc]"
	logLoginKO = "2026-06-05 09:39:39.426 [W] [client/service.go:319] [abc] connect to server error: i/o deadline reached"
)

func TestTunnelStateFromLog(t *testing.T) {
	cases := []struct {
		name, log, state, detail string
	}{
		{"journal vide", "", tunnelUnknown, ""},
		{"tentative seule", "2026-06-05 09:39:29.270 [I] [client/service.go:308] [abc] try to connect to server...", tunnelUnknown, ""},
		{"connecté", logLoginOK, tunnelUp, ""},
		{"déconnecté", logLoginOK + "\n" + logLoginKO, tunnelDown, "connect to server error: i/o deadline reached"},
		{"reconnecté", logLoginKO + "\n" + logLoginOK, tunnelUp, ""},
		{"ancienne forme", "2025-01-01 10:00:00.000 [W] [client/service.go:142] login to server failed: token in login doesn't match token from configuration",
			tunnelDown, "login to server failed: token in login doesn't match token from configuration"},
		{"forme fatale", "login to the server failed: connection write timeout. With loginFailExit enabled, no additional retries will be attempted",
			tunnelDown, "login to the server failed: connection write timeout. With loginFailExit enabled, no additional retries will be attempted"},
		{"couleurs", "\x1b[1;34m" + logLoginKO + "\x1b[0m", tunnelDown, "connect to server error: i/o deadline reached"},
	}
	for _, c := range cases {
		got := tunnelStateFromLog(c.log)
		if got.State != c.state || got.Detail != c.detail {
			t.Errorf("%s : %q / %q, attendu %q / %q", c.name, got.State, got.Detail, c.state, c.detail)
		}
	}
}

func TestTunnelStateFromProxies(t *testing.T) {
	content := "[[proxies]]\nname = \"web\"\n\n[[proxies]]\nname = \"ssh\"\n"
	if h, ok := tunnelStateFromProxies(map[string]J{"web": {"status": "running"}}, content); !ok || h.State != tunnelUp {
		t.Fatalf("tunnel en marche : %v %v", ok, h)
	}
	h, ok := tunnelStateFromProxies(map[string]J{"web": {"status": "start error", "err": "port already used"}}, content)
	if !ok || h.State != tunnelDown || h.Detail != "port already used" {
		t.Fatalf("tunnel refusé : %v %v", ok, h)
	}
	if h, _ := tunnelStateFromProxies(map[string]J{"web": {"status": "waiting"}}, content); h.State != tunnelDown {
		t.Fatalf("tunnel en attente : %v", h)
	}
	// Un tunnel en pause n'est pas une panne : frpc ne le démarre pas.
	paused := "[[proxies]]\nname = \"web\"\npaused = true\n"
	if h, _ := tunnelStateFromProxies(map[string]J{"web": {"status": "waiting"}}, paused); h.State != tunnelUp {
		t.Fatalf("tunnel en pause : %v", h)
	}
	// API sans tunnel : rien à en dire, le journal décidera.
	if _, ok := tunnelStateFromProxies(map[string]J{}, content); ok {
		t.Fatal("API sans tunnel : réponse attendue absente")
	}
}

func TestProxyErrorsFromLog(t *testing.T) {
	log := logLoginOK + "\n" +
		"2026-06-05 08:36:30.590 [I] [client/control.go:165] [abc] [web] start proxy success\n" +
		"2026-06-05 08:36:31.000 [E] [client/control.go:170] [abc] [ssh] start error: port already used\n" +
		"2026-06-05 08:36:31.100 [I] [client/control.go:165] [abc] [ancien] start error: ancien tunnel retiré\n"
	if got := proxyErrorsFromLog(log, []string{"web", "ssh"}); !reflect.DeepEqual(got, []string{"start error: port already used"}) {
		t.Fatalf("%v", got)
	}
	// Le tunnel retiré de la config n'est plus signalé, et un succès ultérieur
	// efface l'erreur du même tunnel.
	if got := proxyErrorsFromLog(log, []string{"ssh"}); len(got) != 1 {
		t.Fatalf("%v", got)
	}
	recovered := log + "2026-06-05 08:36:41.000 [I] [client/control.go:165] [abc] [ssh] start proxy success\n"
	if got := proxyErrorsFromLog(recovered, []string{"web", "ssh"}); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	// Un tunnel en pause n'est pas attendu en marche.
	if got := expectedProxyNames("[[proxies]]\nname = \"web\"\npaused = true\n\n[[proxies]]\nname = \"ssh\"\n"); !reflect.DeepEqual(got, []string{"ssh"}) {
		t.Fatalf("%v", got)
	}
}

func TestWithTunnelHealthCopies(t *testing.T) {
	tunnelHealthMu.Lock()
	old := tunnelHealthCache
	tunnelHealthCache = map[string]tunnelHealth{"frpc": {State: tunnelDown, Detail: "connect to server error"}}
	tunnelHealthMu.Unlock()
	defer func() {
		tunnelHealthMu.Lock()
		tunnelHealthCache = old
		tunnelHealthMu.Unlock()
	}()

	insts := map[string]J{"frpc": {"type": "frpc"}, "frps": {"type": "frps"}}
	out := withTunnelHealth(insts)
	if _, ok := insts["frpc"]["tunnel"]; ok {
		t.Fatal("la map partagée a été modifiée")
	}
	tunnel := mapv(out["frpc"], "tunnel")
	if tunnel["state"] != tunnelDown || tunnel["detail"] != "connect to server error" {
		t.Fatalf("%v", tunnel)
	}
	if _, ok := out["frps"]["tunnel"]; ok {
		t.Fatal("un frps ne porte pas d'état de tunnel")
	}
}

func TestTunnelEventsNeedTwoReadings(t *testing.T) {
	setup(t)
	cfgUpdate(Cfg{"webhooks": []any{mustNormalize(t, hookWith(J{"events": []any{"*"}}))}})
	drainQueue()
	seen, pending := map[string]string{}, map[string]string{}
	states := func(s string) map[string]tunnelHealth {
		return map[string]tunnelHealth{"frpc": {State: s, Detail: "connect to server error"}}
	}
	for _, s := range []string{tunnelUp, tunnelDown, tunnelDown, tunnelUp, tunnelUp} {
		webhookTunnelEvents(states(s), seen, pending)
	}
	var events []string
	for _, it := range drainQueue() {
		events = append(events, it.event)
	}
	if !reflect.DeepEqual(events, []string{"tunnel.down", "tunnel.up"}) {
		t.Fatalf("%v", events)
	}
}
