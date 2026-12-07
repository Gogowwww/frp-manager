// Santé des tunnels d'un frpc.
//
// « En marche » ne dit que le processus : frpc peut tourner sans être connecté à
// frps (adresse injoignable, jeton refusé), et ses tunnels n'existent alors nulle
// part côté serveur. frpc journalise chaque tentative : le panel relit ses
// dernières lignes pour le dire, et interroge son API d'administration quand elle
// est configurée (état exact de chaque tunnel).
// frpc tunnel health.
//
// "Running" only tells about the process: frpc can run without being connected
// to frps (unreachable address, rejected token), and its tunnels then exist
// nowhere on the server side. frpc logs every attempt: the panel rereads its last
// lines to report it, and queries its admin API when configured (exact state of
// each tunnel).

package main

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// État d'un frpc, du point de vue de ses tunnels.
// A frpc's state, from its tunnels' point of view.
const (
	tunnelUp      = "up"
	tunnelDown    = "down"
	tunnelUnknown = "unknown"
)

type tunnelHealth struct {
	State  string
	Detail string // dernier message d'erreur de frpc
}

var (
	// Intervalle de relevé et taille de la relecture : remplaçables (tests).
	// Polling interval and reread size: replaceable (tests).
	tunnelHealthInterval = 15 * time.Second
	tunnelHealthLines    = 400

	tunnelHealthMu    sync.Mutex
	tunnelHealthCache = map[string]tunnelHealth{}
)

// ansiRe : séquences de couleur des journaux (systemd, sortie du mode autonome).
// ansiRe: color sequences of logs (systemd, standalone output).
var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func tunnelHealthSnapshot() map[string]tunnelHealth {
	tunnelHealthMu.Lock()
	defer tunnelHealthMu.Unlock()
	out := make(map[string]tunnelHealth, len(tunnelHealthCache))
	for iid, h := range tunnelHealthCache {
		out[iid] = h
	}
	return out
}

// withTunnelHealth : copie des instances avec l'état des tunnels connu. La copie
// est nécessaire : les maps viennent du cache de découverte, partagé.
// withTunnelHealth: copy of the instances with the known tunnel state. The copy
// is required: the maps come from the shared discovery cache.
func withTunnelHealth(insts map[string]J) map[string]J {
	states := tunnelHealthSnapshot()
	if len(states) == 0 {
		return insts
	}
	out := make(map[string]J, len(insts))
	for iid, inst := range insts {
		cp := make(J, len(inst)+1)
		for k, v := range inst {
			cp[k] = v
		}
		if h, ok := states[iid]; ok {
			cp["tunnel"] = J{"state": h.State, "detail": h.Detail}
		}
		out[iid] = cp
	}
	return out
}

// tunnelHealthLoop relève l'état des frpc en marche, sans bloquer les requêtes.
// Le premier relevé attend un peu la découverte des instances ; les suivants
// sont espacés.
// tunnelHealthLoop polls the state of running frpc, without blocking requests.
// The first reading waits a little for instance discovery; the next ones are
// spaced out.
func tunnelHealthLoop() {
	time.Sleep(3 * time.Second)
	for {
		refreshTunnelHealth()
		time.Sleep(tunnelHealthInterval)
	}
}

func refreshTunnelHealth() {
	insts := detectFrp(false)
	next := map[string]tunnelHealth{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for iid, inst := range insts {
		if str(inst, "type", "") != "frpc" || !truthy(mapv(inst, "status")["running"]) {
			continue
		}
		it := getInstance(iid)
		if it == nil {
			continue
		}
		wg.Add(1)
		go func(iid string, it *Instance) {
			defer wg.Done()
			h := frpcTunnelHealth(it)
			mu.Lock()
			next[iid] = h
			mu.Unlock()
		}(iid, it)
	}
	wg.Wait()
	tunnelHealthMu.Lock()
	tunnelHealthCache = next
	tunnelHealthMu.Unlock()
}

// frpcTunnelHealth : état des tunnels d'un frpc. L'API d'administration, quand
// elle répond, donne l'état exact de chaque tunnel ; sinon le journal dit si le
// client est connecté et si un tunnel a été refusé.
// frpcTunnelHealth: tunnel state of a frpc. The admin API, when it answers,
// gives the exact state of each tunnel; otherwise the log tells whether the
// client is connected and whether a tunnel was refused.
func frpcTunnelHealth(inst *Instance) tunnelHealth {
	content := frpcConfigContent(inst)
	if content != "" {
		if proxies, admin, err := frpcProxyStatus(content); admin && err == nil {
			if h, ok := tunnelStateFromProxies(proxies, content); ok {
				return h
			}
		}
	}
	text := frpcLogTail(inst)
	h := tunnelStateFromLog(text)
	if h.State == tunnelDown {
		return h
	}
	if errs := proxyErrorsFromLog(text, expectedProxyNames(content)); len(errs) > 0 {
		return tunnelHealth{State: tunnelDown, Detail: short(errs[0], 200)}
	}
	return h
}

// frpcConfigContent : config en vigueur d'un frpc local ou conteneurisé.
// frpcConfigContent: current config of a local or containerized frpc.
func frpcConfigContent(inst *Instance) string {
	if inst.Source == "docker" {
		content, _ := dockerFrpcConfig(inst.ContainerName)
		return content
	}
	if inst.Config == "" {
		return ""
	}
	b, err := os.ReadFile(inst.Config)
	if err != nil {
		return ""
	}
	return string(b)
}

// frpcLogTail : dernières lignes du journal de frpc, quel que soit son mode :
// logs Docker, fichier log.to, sortie du mode autonome, journal systemd.
// frpcLogTail: last lines of the frpc log, whatever the mode: Docker logs,
// log.to file, standalone output, systemd journal.
func frpcLogTail(inst *Instance) string {
	if inst.Source == "docker" {
		return dockerLogsRaw(inst.ContainerName, tunnelHealthLines)
	}
	n := strconv.Itoa(tunnelHealthLines)
	for _, path := range []string{inst.Log, consoleLog(inst.ID)} {
		if path == "" {
			continue
		}
		p, ok := safeLogPath(path)
		if !ok {
			continue
		}
		if ok, out, _ := runHost([]string{"tail", "-n", n, "--", p}, 8*time.Second, nil); ok {
			return out
		}
	}
	if inst.Source != "standalone" && validServiceName(inst.Service) {
		if ok, out, _ := runCmd([]string{"journalctl", "-u", inst.Service, "-n", n, "--no-pager", "-o", "short-iso"}, 8*time.Second); ok {
			return out
		}
	}
	return ""
}

// tunnelStateFromLog : dernier événement de connexion au serveur. « try to
// connect to server... » seul ne change rien : la tentative peut réussir.
// tunnelStateFromLog: last server connection event. "try to connect to
// server..." alone changes nothing: the attempt may succeed.
func tunnelStateFromLog(text string) tunnelHealth {
	out := tunnelHealth{State: tunnelUnknown}
	for _, line := range strings.Split(text, "\n") {
		low := strings.ToLower(line)
		switch {
		case strings.Contains(low, "connect to server error") ||
			strings.Contains(low, "login to server failed") ||
			strings.Contains(low, "login to the server failed"):
			out = tunnelHealth{State: tunnelDown, Detail: short(logMessage(line), 200)}
		case strings.Contains(low, "login to server success") ||
			strings.Contains(low, "login to the server success"):
			out = tunnelHealth{State: tunnelUp}
		}
	}
	return out
}

// tunnelStateFromProxies : état lu sur l'API d'administration. « waiting » et
// « start error » signifient un tunnel absent côté frps ; « paused », « closed »
// et « new » ne sont pas des pannes. Les tunnels en pause de la config sont
// ignorés : frpc ne les démarre pas.
// tunnelStateFromProxies: state read from the admin API. "waiting" and "start
// error" mean a tunnel missing on the frps side; "paused", "closed" and "new"
// are not failures. Paused tunnels of the config are ignored: frpc does not
// start them.
func tunnelStateFromProxies(proxies map[string]J, content string) (tunnelHealth, bool) {
	if len(proxies) == 0 {
		return tunnelHealth{}, false
	}
	paused := map[string]bool{}
	if conf, err := parseFrpConfig(content); err == nil {
		for _, raw := range listv(conf, "proxies") {
			if p, ok := raw.(map[string]any); ok && boolv(p, "paused", false) {
				if name := str(p, "name", ""); name != "" {
					paused[name] = true
				}
			}
		}
	}
	var down []string
	for _, name := range sortedKeys(proxies) {
		p := proxies[name]
		if paused[name] {
			continue
		}
		switch st := str(p, "status", ""); st {
		case "", "running", "paused", "closed", "new":
			continue
		default:
			detail := str(p, "err", "")
			if detail == "" {
				detail = name + " : " + st
			}
			down = append(down, detail)
		}
	}
	if len(down) > 0 {
		return tunnelHealth{State: tunnelDown, Detail: short(strings.Join(down, " · "), 200)}, true
	}
	return tunnelHealth{State: tunnelUp}, true
}

// expectedProxyNames : tunnels que frpc doit démarrer d'après la config. Les
// noms qui contiennent encore « {{ » (modèle non résolu) sont ignorés.
// expectedProxyNames: tunnels frpc must start according to the config. Names
// still containing "{{" (unresolved template) are ignored.
func expectedProxyNames(content string) []string {
	if content == "" {
		return nil
	}
	conf, err := parseFrpConfig(content)
	if err != nil {
		return nil
	}
	var out []string
	for _, raw := range listv(conf, "proxies") {
		p, ok := raw.(map[string]any)
		if !ok || boolv(p, "paused", false) {
			continue
		}
		if name := str(p, "name", ""); name != "" && !strings.Contains(name, "{{") {
			out = append(out, name)
		}
	}
	return out
}

// proxyErrorsFromLog : dernier « start error » de chaque tunnel attendu, tant
// qu'aucun « start proxy success » du même tunnel ne l'a suivi.
// proxyErrorsFromLog: last "start error" of each expected tunnel, as long as no
// later "start proxy success" for the same tunnel followed it.
func proxyErrorsFromLog(text string, names []string) []string {
	if len(names) == 0 {
		return nil
	}
	failed := map[string]bool{}
	detail := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		for _, name := range names {
			switch {
			case strings.Contains(line, "["+name+"] start proxy success"):
				failed[name] = false
				delete(detail, name)
			case strings.Contains(line, "["+name+"] start error"):
				failed[name] = true
				detail[name] = logMessage(line)
			}
		}
	}
	var out []string
	for _, name := range names {
		if !failed[name] {
			continue
		}
		d := detail[name]
		if d == "" {
			d = name
		}
		out = append(out, d)
	}
	return out
}

// logMessage : ligne de journal sans horodatage, niveau ni module, pour ne
// garder que le message de frpc.
// logMessage: log line without timestamp, level or module, keeping only the
// frpc message.
func logMessage(line string) string {
	line = strings.TrimSpace(ansiRe.ReplaceAllString(line, ""))
	if i := strings.LastIndex(line, "] "); i >= 0 {
		line = strings.TrimSpace(line[i+2:])
	}
	return line
}
