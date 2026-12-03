// Parsing de « ss -tin » et rattachement des mesures aux clients (page Clients).

package main

import (
	"math"
	"testing"
)

const ssFixture = `ESTAB 0 0 10.0.0.1:7000 203.0.113.7:54321
	 cubic wscale:7,7 rto:204 rtt:24.5/2.5 ato:40 mss:1448 pmtu:1500 cwnd:10 bytes_sent:1234 bytes_acked:1234 segs_out:2000 segs_in:1500 retrans:1/20
ESTAB 0 0 10.0.0.1:7000 [2001:db8::7]:54322
	 cubic rtt:40/4 mss:1448 segs_out:1000 retrans:0/5
ESTAB 0 0 10.0.0.1:50000 198.51.100.9:4444
	 cubic rtt:1.5/0.2 segs_out:10 retrans:0/0
ESTAB 0 0 10.0.0.1:7000 198.51.100.10:4445
	 cubic rtt:8/0.5 mss:1448 segs_out:500 retrans:0/3
`

func TestParseSSSockets(t *testing.T) {
	sockets := parseSSSockets(ssFixture)
	if len(sockets) != 4 {
		t.Fatalf("4 connexions attendues, obtenu %d", len(sockets))
	}
	first := sockets[0]
	if first.LocalPort != 7000 || first.PeerIP != "203.0.113.7" {
		t.Fatalf("première connexion mal lue : %+v", first)
	}
	if first.RTTms != 24.5 || first.JitterMs != 2.5 {
		t.Fatalf("RTT mal lu : %+v", first)
	}
	if first.Retrans != 20 || first.Segments != 2000 {
		t.Fatalf("compteurs mal lus : %+v", first)
	}
	if got := sockets[1]; got.PeerIP != "2001:db8::7" || got.RTTms != 40 {
		t.Fatalf("adresse IPv6 ou RTT mal lue : %+v", got)
	}
}

// Format réel de « ss -tinH state established » : pas de colonne d'état, et
// « retrans » absent quand aucune retransmission n'a eu lieu.
// Real "ss -tinH state established" output: no state column, and "retrans"
// missing when nothing was retransmitted.
func TestParseSSSocketsRealFormat(t *testing.T) {
	const out = `0      0      127.0.0.1:7500  127.0.0.1:45922
	 cubic wscale:10,10 rto:208 rtt:5.37/10.317 ato:40 mss:1448 cwnd:10 bytes_sent:668 segs_out:4 segs_in:7 data_segs_out:2
0      0      [::1]:7000      [::1]:48622
	 cubic rtt:16.104/21.556 mss:45056 segs_out:6442 segs_in:5935
`
	sockets := parseSSSockets(out)
	if len(sockets) != 2 {
		t.Fatalf("2 connexions attendues, obtenu %d", len(sockets))
	}
	if sockets[0].LocalPort != 7500 || sockets[0].PeerIP != "127.0.0.1" {
		t.Fatalf("connexion IPv4 mal lue : %+v", sockets[0])
	}
	if sockets[0].RTTms != 5.37 || sockets[0].Segments != 4 || sockets[0].Retrans != 0 {
		t.Fatalf("compteurs IPv4 mal lus : %+v", sockets[0])
	}
	if sockets[1].LocalPort != 7000 || sockets[1].PeerIP != "::1" {
		t.Fatalf("connexion IPv6 mal lue : %+v", sockets[1])
	}
}

func TestParseSSSocketsEmpty(t *testing.T) {
	if sockets := parseSSSockets(""); len(sockets) != 0 {
		t.Fatalf("aucune connexion attendue, obtenu %d", len(sockets))
	}
	if sockets := parseSSSockets("ESTAB 0 0 pas-une-adresse pas-une-adresse\n"); len(sockets) != 0 {
		t.Fatalf("ligne illisible : aucune connexion attendue, obtenu %d", len(sockets))
	}
}

func TestAttachClientQuality(t *testing.T) {
	clients := []frpsClient{
		{IP: "203.0.113.7", Online: true},
		{IP: "::ffff:203.0.113.7", Online: true},
		{IP: "2001:db8::7", Online: true},
		{IP: "198.51.100.9", Online: true},
		{IP: "198.51.100.10", Online: false},
	}
	attachClientQuality(clients, 7000, parseSSSockets(ssFixture))

	first := clients[0].Quality
	if first == nil {
		t.Fatal("mesure absente pour le premier client")
	}
	if first.RTTms != 24.5 || first.JitterMs != 2.5 {
		t.Fatalf("RTT du client mal mesuré : %+v", first)
	}
	if first.LossPct == nil || math.Abs(*first.LossPct-1) > 1e-9 {
		t.Fatalf("perte attendue 1 %%, obtenu %v", first.LossPct)
	}
	if first.Retrans != 20 || first.Segments != 2000 {
		t.Fatalf("compteurs du client mal repris : %+v", first)
	}
	if clients[1].Quality == nil {
		t.Fatal("adresse IPv4 mappée non reconnue")
	}
	if clients[2].Quality == nil || clients[2].Quality.LossPct == nil || *clients[2].Quality.LossPct != 0.5 {
		t.Fatalf("perte IPv6 attendue 0,5 %% : %+v", clients[2].Quality)
	}
	if clients[3].Quality != nil {
		t.Fatalf("connexion d'un autre port prise pour le contrôle : %+v", clients[3].Quality)
	}
	if clients[4].Quality != nil {
		t.Fatalf("client hors ligne mesuré : %+v", clients[4].Quality)
	}
}

// Une connexion sans retransmission n'a pas de champ « retrans » dans ss :
// elle doit tout de même afficher 0 %, pas « inconnu ».
// A connection with no retransmission has no "retrans" field in ss: it must
// still show 0%, not "unknown".
func TestAttachClientQualityZeroRetrans(t *testing.T) {
	const out = `0 0 127.0.0.1:7500 127.0.0.1:45922
	 cubic rtt:5.37/10.317 segs_out:4 segs_in:7
`
	clients := []frpsClient{{IP: "127.0.0.1", Online: true}}
	attachClientQuality(clients, 7500, parseSSSockets(out))
	q := clients[0].Quality
	if q == nil || q.LossPct == nil || *q.LossPct != 0 {
		t.Fatalf("perte attendue 0 %%, obtenu %+v", q)
	}
}

func TestAttachClientQualityWithoutSegments(t *testing.T) {
	clients := []frpsClient{{IP: "203.0.113.7", Online: true}}
	attachClientQuality(clients, 7000, []tcpSocketInfo{{
		LocalPort: 7000, PeerIP: "203.0.113.7", RTTms: 5, JitterMs: 1,
	}})
	if clients[0].Quality == nil {
		t.Fatal("mesure absente")
	}
	if clients[0].Quality.LossPct != nil {
		t.Fatalf("perte calculée sans segments : %v", *clients[0].Quality.LossPct)
	}
}

func TestFrpsBindPortDefault(t *testing.T) {
	if got := frpsConfigBindPort(map[string]any{}); got != 7000 {
		t.Fatalf("port par défaut : 7000 attendu, obtenu %d", got)
	}
	if got := frpsConfigBindPort(map[string]any{"bindPort": int64(7100)}); got != 7100 {
		t.Fatalf("port lu : 7100 attendu, obtenu %d", got)
	}
}
