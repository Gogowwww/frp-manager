// Statistiques réseau : débits instantanés et données échangées, lus dans
// /proc/net/dev (celui de l'hôte quand le panel tourne dans Docker).
// L'échantillonnage tourne en permanence : les totaux du jour et depuis le
// démarrage du panel restent justes même quand aucune page n'est ouverte.
// Network statistics: live rates and transferred data, read from
// /proc/net/dev (the host's when the panel runs in Docker). Sampling always
// runs: today's totals and the totals since the panel started stay accurate
// even when no page is open.

package main

import (
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	netSampleInterval = 2 * time.Second
	netHistoryPoints  = 60 // deux minutes d'historique / two minutes of history
	netHistoryDays    = 7  // historique conservé / history kept
	netSaveInterval   = time.Minute
	netRetryInterval  = 30 * time.Second // /proc/net/dev illisible : nouvel essai plus tard / unreadable: try again later
)

type ifaceCounters struct{ rx, tx uint64 }

// netCounters : compteurs cumulés par interface, boucle locale exclue.
// netCounters: cumulative counters per interface, loopback excluded.
type netCounters map[string]ifaceCounters

// loopbackIface : la boucle locale s'appelle « lo » sur Linux et
// « loopback0 » sous WSL ; elle ne compte pas dans le trafic réseau.
// loopbackIface: the loopback is called "lo" on Linux and "loopback0" under
// WSL; it does not count as network traffic.
func loopbackIface(name string) bool { return name == "lo" || strings.HasPrefix(name, "loopback") }

// parseProcNetDev : texte de /proc/net/dev → compteurs par interface.
// Chaque ligne « nom: rx … | tx … » porte seize champs : les octets reçus sont
// le premier, les octets envoyés le neuvième.
// parseProcNetDev: /proc/net/dev text → counters per interface. Each
// "name: rx … | tx …" line carries sixteen fields: received bytes are the
// first, sent bytes the ninth.
func parseProcNetDev(text string) netCounters {
	out := netCounters{}
	for _, line := range strings.Split(text, "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "" || loopbackIface(name) {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 16 {
			continue
		}
		rx, errRx := strconv.ParseUint(f[0], 10, 64)
		tx, errTx := strconv.ParseUint(f[8], 10, 64)
		if errRx != nil || errTx != nil {
			continue
		}
		out[name] = ifaceCounters{rx: rx, tx: tx}
	}
	return out
}

// readNetCounters : remplaçable dans les tests.
// readNetCounters: replaceable in tests.
var readNetCounters = func() (netCounters, bool) {
	text, ok := hostReadFile("/proc/net/dev")
	if !ok {
		return nil, false
	}
	return parseProcNetDev(text), true
}

// ── Données du jour (/var/lib/frp-manager/netstats.json) ───────────────────

// netUsage : compteurs du jour en cours, en mémoire.
// netUsage: counters for the current day, in memory.
type netUsage struct {
	Date string `json:"date"`
	Rx   uint64 `json:"rx"`
	Tx   uint64 `json:"tx"`
}

// netUsageDay : une journée, telle qu'enregistrée dans netstats.json.
// netUsageDay: one day, as saved in netstats.json.
type netUsageDay struct {
	Date string `json:"date"`
	Rx   uint64 `json:"rx"`
	Tx   uint64 `json:"tx"`
}

// netUsageFile : fichier netstats.json. Date/Rx/Tx répètent le jour en cours
// pour qu'une version antérieure du panel relise encore ses totaux.
// netUsageFile: netstats.json file. Date/Rx/Tx repeat the current day so that
// an older panel version still reads its totals.
type netUsageFile struct {
	Date      string        `json:"date,omitempty"`
	Rx        uint64        `json:"rx,omitempty"`
	Tx        uint64        `json:"tx,omitempty"`
	Days      []netUsageDay `json:"days,omitempty"`
	AlertDate string        `json:"alert_date,omitempty"`
}

// netUsagePath : à côté de state.json, donc dans le même dossier persistant.
// netUsagePath: next to state.json, hence in the same persistent folder.
func netUsagePath() string { return filepath.Join(filepath.Dir(frpStateFile), "netstats.json") }

// todayKey : jour du serveur (fuseau local), celui que voit l'administrateur.
// todayKey: server's day (local time zone), the one the administrator sees.
func todayKey(t time.Time) string { return t.Format("2006-01-02") }

// trimUsageDays : jours triés et dédoublonnés, limités aux sept derniers jours
// (aujourd'hui compris) ; les dates futures sont écartées.
// trimUsageDays: sorted, deduplicated days, limited to the last seven days
// (today included); future dates are dropped.
func trimUsageDays(days []netUsageDay, now time.Time) []netUsageDay {
	first, today := todayKey(now.AddDate(0, 0, -(netHistoryDays-1))), todayKey(now)
	byDate := make(map[string]netUsageDay, len(days))
	for _, d := range days {
		if d.Date >= first && d.Date <= today {
			byDate[d.Date] = d
		}
	}
	out := make([]netUsageDay, 0, len(byDate))
	for _, d := range byDate {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out
}

// usageWindow : sept jours, du plus ancien à aujourd'hui, jours sans trafic
// compris (à zéro), pour une page stable.
// usageWindow: seven days, oldest to today, including days without traffic
// (at zero), for a stable page.
func usageWindow(days []netUsageDay, now time.Time) []J {
	byDate := make(map[string]netUsageDay, len(days))
	for _, d := range days {
		byDate[d.Date] = d
	}
	out := make([]J, 0, netHistoryDays)
	for i := netHistoryDays - 1; i >= 0; i-- {
		date := todayKey(now.AddDate(0, 0, -i))
		d := byDate[date]
		out = append(out, J{"date": date, "rx": d.Rx, "tx": d.Tx})
	}
	return out
}

// loadNetUsage : jour en cours, sept derniers jours et dernière alerte
// enregistrés ; un autre jour que aujourd'hui repart de zéro pour les
// compteurs du jour.
// loadNetUsage: current day, last seven days and last alert saved; a day other
// than today starts from zero for the day's counters.
func loadNetUsage(now time.Time) (netUsage, []netUsageDay, string) {
	today := todayKey(now)
	u := netUsage{Date: today}
	var days []netUsageDay
	var alertDate string
	if raw, err := os.ReadFile(netUsagePath()); err == nil {
		var saved netUsageFile
		if json.Unmarshal(raw, &saved) == nil {
			days = saved.Days
			alertDate = saved.AlertDate
			// Ancien format (un seul jour) : le fichier n'avait que ces champs.
			// Older format (a single day): the file only had these fields.
			if len(days) == 0 && saved.Date != "" {
				days = []netUsageDay{{Date: saved.Date, Rx: saved.Rx, Tx: saved.Tx}}
			}
			for _, d := range days {
				if d.Date == today {
					u.Rx, u.Tx = d.Rx, d.Tx
					break
				}
			}
		}
	}
	return u, trimUsageDays(days, now), alertDate
}

func saveNetUsage(u netUsage, days []netUsageDay, alertDate string) error {
	path := netUsagePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(netUsageFile{Date: u.Date, Rx: u.Rx, Tx: u.Tx, Days: days, AlertDate: alertDate})
	if err != nil {
		return err
	}
	// Fichier temporaire puis renommage : un arrêt brutal ne laisse pas un
	// JSON tronqué à la place du bon.
	// Temporary file then rename: a brutal stop does not leave a truncated
	// JSON in place of the good one.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ── Échantillonnage et diffusion ───────────────────────────────────────────

type netHub struct {
	mu          sync.Mutex
	subs        map[chan J]struct{}
	last        J
	prev        netCounters
	prevAt      time.Time
	usage       netUsage
	days        []netUsageDay
	alertDate   string
	usageLoaded bool
	lastSave    time.Time
	sessionRx   uint64
	sessionTx   uint64
	history     []J
	failUntil   time.Time
}

var netStats = &netHub{subs: map[chan J]struct{}{}}

// networkAlertGB : seuil quotidien en Go (0 : alerte désactivée).
// networkAlertGB: daily threshold in GB (0: alert disabled).
func networkAlertGB() float64 {
	gb := num(cfg(), "network_alert_gb", 0)
	if math.IsNaN(gb) || math.IsInf(gb, 0) || gb < 0 {
		return 0
	}
	return math.Min(gb, 1_000_000)
}

// networkAlertBytes : le même seuil en octets (base 1000, comme l'interface).
// networkAlertBytes: the same threshold in bytes (base 1000, like the UI).
func networkAlertBytes() uint64 {
	return uint64(math.Round(networkAlertGB() * 1e9))
}

// usageGB : octets → texte Go/GB pour les notifications.
// usageGB: bytes → Go/GB text for notifications.
func usageGB(v uint64, french bool) string {
	s := strconv.FormatFloat(float64(v)/1e9, 'f', -1, 64)
	if french {
		return strings.ReplaceAll(s, ".", ",") + " Go"
	}
	return s + " GB"
}

// resetAlert : un nouveau seuil peut déclencher une alerte le jour même.
// resetAlert: a new threshold may trigger an alert on the same day.
func (h *netHub) resetAlert() {
	h.mu.Lock()
	h.alertDate = ""
	h.lastSave = time.Time{}
	h.mu.Unlock()
}

// counterDelta : écart depuis le relevé précédent ; un compteur reparti de
// zéro (redémarrage de la machine) vaut sa valeur actuelle.
// counterDelta: difference since the previous reading; a counter back to zero
// (machine reboot) is worth its current value.
func counterDelta(cur, prev uint64) uint64 {
	if cur >= prev {
		return cur - prev
	}
	return cur
}

func (h *netHub) subscribersLocked() []chan J {
	out := make([]chan J, 0, len(h.subs))
	for ch := range h.subs {
		out = append(out, ch)
	}
	return out
}

// broadcast : chaque abonné a un tampon ; un client trop lent perd un relevé
// plutôt que de bloquer les autres.
// broadcast: each subscriber has a buffer; a slow client misses a reading
// instead of blocking the others.
func (h *netHub) broadcast(subs []chan J, snap J) {
	for _, ch := range subs {
		select {
		case ch <- snap:
		default:
		}
	}
}

func (h *netHub) emptySnapshot() J {
	return J{
		"supported": true, "down": 0.0, "up": 0.0,
		"rx_today": uint64(0), "tx_today": uint64(0),
		"rx_session": uint64(0), "tx_session": uint64(0),
		"interfaces": []J{}, "history": []J{},
		"days":      usageWindow(nil, time.Now()),
		"threshold": float64(networkAlertBytes()), "alert": false,
	}
}

// subscribe : relevé immédiat (celui du dernier échantillon) puis les suivants.
// subscribe: immediate reading (the last sample) then the next ones.
func (h *netHub) subscribe() chan J {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := make(chan J, 4)
	h.subs[ch] = struct{}{}
	snap := h.last
	if snap == nil {
		snap = h.emptySnapshot()
	}
	select {
	case ch <- snap:
	default:
	}
	return ch
}

func (h *netHub) unsubscribe(ch chan J) {
	h.mu.Lock()
	delete(h.subs, ch)
	h.mu.Unlock()
}

// recordDayLocked : met à jour le jour en cours dans l'historique.
// recordDayLocked: updates the current day in the history.
func (h *netHub) recordDayLocked(now time.Time) {
	current := netUsageDay{Date: h.usage.Date, Rx: h.usage.Rx, Tx: h.usage.Tx}
	updated := false
	for i := range h.days {
		if h.days[i].Date == current.Date {
			h.days[i] = current
			updated = true
			break
		}
	}
	if !updated {
		h.days = append(h.days, current)
	}
	h.days = trimUsageDays(h.days, now)
}

// sampleAt : un relevé, les débits étant calculés depuis le relevé précédent.
// sampleAt: one reading, rates being computed since the previous reading.
func (h *netHub) sampleAt(now time.Time) {
	counters, ok := readNetCounters()
	threshold := networkAlertBytes()

	h.mu.Lock()
	if !h.usageLoaded {
		h.usage, h.days, h.alertDate = loadNetUsage(now)
		h.usageLoaded = true
	}
	if h.usage.Date != todayKey(now) {
		h.usage = netUsage{Date: todayKey(now)}
	}

	if !ok {
		h.failUntil = now.Add(netRetryInterval)
		h.last = J{
			"supported": false, "down": 0.0, "up": 0.0,
			"rx_today": h.usage.Rx, "tx_today": h.usage.Tx,
			"rx_session": h.sessionRx, "tx_session": h.sessionTx,
			"interfaces": []J{}, "history": append([]J(nil), h.history...),
			"days":      usageWindow(h.days, now),
			"threshold": float64(threshold), "alert": false,
		}
		snap, subs := h.last, h.subscribersLocked()
		h.mu.Unlock()
		h.broadcast(subs, snap)
		return
	}

	elapsed := 0.0
	if !h.prevAt.IsZero() {
		elapsed = now.Sub(h.prevAt).Seconds()
		if elapsed < 0 {
			elapsed = 0
		}
	}
	// Après une longue interruption, la moyenne sur l'écart n'a plus de sens :
	// les octets restent comptés, le débit affiché retombe à zéro.
	// After a long interruption, the average over the gap is meaningless: bytes
	// are still counted, the displayed rate falls back to zero.
	rateFor := elapsed
	if rateFor > 10 {
		rateFor = 0
	}

	names := make([]string, 0, len(counters)+len(h.prev))
	seen := make(map[string]bool, len(counters))
	for name := range counters {
		names = append(names, name)
		seen[name] = true
	}
	for name := range h.prev {
		if !seen[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	var down, up float64
	var dRx, dTx uint64
	ifaces := make([]J, 0, len(counters))
	for _, name := range names {
		cur, present := counters[name]
		prev, known := h.prev[name]
		var drx, dtx uint64
		if known && !h.prevAt.IsZero() {
			drx = counterDelta(cur.rx, prev.rx)
			dtx = counterDelta(cur.tx, prev.tx)
		}
		dRx += drx
		dTx += dtx
		rateDown, rateUp := 0.0, 0.0
		if rateFor > 0 {
			rateDown = float64(drx) / rateFor
			rateUp = float64(dtx) / rateFor
		}
		down += rateDown
		up += rateUp
		// Une interface disparue (VPN coupé) garde son dernier relevé connu à
		// zéro débit, le temps que le prochain échantillon la retire.
		// A disappeared interface (VPN down) keeps its last known reading at
		// zero rate until the next sample removes it.
		if present {
			ifaces = append(ifaces, J{"name": name, "down": rateDown, "up": rateUp, "rx": cur.rx, "tx": cur.tx})
		}
	}

	h.usage.Rx += dRx
	h.usage.Tx += dTx
	h.sessionRx += dRx
	h.sessionTx += dTx
	h.history = append(h.history, J{"t": now.UnixMilli(), "down": down, "up": up})
	if len(h.history) > netHistoryPoints {
		h.history = h.history[len(h.history)-netHistoryPoints:]
	}
	h.recordDayLocked(now)
	totalToday := h.usage.Rx + h.usage.Tx
	exceeded := threshold > 0 && totalToday >= threshold
	alerted := exceeded && h.alertDate != h.usage.Date
	if alerted {
		h.alertDate = h.usage.Date
	}
	h.last = J{
		"supported": true, "down": down, "up": up,
		"rx_today": h.usage.Rx, "tx_today": h.usage.Tx,
		"rx_session": h.sessionRx, "tx_session": h.sessionTx,
		"interfaces": ifaces, "history": append([]J(nil), h.history...),
		"days":      usageWindow(h.days, now),
		"threshold": float64(threshold), "alert": exceeded,
	}
	h.prev = counters
	h.prevAt = now
	h.failUntil = time.Time{}
	save := alerted || now.Sub(h.lastSave) >= netSaveInterval
	if save {
		h.lastSave = now
	}
	usage := h.usage
	days := append([]netUsageDay(nil), h.days...)
	alertDate := h.alertDate
	snap, subs := h.last, h.subscribersLocked()
	h.mu.Unlock()

	if save {
		_ = saveNetUsage(usage, days, alertDate)
	}
	h.broadcast(subs, snap)
	if alerted {
		webhookEmit("network.threshold",
			[2]string{"Seuil de consommation réseau dépassé", "Network usage threshold exceeded"},
			[2]string{
				"Aujourd’hui : " + usageGB(totalToday, true) + " échangés (seuil : " + usageGB(threshold, true) +
					" ; " + usageGB(usage.Rx, true) + " reçus, " + usageGB(usage.Tx, true) + " envoyés).",
				"Today: " + usageGB(totalToday, false) + " transferred (threshold: " + usageGB(threshold, false) +
					"; " + usageGB(usage.Rx, false) + " received, " + usageGB(usage.Tx, false) + " sent).",
			}, usage.Date,
			J{"date": usage.Date, "rx": usage.Rx, "tx": usage.Tx, "total": totalToday, "threshold": threshold})
	}
}

// netStatsLoop : un relevé toutes les deux secondes, tant que le panel tourne.
// netStatsLoop: one reading every two seconds, while the panel runs.
func netStatsLoop() {
	netStats.sampleAt(time.Now())
	ticker := time.NewTicker(netSampleInterval)
	defer ticker.Stop()
	for now := range ticker.C {
		netStats.mu.Lock()
		wait := now.Before(netStats.failUntil)
		netStats.mu.Unlock()
		if wait {
			continue
		}
		netStats.sampleAt(now)
	}
}

// ── WebSocket /ws/netstats ─────────────────────────────────────────────────

// Débits et volumes poussés à la page Réseau ; l'échantillonnage ne dépend pas
// des abonnés, le dernier relevé est donc toujours disponible.
// Rates and volumes pushed to the Network page; sampling does not depend on
// subscribers, so the last reading is always available.
func wsNetStats(c *Ctx) {
	conn, allowed := c.wsAccept("instances.view", "")
	if conn == nil {
		return
	}
	defer conn.CloseNow()
	ctx := conn.CloseRead(c.R.Context())
	go wsKeepPing(ctx, conn)

	ch := netStats.subscribe()
	defer netStats.unsubscribe(ch)
	check := time.NewTicker(time.Second)
	defer check.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-check.C:
			// Droits relus en continu, comme les autres WebSocket.
			// Permissions re-read continuously, like the other WebSockets.
			if allowed() == nil {
				conn.Close(websocket.StatusPolicyViolation, c.M("Accès retiré", "Access revoked"))
				return
			}
		case snap := <-ch:
			data, err := json.Marshal(snap)
			if err != nil {
				continue
			}
			if conn.Write(ctx, websocket.MessageText, data) != nil {
				return
			}
		}
	}
}

func init() {
	route("GET /ws/netstats", "ws_netstats", wsNetStats)

	// Seuil d'alerte : réglable depuis Réglages → Notifications, avec la même
	// permission que les webhooks qu'il déclenche.
	// Alert threshold: set from Settings → Notifications, with the same
	// permission as the webhooks it triggers.
	route("GET /api/network/alert", "api_network_alert_get", perm(P("webhooks.view"), func(c *Ctx) {
		c.JSON(J{"ok": true, "threshold_gb": networkAlertGB()})
	}))
	route("POST /api/network/alert", "api_network_alert_set", perm(P("webhooks.manage"), func(c *Ctx) {
		gb := num(c.Body(), "threshold_gb", math.NaN())
		if math.IsNaN(gb) || math.IsInf(gb, 0) || gb < 0 || gb > 1_000_000 {
			c.Fail(http.StatusBadRequest, c.M("Seuil d'alerte invalide : 0 à 1 000 000 Go.",
				"Invalid alert threshold: 0 to 1,000,000 GB."))
			return
		}
		changed := gb != networkAlertGB()
		if _, err := cfgUpdate(Cfg{"network_alert_gb": gb}); err != nil {
			c.Fail(http.StatusInternalServerError, err.Error())
			return
		}
		if changed {
			netStats.resetAlert()
		}
		c.JSON(J{"ok": true, "threshold_gb": gb, "msg": c.M("Seuil d'alerte enregistré", "Alert threshold saved")})
	}))
}
