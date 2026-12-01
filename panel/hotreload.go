// Rechargement à chaud : frpc sait relire sa config via son API d'administration
// ([webServer] de sa config TOML), pour ses proxies et ses visitors. frps, lui,
// ne relit rien à chaud. Le panel choisit donc toujours le moyen le moins
// perturbant — rechargement à chaud quand il est possible, redémarrage
// automatique sinon — au lieu de laisser l'utilisateur redémarrer à la main.
// Hot reload: frpc can reread its config through its admin API (the [webServer]
// section of its TOML config), for its proxies and visitors. frps rereads
// nothing live. The panel therefore always picks the least disruptive way — hot
// reload when possible, an automatic restart otherwise — instead of leaving the
// restart to the user.

package main

import (
	"fmt"
	"net/http"
	"os"
	"reflect"
	"time"
)

// proxiesOnlyChange : les deux configs ne diffèrent que par les proxies et les
// visitors (seules sections que frpc relit). Une config illisible → false.
// proxiesOnlyChange: the two configs differ only by proxies and visitors (the
// only sections frpc rereads). An unreadable config → false.
func proxiesOnlyChange(before, after string) bool {
	a, err := parseFrpConfig(before)
	if err != nil {
		return false
	}
	b, err := parseFrpConfig(after)
	if err != nil {
		return false
	}
	delete(a, "proxies")
	delete(a, "visitors")
	delete(b, "proxies")
	delete(b, "visitors")
	return reflect.DeepEqual(a, b)
}

// frpcReload : GET /api/reload sur l'API d'administration de frpc (seule
// méthode acceptée, POST répond 405). (false, "") si [webServer] n'a pas de
// port (pas d'API à joindre) ; (false, message) si l'appel échoue.
// frpcReload: GET /api/reload on the frpc admin API (the only accepted method,
// POST answers 405). (false, "") when [webServer] has no port (no API to
// reach); (false, message) when the call fails.
func frpcReload(content string) (bool, string) {
	conf, err := parseFrpConfig(content)
	if err != nil {
		return false, ""
	}
	ws := mapv(conf, "webServer")
	port := tomlInt(ws["port"])
	if port == 0 {
		return false, ""
	}
	addr := str(ws, "addr", "")
	if addr == "" || addr == "0.0.0.0" || addr == "::" {
		addr = "127.0.0.1"
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+urlHostPort(addr, port)+"/api/reload", nil)
	if err != nil {
		return false, short(err.Error(), 120)
	}
	if user := str(ws, "user", ""); user != "" {
		req.SetBasicAuth(user, str(ws, "password", ""))
	}
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return false, short(err.Error(), 120)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return false, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return true, ""
}

// instanceRunning : l'instance tourne (état du cache de découverte).
// instanceRunning: the instance is running (discovery cache state).
func instanceRunning(iid string) bool {
	return truthy(mapv(detectFrp(false)[iid], "status")["running"])
}

// restartInstance : redémarre une instance qui tourne (unité systemd,
// superviseur ou conteneur) → (ok, message).
// restartInstance: restarts a running instance (systemd unit, supervisor or
// container) → (ok, message).
func (l Lang) restartInstance(inst *Instance) (bool, string) {
	if inst == nil {
		return false, ""
	}
	if inst.Source == "docker" {
		if !validContainerName(inst.ContainerName) {
			return false, l.M("Nom de conteneur refusé", "Container name rejected")
		}
		st, _ := dockerAPI("POST", "/containers/"+inst.ContainerName+"/restart", nil)
		invalidateCache(false)
		if st == 200 || st == 204 || st == 304 {
			return true, ""
		}
		return false, l.M(fmt.Sprintf("redémarrage du conteneur impossible (HTTP %d)", st),
			fmt.Sprintf("container restart failed (HTTP %d)", st))
	}
	ok, msg := l.serviceAction(inst.Service, "restart")
	invalidateCache(false)
	return ok, msg
}

// reloadInstance : applique le fichier de configuration en vigueur → (applied,
// restarted, message). frpc le relit à chaud quand son API d'administration
// répond ; sinon l'instance est redémarrée, sans que l'utilisateur ait à choisir.
// reloadInstance: applies the current configuration file → (applied,
// restarted, message). frpc rereads it live when its admin API answers;
// otherwise the instance is restarted, without making the user choose.
func (l Lang) reloadInstance(inst *Instance) (bool, bool, string) {
	if inst == nil || !instanceRunning(inst.ID) {
		return false, false, l.M("L'instance est arrêtée.", "The instance is stopped.")
	}
	if inst.Type == "frpc" && inst.Source != "docker" && inst.Config != "" {
		if b, err := os.ReadFile(inst.Config); err == nil {
			if ok, _ := frpcReload(string(b)); ok {
				return true, false, ""
			}
		}
	}
	ok, msg := l.restartInstance(inst)
	if ok {
		return true, true, ""
	}
	if msg == "" {
		msg = l.M("redémarrage impossible", "restart failed")
	}
	return false, false, msg
}

// applyConfig : après écriture d'une config, l'applique sans intervention :
// frpc relit ses proxies et visitors à chaud ; quand il ne peut pas (réglages
// de connexion, API absente ou en échec, frps, conteneur), l'instance est
// redémarrée automatiquement. (applied, restarted, note) ; note dit pourquoi un
// redémarrage a eu lieu, applied dit que la config est en vigueur. Rien n'est
// tenté, sans note, si l'instance est arrêtée ou si le contenu n'a pas changé.
// applyConfig: after a config is written, applies it without intervention:
// frpc rereads its proxies and visitors live; when it cannot (connection
// settings, missing or failing API, frps, container), the instance is restarted
// automatically. (applied, restarted, note); note tells why a restart happened,
// applied tells the config is in effect. Nothing is attempted, with no note,
// when the instance is stopped or the content did not change.
func (l Lang) applyConfig(inst *Instance, before, after string) (bool, bool, string) {
	if inst == nil || before == after || !instanceRunning(inst.ID) {
		return false, false, ""
	}
	live := inst.Type == "frpc" && inst.Source != "docker"
	// why : ce qui empêche (ou a empêché) le rechargement à chaud
	// why: what prevents (or prevented) the hot reload
	why := ""
	if live {
		if proxiesOnlyChange(before, after) {
			if ok, msg := frpcReload(after); ok {
				return true, false, ""
			} else if msg != "" {
				why = l.M("le rechargement à chaud a échoué ("+msg+")",
					"the live reload failed ("+msg+")")
			} else {
				why = l.M("l'API d'administration [webServer] est absente",
					"the [webServer] admin API is missing")
			}
		} else {
			why = l.M("les réglages de connexion ne sont pas rechargés à chaud",
				"connection settings are not reloaded live")
		}
	} else if inst.Type == "frps" {
		why = l.M("frps ne relit pas sa configuration à chaud",
			"frps cannot reread its configuration live")
	} else {
		why = l.M("un conteneur ne relit pas sa configuration à chaud",
			"a container cannot reread its configuration live")
	}
	if ok, msg := l.restartInstance(inst); ok {
		return true, true, l.M("Redémarré : "+why+".", "Restarted: "+why+".")
	} else {
		if msg == "" {
			msg = l.M("redémarrage impossible", "restart failed")
		}
		return false, false, l.M("Enregistré, mais non appliqué : "+msg,
			"Saved but not applied: "+msg)
	}
}
