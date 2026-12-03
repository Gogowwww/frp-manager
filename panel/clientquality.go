// Qualité de la liaison frps ↔ frpc : latence aller-retour et part des
// segments TCP retransmis, lues sur la connexion de contrôle elle-même.
// Aucun paquet de test n'est envoyé : frps ne voit rien passer et ses journaux
// restent propres.
// Link quality between frps and frpc: round-trip latency and share of
// retransmitted TCP segments, read from the control connection itself. No probe
// packet is sent: frps sees nothing and its logs stay clean.

package main

import (
	"math"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// clientQuality : mesures TCP d'un client, pour la page Clients.
// clientQuality: TCP measurements for one client, for the Clients page.
type clientQuality struct {
	RTTms    float64  `json:"rtt_ms"`
	JitterMs float64  `json:"jitter_ms"`
	LossPct  *float64 `json:"loss_pct,omitempty"`
	Retrans  uint64   `json:"retrans"`
	Segments uint64   `json:"segments"`
}

// tcpSocketInfo : une connexion TCP établie et ses compteurs noyau.
// tcpSocketInfo: one established TCP connection and its kernel counters.
type tcpSocketInfo struct {
	LocalPort int
	PeerIP    string
	RTTms     float64
	JitterMs  float64
	Retrans   uint64
	Segments  uint64
}

var (
	ssRTTRe     = regexp.MustCompile(`\brtt:([0-9]+(?:\.[0-9]+)?)/([0-9]+(?:\.[0-9]+)?)`)
	ssRetransRe = regexp.MustCompile(`\bretrans:([0-9]+)(?:/([0-9]+))?`)
	ssSegsOutRe = regexp.MustCompile(`\bsegs_out:([0-9]+)`)
)

// normalizeIP : adresse comparable (« ::ffff:1.2.3.4 » devient « 1.2.3.4 »).
// normalizeIP: comparable address ("::ffff:1.2.3.4" becomes "1.2.3.4").
func normalizeIP(s string) string {
	s = strings.TrimSpace(strings.Trim(s, "[]"))
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Unmap().String()
	}
	return s
}

// ssAddr : « 10.0.0.1:7000 » ou « [2001:db8::1]:7000 » → (IP, port).
// ssAddr: "10.0.0.1:7000" or "[2001:db8::1]:7000" → (IP, port).
func ssAddr(s string) (string, int, bool) {
	host, portText, err := net.SplitHostPort(s)
	if err != nil {
		return "", 0, false
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, false
	}
	return normalizeIP(host), port, true
}

// parseSSSockets : sortie de « ss -tinH state established » → connexions.
// Les informations TCP arrivent sur une ou plusieurs lignes indentées après
// chaque connexion.
// parseSSSockets: output of "ss -tinH state established" → connections. TCP
// information comes on one or more indented lines after each connection.
func parseSSSockets(out string) []tcpSocketInfo {
	var sockets []tcpSocketInfo
	var current *tcpSocketInfo
	var info []string
	flush := func() {
		if current == nil {
			return
		}
		text := strings.Join(info, " ")
		parsed := false
		if m := ssRTTRe.FindStringSubmatch(text); m != nil {
			current.RTTms, _ = strconv.ParseFloat(m[1], 64)
			current.JitterMs, _ = strconv.ParseFloat(m[2], 64)
			parsed = true
		}
		if m := ssRetransRe.FindStringSubmatch(text); m != nil {
			if m[2] != "" {
				current.Retrans, _ = strconv.ParseUint(m[2], 10, 64)
			} else {
				current.Retrans, _ = strconv.ParseUint(m[1], 10, 64)
			}
			parsed = true
		}
		if m := ssSegsOutRe.FindStringSubmatch(text); m != nil {
			current.Segments, _ = strconv.ParseUint(m[1], 10, 64)
			parsed = true
		}
		if parsed {
			sockets = append(sockets, *current)
		}
		current, info = nil, nil
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if current != nil {
				info = append(info, line)
			}
			continue
		}
		flush()
		// ss -H omet la colonne d'état : les adresses sont les deux premiers
		// champs qui ressemblent à « hôte:port », où qu'ils soient.
		// ss -H omits the state column: the addresses are the first two fields
		// that look like "host:port", wherever they are.
		var addrs []string
		for _, field := range strings.Fields(line) {
			if _, _, ok := ssAddr(field); ok {
				addrs = append(addrs, field)
				if len(addrs) == 2 {
					break
				}
			}
		}
		if len(addrs) < 2 {
			continue
		}
		_, localPort, _ := ssAddr(addrs[0])
		peerIP, _, _ := ssAddr(addrs[1])
		current = &tcpSocketInfo{LocalPort: localPort, PeerIP: peerIP}
		// Certaines versions de ss mettent les compteurs sur la même ligne.
		// Some ss versions put the counters on the same line.
		info = append(info, line)
	}
	flush()
	return sockets
}

// tcpSocketInfos : toutes les connexions TCP établies de la machine (ou de
// l'hôte en mode Docker hôte). ok=false si ss est absent ou refuse de répondre.
// tcpSocketInfos: every established TCP connection on the machine (or on the
// host in Docker host mode). ok=false if ss is missing or refuses to answer.
func tcpSocketInfos() ([]tcpSocketInfo, bool) {
	ok, out, _ := runHost([]string{"ss", "-tinH", "state", "established"}, 5*time.Second, nil)
	if !ok {
		return nil, false
	}
	return parseSSSockets(out), true
}

// frpsConfigBindPort : port de contrôle de frps (7000 par défaut).
// frpsConfigBindPort: frps control port (7000 by default).
func frpsConfigBindPort(conf map[string]any) int {
	port := tomlInt(conf["bindPort"])
	if port == 0 {
		port = 7000
	}
	return port
}

// attachClientQuality : rattache à chaque client la mesure de sa connexion de
// contrôle, reconnue par le port d'écoute de frps et l'adresse vue par frps.
// Plusieurs connexions depuis la même adresse (deux frpc derrière un même NAT)
// partagent la même mesure.
// attachClientQuality: attaches to each client the measurement of its control
// connection, recognised by frps's listening port and the address frps sees.
// Several connections from the same address (two frpc behind one NAT) share the
// same measurement.
func attachClientQuality(clients []frpsClient, bindPort int, sockets []tcpSocketInfo) {
	for i := range clients {
		if !clients[i].Online {
			continue
		}
		ip := normalizeIP(clients[i].IP)
		if ip == "" {
			continue
		}
		var rtt, jitter float64
		var retrans, segments uint64
		matched := 0
		for _, s := range sockets {
			if s.LocalPort != bindPort || s.PeerIP != ip {
				continue
			}
			matched++
			rtt += s.RTTms
			jitter += s.JitterMs
			retrans += s.Retrans
			segments += s.Segments
		}
		if matched == 0 {
			continue
		}
		q := &clientQuality{
			RTTms:    rtt / float64(matched),
			JitterMs: jitter / float64(matched),
			Retrans:  retrans,
			Segments: segments,
		}
		// Part des segments retransmis depuis l'ouverture de la connexion :
		// la mesure la plus proche d'un taux de perte, sans sonde réseau.
		// Share of segments retransmitted since the connection opened: the
		// closest thing to a loss rate, without a network probe.
		if segments > 0 {
			pct := math.Min(100, float64(retrans)/float64(segments)*100)
			q.LossPct = &pct
		}
		clients[i].Quality = q
	}
}
