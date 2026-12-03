// ── Clients : les frpc connectés à un frps, et les ports que chacun héberge ──
// Clients: the frpc connected to one frps, and the ports each one hosts.
//
// Tout vient de l'API du tableau de bord frps ([webServer] de sa configuration) :
// /api/clients donne les connexions (adresse, hôte, état, dates), et
// /api/proxy/<type> les tunnels de chacun (nom, port public ou domaine).
// Everything comes from the frps dashboard API ([webServer] in its config):
// /api/clients gives the connections (address, host, state, dates), and
// /api/proxy/<type> the tunnels of each one (name, public port or domain).

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	toml "github.com/pelletier/go-toml/v2"
)

// errNoDashboard : frps sans [webServer], donc sans API à interroger.
// errNoDashboard: frps without [webServer], so no API to query.
var errNoDashboard = errors.New("no dashboard")

// frpsProxyTypes : les types de tunnels que frps sait lister.
// frpsProxyTypes: the tunnel types frps can list.
var frpsProxyTypes = []string{"tcp", "udp", "http", "https", "tcpmux", "stcp", "xtcp", "sudp"}

type clientPort struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Where  string `json:"where"` // port public ou domaine, "" s'il n'y en a pas / public port or domain, "" if none
	Status string `json:"status"`
	// Compteurs du tunnel / tunnel counters
	TodayIn     int64 `json:"todayIn"`
	TodayOut    int64 `json:"todayOut"`
	Connections int64 `json:"connections"`
}

type frpsClient struct {
	User           string       `json:"user"`
	ClientID       string       `json:"clientID"`
	Hostname       string       `json:"hostname"`
	IP             string       `json:"ip"`
	Version        string       `json:"version"`
	Protocol       string       `json:"protocol"`
	Online         bool         `json:"online"`
	FirstConnected int64        `json:"firstConnected"`
	LastConnected  int64        `json:"lastConnected"`
	Ports          []clientPort `json:"ports"`
	// Compteurs du jour, agrégés sur tous ses tunnels / day counters, summed
	// over all its tunnels
	TodayIn     int64 `json:"todayIn"`
	TodayOut    int64 `json:"todayOut"`
	Connections int64 `json:"connections"`
	// Mesures TCP de la connexion de contrôle (page Clients) / TCP measurements
	// of the control connection (Clients page)
	Quality *clientQuality `json:"quality,omitempty"`
}

// pyInt64 : compteur JSON de frps → int64, sans passer par un flottant qui
// arrondirait les gros volumes.
// pyInt64: frps JSON counter → int64, without a float that would round large
// volumes.
func pyInt64(v any) int64 {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	}
	return 0
}

// clientProxy : un tunnel et le client qui l'a ouvert.
// clientProxy: a tunnel and the client that opened it.
type clientProxy struct {
	user, clientID, version string
	port                    clientPort
	todayIn, todayOut       int64
	connections             int64
}

// frpsAPIGet : document JSON de l'API du tableau de bord frps.
// frpsAPIGet: JSON document from the frps dashboard API.
func frpsAPIGet(conf map[string]any, path string) (any, error) {
	ws := mapv(conf, "webServer")
	port := tomlInt(ws["port"])
	if port == 0 {
		return nil, errNoDashboard
	}
	addr := str(ws, "addr", "")
	if addr == "" || addr == "0.0.0.0" || addr == "::" {
		addr = "127.0.0.1"
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+urlHostPort(addr, port)+path, nil)
	if err != nil {
		return nil, err
	}
	if user := str(ws, "user", ""); user != "" {
		req.SetBasicAuth(user, str(ws, "password", ""))
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("%s : HTTP %d", path, resp.StatusCode)
	}
	var body any
	dec := json.NewDecoder(io.LimitReader(resp.Body, 8<<20))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		return nil, err
	}
	return body, nil
}

// proxyWhere : adresse publique du tunnel — numéro de port pour tcp et udp,
// domaine pour http, https et tcpmux ; vide pour stcp, xtcp et sudp, que le
// visiteur joint de client à client.
// proxyWhere: the tunnel's public address — port number for tcp and udp,
// domain for http, https and tcpmux; empty for stcp, xtcp and sudp, which the
// visitor reaches client to client.
func proxyWhere(ptype string, conf map[string]any) string {
	switch ptype {
	case "tcp", "udp":
		// pyInt : le port arrive en json.Number, pas en int64 comme dans un TOML
		// pyInt: the port arrives as a json.Number, not as int64 like in TOML
		if p, ok := pyInt(conf["remotePort"]); ok && p != 0 {
			return strconv.Itoa(p)
		}
	case "http", "https", "tcpmux":
		for _, d := range listv(conf, "customDomains") {
			if s, ok := d.(string); ok && s != "" {
				return s
			}
		}
		if s := str(conf, "subDomain", ""); s != "" {
			return s
		}
	}
	return ""
}

// frpsProxies : tous les tunnels que frps connaît, attribués à leur client.
// frpsProxies: every tunnel frps knows about, attributed to its client.
func frpsProxies(conf map[string]any) []clientProxy {
	var out []clientProxy
	for _, ptype := range frpsProxyTypes {
		body, err := frpsAPIGet(conf, "/api/proxy/"+ptype)
		if err != nil {
			continue
		}
		b, ok := body.(map[string]any)
		if !ok {
			continue
		}
		for _, item := range listv(b, "proxies") {
			p, _ := item.(map[string]any)
			if p == nil {
				continue
			}
			todayIn := pyInt64(p["todayTrafficIn"])
			todayOut := pyInt64(p["todayTrafficOut"])
			connections := pyInt64(p["curConns"])
			out = append(out, clientProxy{
				user:        str(p, "user", ""),
				clientID:    str(p, "clientID", ""),
				version:     str(p, "clientVersion", ""),
				todayIn:     todayIn,
				todayOut:    todayOut,
				connections: connections,
				port: clientPort{
					Name:        str(p, "name", ""),
					Type:        ptype,
					Where:       proxyWhere(ptype, mapv(p, "conf")),
					Status:      str(p, "status", ""),
					TodayIn:     todayIn,
					TodayOut:    todayOut,
					Connections: connections,
				},
			})
		}
	}
	return out
}

// sameClient : un tunnel appartient-il à ce client ? L'identifiant de connexion
// est unique ; à défaut (frps ancien), le nom d'utilisateur fait foi.
// sameClient: does a tunnel belong to this client? The connection identifier is
// unique; failing that (older frps), the user name decides.
func sameClient(c frpsClient, p clientProxy) bool {
	if c.ClientID != "" && p.clientID != "" {
		return c.ClientID == p.clientID
	}
	return c.ClientID == "" && p.clientID == "" && c.User == p.user
}

func portsOf(c frpsClient, proxies []clientProxy) []clientPort {
	ports := []clientPort{}
	for _, p := range proxies {
		if sameClient(c, p) {
			ports = append(ports, p.port)
		}
	}
	sort.SliceStable(ports, func(i, j int) bool {
		if ports[i].Name != ports[j].Name {
			return ports[i].Name < ports[j].Name
		}
		return ports[i].Type < ports[j].Type
	})
	return ports
}

// clientStats : trafic du jour et connexions actives d'un client, additionnés
// sur ses tunnels. frps tient ces compteurs par proxy, pas par client.
// clientStats: the client's traffic today and active connections, added up over
// its tunnels. frps keeps these counters per proxy, not per client.
func clientStats(c frpsClient, proxies []clientProxy) (todayIn, todayOut, connections int64) {
	for _, p := range proxies {
		if sameClient(c, p) {
			todayIn += p.todayIn
			todayOut += p.todayOut
			connections += p.connections
		}
	}
	return todayIn, todayOut, connections
}

// sortClients : trafic du jour décroissant, puis les connectés, puis le nom.
// sortClients: today's traffic descending, then online clients, then name.
func sortClients(clients []frpsClient) {
	traffic := func(c frpsClient) int64 { return c.TodayIn + c.TodayOut }
	sort.SliceStable(clients, func(i, j int) bool {
		a, b := clients[i], clients[j]
		if ta, tb := traffic(a), traffic(b); ta != tb {
			return ta > tb
		}
		if a.Online != b.Online {
			return a.Online
		}
		if a.User != b.User {
			return a.User < b.User
		}
		return a.ClientID < b.ClientID
	})
}

// clientsFromProxies : repli pour un frps sans /api/clients (avant la 0.60) :
// les clients sont ceux qui ont un tunnel, sans adresse ni date.
// clientsFromProxies: fallback for an frps without /api/clients (before 0.60):
// the clients are those with a tunnel, without address or dates.
func clientsFromProxies(proxies []clientProxy) []frpsClient {
	var out []frpsClient
	seen := map[string]bool{}
	for _, p := range proxies {
		key := p.clientID
		if key == "" {
			key = "user:" + p.user
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		c := frpsClient{
			User: p.user, ClientID: p.clientID, Version: p.version,
			Online: true, Ports: []clientPort{},
		}
		c.Ports = portsOf(c, proxies)
		c.TodayIn, c.TodayOut, c.Connections = clientStats(c, proxies)
		out = append(out, c)
	}
	sortClients(out)
	return out
}

// frpsClients : clients connus de frps (connectés et déjà vus), avec leurs
// ports. errNoDashboard si frps n'expose pas de tableau de bord.
// frpsClients: clients known to frps (connected and seen before), with their
// ports. errNoDashboard if frps does not expose a dashboard.
func frpsClients(conf map[string]any) ([]frpsClient, error) {
	body, err := frpsAPIGet(conf, "/api/clients")
	if err != nil && errors.Is(err, errNoDashboard) {
		return nil, err
	}
	proxies := frpsProxies(conf)
	if err != nil {
		// API /api/clients absente : on se rabat sur les tunnels
		// /api/clients missing: fall back to the tunnels
		if len(proxies) == 0 {
			return nil, err
		}
		return clientsFromProxies(proxies), nil
	}
	raw, _ := body.([]any)
	if b, ok := body.(map[string]any); ok {
		raw = listv(b, "clients")
	}
	clients := make([]frpsClient, 0, len(raw))
	for _, item := range raw {
		m, _ := item.(map[string]any)
		if m == nil {
			continue
		}
		first, _ := pyInt(m["firstConnectedAt"])
		last, _ := pyInt(m["lastConnectedAt"])
		c := frpsClient{
			User:           str(m, "user", ""),
			ClientID:       str(m, "clientID", ""),
			Hostname:       str(m, "hostname", ""),
			IP:             str(m, "clientIP", ""),
			Version:        str(m, "version", ""),
			Protocol:       str(m, "wireProtocol", ""),
			Online:         truthy(m["online"]),
			FirstConnected: int64(first),
			LastConnected:  int64(last),
		}
		c.Ports = portsOf(c, proxies)
		c.TodayIn, c.TodayOut, c.Connections = clientStats(c, proxies)
		// Version : celle du client, sinon celle qu'annoncent ses tunnels
		// Version: the client's own, otherwise the one its tunnels report
		if c.Version == "" {
			for _, p := range proxies {
				if p.version != "" && sameClient(c, p) {
					c.Version = p.version
					break
				}
			}
		}
		clients = append(clients, c)
	}
	sortClients(clients)
	return clients, nil
}

// freeFrpsDashboardPort : port libre sur la boucle locale pour le tableau de
// bord d'un frps, en évitant ceux déjà pris par les autres instances.
// freeFrpsDashboardPort: free port on loopback for an frps dashboard, avoiding
// the ones already used by other instances.
func freeFrpsDashboardPort(self string) int {
	taken := map[int]bool{}
	for _, inst := range instancesSnapshot() {
		if inst.Config == "" || inst.Config == self {
			continue
		}
		var conf map[string]any
		if b, err := os.ReadFile(inst.Config); err == nil && toml.Unmarshal([]byte(frpTOML(string(b))), &conf) == nil {
			if p := tomlInt(mapv(conf, "webServer")["port"]); p != 0 {
				taken[p] = true
			}
		}
	}
	for p := 7500; p < 7600; p++ {
		if taken[p] {
			continue
		}
		if ln, err := net.Listen("tcp", netJoin("127.0.0.1", p)); err == nil {
			ln.Close()
			return p
		}
	}
	return 7500
}

// enableFrpsDashboard : ajoute à une configuration frps le bloc [webServer]
// local (127.0.0.1, mot de passe tiré au hasard) d'où la page Clients lit les
// connexions. changed vaut false si le tableau de bord est déjà configuré.
// enableFrpsDashboard: adds to an frps configuration the local [webServer] block
// (127.0.0.1, random password) the Clients page reads connections from.
// changed is false when the dashboard is already configured.
func enableFrpsDashboard(l Lang, content string, port int, listen string) (string, bool, error) {
	if listen == "" {
		listen = "127.0.0.1"
	}
	var conf map[string]any
	if err := toml.Unmarshal([]byte(frpTOML(content)), &conf); err != nil {
		return "", false, err
	}
	if _, ok := conf["webServer"]; ok {
		if tomlInt(mapv(conf, "webServer")["port"]) != 0 {
			return content, false, nil
		}
		return "", false, errors.New(l.M("webServer sans port : ajoutez-lui un port (7500 par exemple), ou retirez le bloc",
			"webServer without a port: give it one (7500 for example), or remove the block"))
	}
	block := "# " + l.M("Tableau de bord local de frps : FRP-Manager y lit les clients connectés",
		"Local frps dashboard: FRP-Manager reads the connected clients from it") + "\n" +
		fmt.Sprintf("[webServer]\naddr = %q\nport = %d\nuser = \"frp-manager\"\npassword = %q\n", listen, port, tokenHex(16))
	out := strings.TrimRight(content, "\n") + "\n\n" + block
	// Le bloc s'ajoute à la fin : on vérifie que le résultat se relit, pour ne
	// jamais laisser un frps avec une configuration que frps refuserait.
	// The block goes at the end: check the result parses, so an frps is never
	// left with a configuration frps would refuse.
	var check map[string]any
	if err := toml.Unmarshal([]byte(out), &check); err != nil {
		return "", false, err
	}
	return out, true, nil
}

// frpsConfigPath : fichier de configuration à modifier, conteneur compris (le
// fichier de l'hôte derrière le montage).
// frpsConfigPath: configuration file to change, containers included (the host
// file behind the mount).
func frpsConfigPath(inst *Instance) string {
	if inst.Source != "docker" {
		return inst.Config
	}
	st, data := dockerAPI("GET", "/containers/"+inst.ContainerName+"/json", nil)
	ins, ok := data.(map[string]any)
	if st != 200 || !ok {
		return ""
	}
	return dockerMountedConfig(ins, "frps")
}

// frpsAPIAddr : adresse à laquelle le panel joint le tableau de bord d'un frps.
// Vide pour une installation classique (l'adresse vient de sa configuration) ;
// pour un conteneur, la boucle locale s'il partage celle de l'hôte, sinon son
// adresse sur le réseau Docker — 127.0.0.1 y désignerait le conteneur lui-même.
// frpsAPIAddr: address the panel uses to reach an frps dashboard. Empty for a
// regular install (the address comes from its configuration); for a container,
// loopback if it shares the host's, otherwise its Docker network address —
// 127.0.0.1 there would mean the container itself.
func frpsAPIAddr(inst *Instance) string {
	if inst.Source != "docker" {
		return ""
	}
	if inst.NetworkMode == "host" || inst.NetworkMode == "" {
		return "127.0.0.1"
	}
	st, data := dockerAPI("GET", "/containers/"+inst.ContainerName+"/json", nil)
	ins, ok := data.(map[string]any)
	if st != 200 || !ok {
		return ""
	}
	if ip := str(mapv(ins, "NetworkSettings"), "IPAddress", ""); ip != "" {
		return ip
	}
	for _, net := range mapv(mapv(ins, "NetworkSettings"), "Networks") {
		if m, ok := net.(map[string]any); ok {
			if ip := str(m, "IPAddress", ""); ip != "" {
				return ip
			}
		}
	}
	return ""
}
