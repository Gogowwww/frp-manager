package main

import (
	"os"
	"testing"
	"time"
)

func TestParseProcNetDev(t *testing.T) {
	text := "Inter-|   Receive                                                |  Transmit\n" +
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n" +
		"    lo: 100 1 0 0 0 0 0 0 100 1 0 0 0 0 0 0\n" +
		"loopback0: 7 1 0 0 0 0 0 0 7 1 0 0 0 0 0 0\n" +
		"  eth0: 1500 10 0 0 0 0 0 0 2500 20 0 0 0 0 0 0\n" +
		" wlan0: 42 1 0 0 0 0 0 0 84 2 0 0 0 0 0 0\n" +
		"ligne illisible\n" +
		"  broken: 1 2 3\n"
	c := parseProcNetDev(text)
	if len(c) != 2 {
		t.Fatalf("%d interfaces : %v", len(c), c)
	}
	if c["eth0"].rx != 1500 || c["eth0"].tx != 2500 {
		t.Fatalf("eth0 : %+v", c["eth0"])
	}
	if c["wlan0"].rx != 42 || c["wlan0"].tx != 84 {
		t.Fatalf("wlan0 : %+v", c["wlan0"])
	}
	for _, name := range []string{"lo", "loopback0"} {
		if _, ok := c[name]; ok {
			t.Fatalf("%s ne doit pas être compté / must not be counted", name)
		}
	}
}

// Débits calculés entre deux relevés, totaux cumulés, compteur reparti de zéro.
// Rates computed between two readings, accumulated totals, counter reset.
func TestNetHubRatesTotalsAndCounterReset(t *testing.T) {
	setup(t) // state.json et netstats.json dans un dossier temporaire / in a temporary folder
	saved := readNetCounters
	t.Cleanup(func() { readNetCounters = saved })
	reads := []netCounters{
		{"eth0": {rx: 1000, tx: 500}},
		{"eth0": {rx: 3000, tx: 900}},
		{"eth0": {rx: 500, tx: 100}},
	}
	next := 0
	readNetCounters = func() (netCounters, bool) {
		c := reads[next]
		next++
		return c, true
	}

	h := &netHub{subs: map[chan J]struct{}{}}
	base := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	h.sampleAt(base)
	if h.last["supported"] != true || h.last["down"].(float64) != 0 || h.usage.Rx != 0 {
		t.Fatalf("premier relevé : %v", h.last)
	}

	h.sampleAt(base.Add(2 * time.Second))
	if got := h.last["down"].(float64); got != 1000 {
		t.Fatalf("débit descendant : %v", got)
	}
	if got := h.last["up"].(float64); got != 200 {
		t.Fatalf("débit montant : %v", got)
	}
	if h.usage.Rx != 2000 || h.usage.Tx != 400 || h.sessionRx != 2000 {
		t.Fatalf("totaux : %+v", h.usage)
	}

	h.sampleAt(base.Add(4 * time.Second))
	// 2000 déjà comptés + 500 lus après la remise à zéro du compteur
	// 2000 already counted + 500 read after the counter went back to zero
	if h.usage.Rx != 2500 || h.usage.Tx != 500 {
		t.Fatalf("remise à zéro : %+v", h.usage)
	}
	if got := h.last["down"].(float64); got != 250 {
		t.Fatalf("débit après remise à zéro : %v", got)
	}
	if len(h.days) != 1 || h.days[0].Date != "2026-12-02" || h.days[0].Rx != 2500 {
		t.Fatalf("historique du jour : %+v", h.days)
	}
}

// Une lecture impossible est signalée à l'interface et réessayée plus tard.
// An impossible read is reported to the UI and tried again later.
func TestNetHubUnsupportedRead(t *testing.T) {
	setup(t)
	saved := readNetCounters
	t.Cleanup(func() { readNetCounters = saved })
	readNetCounters = func() (netCounters, bool) { return nil, false }

	h := &netHub{subs: map[chan J]struct{}{}}
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	h.sampleAt(now)
	if h.last["supported"] != false {
		t.Fatalf("%v", h.last)
	}
	if !h.failUntil.After(now) {
		t.Fatal("aucun nouvel essai prévu / no retry planned")
	}
}

func TestNetUsagePersistenceAndDayRollover(t *testing.T) {
	setup(t)
	day := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	today := []netUsageDay{{Date: "2026-12-02", Rx: 1200, Tx: 340}}
	if err := saveNetUsage(netUsage{Date: "2026-12-02", Rx: 1200, Tx: 340}, today, "2026-12-02"); err != nil {
		t.Fatal(err)
	}
	got, days, alertDate := loadNetUsage(day)
	if got.Rx != 1200 || got.Tx != 340 || got.Date != "2026-12-02" || alertDate != "2026-12-02" {
		t.Fatalf("%+v, alerte %q", got, alertDate)
	}
	if len(days) != 1 || days[0].Date != "2026-12-02" {
		t.Fatalf("historique : %+v", days)
	}
	tomorrow, kept, _ := loadNetUsage(day.AddDate(0, 0, 1))
	if tomorrow.Rx != 0 || tomorrow.Tx != 0 || tomorrow.Date != "2026-12-03" {
		t.Fatalf("changement de jour : %+v", tomorrow)
	}
	if len(kept) != 1 || kept[0].Date != "2026-12-02" {
		t.Fatalf("jour précédent perdu : %+v", kept)
	}
}

// Sept jours au plus, du plus ancien à aujourd'hui, jours creux compris.
// At most seven days, oldest to today, empty days included.
func TestNetUsageKeepsSevenDays(t *testing.T) {
	setup(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	var saved []netUsageDay
	for i := 0; i < 10; i++ {
		saved = append(saved, netUsageDay{Date: todayKey(now.AddDate(0, 0, -i)), Rx: uint64(i + 1), Tx: uint64(i + 2)})
	}
	if err := saveNetUsage(netUsage{Date: "2026-12-02", Rx: 1, Tx: 2}, saved, ""); err != nil {
		t.Fatal(err)
	}
	_, days, _ := loadNetUsage(now)
	if len(days) != netHistoryDays {
		t.Fatalf("%d jours : %+v", len(days), days)
	}
	if days[0].Date != "2026-11-26" || days[len(days)-1].Date != "2026-12-02" {
		t.Fatalf("fenêtre : %+v", days)
	}

	window := usageWindow([]netUsageDay{{Date: "2026-12-01", Rx: 5, Tx: 6}}, now)
	if len(window) != netHistoryDays {
		t.Fatalf("%d cases : %+v", len(window), window)
	}
	if window[5]["date"] != "2026-12-01" || window[5]["rx"] != uint64(5) || window[6]["date"] != "2026-12-02" || window[6]["rx"] != uint64(0) {
		t.Fatalf("jours creux : %+v", window)
	}
}

// Le fichier d'avant l'historique (un seul jour) reste lisible.
// The file from before the history (a single day) is still readable.
func TestNetUsageReadsLegacyFile(t *testing.T) {
	setup(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	raw := []byte(`{"date":"2026-12-02","rx":42,"tx":24}`)
	if err := os.WriteFile(netUsagePath(), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	u, days, _ := loadNetUsage(now)
	if u.Rx != 42 || u.Tx != 24 || len(days) != 1 || days[0].Rx != 42 {
		t.Fatalf("jour %+v, historique %+v", u, days)
	}
}

// Seuil franchi : l'alerte part une seule fois par jour et la date est
// enregistrée. Le seuil est en Go, base 1000, comme l'interface.
// Threshold crossed: the alert fires only once a day and the date is saved.
// The threshold is in GB, base 1000, like the UI.
func TestNetHubDailyThresholdAlert(t *testing.T) {
	setup(t)
	hook := J{"id": "alerte-test", "name": "Alerte", "enabled": true, "format": "text",
		"url": "https://example.org/hook", "events": []any{"network.threshold"}, "cooldown": 0}
	if _, err := cfgUpdate(Cfg{"network_alert_gb": 0.000001, "webhooks": []any{hook}}); err != nil {
		t.Fatal(err)
	}
	drainQueue()
	saved := readNetCounters
	t.Cleanup(func() { readNetCounters = saved })
	reads := []netCounters{
		{"eth0": {rx: 0, tx: 0}},
		{"eth0": {rx: 2000, tx: 0}},
		{"eth0": {rx: 3000, tx: 0}},
		{"eth0": {rx: 4000, tx: 0}},
	}
	next := 0
	readNetCounters = func() (netCounters, bool) {
		c := reads[next]
		next++
		return c, true
	}

	h := &netHub{subs: map[chan J]struct{}{}}
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	h.sampleAt(now)
	if h.last["alert"] != false || h.last["threshold"].(float64) != 1000 {
		t.Fatalf("premier relevé : %v", h.last)
	}

	h.sampleAt(now.Add(2 * time.Second))
	if h.last["alert"] != true || h.alertDate != "2026-12-02" {
		t.Fatalf("alerte non déclenchée : %v, %q", h.last, h.alertDate)
	}
	if _, _, alertDate := loadNetUsage(now); alertDate != "2026-12-02" {
		t.Fatalf("alert_date non enregistrée : %q", alertDate)
	}
	var emitted *webhookItem
	for _, it := range drainQueue() {
		if it.event == "network.threshold" {
			item := it
			emitted = &item
		}
	}
	if emitted == nil || emitted.subject != "2026-12-02" || emitted.data["total"] != uint64(2000) {
		t.Fatalf("webhook non émis : %+v", emitted)
	}

	// Une seule alerte par jour, même si le total continue de monter.
	// Only one alert per day, even if the total keeps rising.
	h.sampleAt(now.Add(4 * time.Second))
	if h.alertDate != "2026-12-02" || h.last["alert"] != true {
		t.Fatalf("alerte répétée : %v, %q", h.last, h.alertDate)
	}
	for _, it := range drainQueue() {
		if it.event == "network.threshold" {
			t.Fatal("webhook émis deux fois le même jour")
		}
	}

	// Seuil à 0 : plus d'alerte, même au-dessus de l'ancien seuil.
	// Threshold at 0: no alert, even above the former threshold.
	if _, err := cfgUpdate(Cfg{"network_alert_gb": 0}); err != nil {
		t.Fatal(err)
	}
	h.resetAlert()
	h.sampleAt(now.Add(6 * time.Second))
	if h.last["alert"] != false || h.alertDate != "" {
		t.Fatalf("alerte encore active : %v, %q", h.last, h.alertDate)
	}
}

// Seuil : lecture et enregistrement par l'API, valeurs invalides refusées.
// Threshold: read and save through the API, invalid values refused.
func TestNetworkAlertSettingAPI(t *testing.T) {
	e := setup(t)
	c := e.owner()
	r := c.get("/api/network/alert")
	expectCode(t, r, 200)
	if got := r.json()["threshold_gb"]; got != float64(0) {
		t.Fatalf("seuil initial : %v", got)
	}
	for _, bad := range []any{-1, 1000001, "abc", nil} {
		expectCode(t, c.post("/api/network/alert", J{"threshold_gb": bad}), 400)
	}
	expectCode(t, c.post("/api/network/alert", J{"threshold_gb": "2.5"}), 200)
	if got := e.savedConfig()["network_alert_gb"]; got != 2.5 {
		t.Fatalf("seuil enregistré : %v", got)
	}
	if got := c.get("/api/network/alert").json()["threshold_gb"]; got != 2.5 {
		t.Fatalf("seuil relu : %v", got)
	}
	expectCode(t, c.post("/api/network/alert", J{"threshold_gb": 0}), 200)
}
