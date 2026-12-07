// Routes principales : page, instances, configurations, journaux (WebSocket et
// SSE), réglages du panel, surnoms, ports.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	toml "github.com/pelletier/go-toml/v2"
)

// filterInstances : seulement les instances permises au compte.
func filterInstances[V any](items map[string]V, u User) map[string]V {
	allowed := userInstances(u)
	if allowed == nil {
		return items
	}
	out := make(map[string]V)
	for k, v := range items {
		if allowed[k] {
			out[k] = v
		}
	}
	return out
}

func nicknames() map[string]any { return mapv(cfg(), "nicknames") }

func (c *Ctx) unknownInstance(iid string) {
	c.Fail(http.StatusNotFound, c.M("Instance inconnue : "+iid, "Unknown instance: "+iid))
}

// pyInt : int(v) de Python sur une valeur JSON → (entier, ok).
func pyInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case json.Number:
		if i, err := strconv.Atoi(x.String()); err == nil {
			return i, true
		}
		if f, err := x.Float64(); err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) {
			return int(f), true
		}
	case float64:
		if !math.IsInf(x, 0) && !math.IsNaN(x) {
			return int(x), true
		}
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return i, true
		}
	}
	return 0, false
}

func init() {
	route("GET /{$}", "index", loginRequired(func(c *Ctx) {
		// État initial fourni avec la page : l'interface s'affiche sans attendre
		// d'aller-retour vers l'API (détection en cache, pas une découverte forcée).
		u := c.currentUser()
		canView := userCan(u, "instances.view")
		insts, nicks := map[string]J{}, map[string]any{}
		if canView {
			insts = withTunnelHealth(filterInstances(detectFrp(false), u))
			nicks = filterInstances(nicknames(), u)
		}
		boot := J{"instances": insts, "in_docker": inDocker, "standalone": standalone, "nicknames": nicks,
			"has_password": !needsSetup(), "me": meView(u)}
		c.render("index.html", J{"boot": boot})
	}))

	route("GET /api/detect", "api_detect", perm(P("instances.view"), func(c *Ctx) {
		c.JSON(J{"ok": true, "instances": withTunnelHealth(filterInstances(detectFrp(true), c.currentUser())), "in_docker": inDocker, "standalone": standalone})
	}))

	route("GET /api/status", "api_status", perm(P("instances.view"), func(c *Ctx) {
		insts := withTunnelHealth(filterInstances(detectFrp(false), c.currentUser()))
		st := loadState()
		c.JSON(J{"ok": true, "instances": insts, "installed_version": frpInstalledVersion(), "last_update_check": st["last_update_check"]})
	}))

	route("POST /api/service/{iid}/{action}", "api_service_action", perm(P("instances.control"), func(c *Ctx) {
		iid, action := c.Param("iid"), c.Param("action")
		detectFrp(false)
		inst := getInstance(iid)
		if inst == nil {
			c.unknownInstance(iid)
			return
		}
		notePanelAction(iid)
		// « Recharger » s'applique partout de la même façon : rechargement à chaud
		// de frpc quand son API répond, redémarrage automatique sinon (frps,
		// conteneur, API absente ou en échec, réglages de connexion).
		// "Reload" applies everywhere the same way: frpc's hot reload when its API
		// answers, an automatic restart otherwise (frps, container, missing or
		// failing API, connection settings).
		if action == "reload" {
			if !instanceRunning(inst.ID) {
				c.Fail(http.StatusConflict, c.M("Instance arrêtée : rien à recharger.", "Instance stopped: nothing to reload."))
				return
			}
			applied, restarted, rmsg := c.Lang.reloadInstance(inst)
			if !applied {
				c.Fail(http.StatusBadGateway, rmsg)
				return
			}
			invalidateCache(false)
			msg := c.M("Rechargé sans redémarrage.", "Reloaded without a restart.")
			if restarted {
				msg = c.M("Configuration appliquée (redémarrage automatique).", "Configuration applied (automatic restart).")
			}
			c.JSON(J{"ok": true, "restarted": restarted, "msg": msg})
			return
		}
		if inst.Source == "docker" {
			if action != "start" && action != "stop" && action != "restart" {
				c.Fail(http.StatusBadRequest, c.M(fmt.Sprintf("Action '%s' non supportée pour les containers Docker (start/stop/restart uniquement)", action),
					fmt.Sprintf("Action '%s' not supported for Docker containers (start/stop/restart only)", action)))
				return
			}
			st, _ := dockerAPI("POST", "/containers/"+inst.ContainerName+"/"+action, nil)
			ok := st == 200 || st == 204 || st == 304
			invalidateCache(false)
			msg := "OK"
			if !ok {
				msg = c.M(fmt.Sprintf("Erreur Docker (HTTP %d)", st), fmt.Sprintf("Docker error (HTTP %d)", st))
			}
			c.JSON(J{"ok": ok, "msg": msg})
			return
		}
		switch action {
		case "start", "stop", "restart", "reload", "enable", "disable":
		default:
			c.Fail(http.StatusBadRequest, c.M("Action invalide", "Invalid action"))
			return
		}
		ok, msg := c.Lang.serviceAction(inst.Service, action)
		invalidateCache(false)
		if msg == "" {
			msg = action + " OK"
			if !ok {
				msg = action + " FAILED"
			}
		}
		c.JSON(J{"ok": ok, "msg": msg})
	}))

	// Ce que la suppression d'un conteneur emporterait (affiché dans la confirmation).
	route("GET /api/instance/{iid}/delete-info", "api_instance_delete_info", perm(P("instances.delete"), func(c *Ctx) {
		iid := c.Param("iid")
		detectFrp(false)
		inst := getInstance(iid)
		if inst == nil {
			c.unknownInstance(iid)
			return
		}
		if inst.Source != "docker" {
			c.JSON(J{"ok": true, "image": nil, "config_path": nil})
			return
		}
		st, data := dockerAPI("GET", "/containers/"+inst.ContainerName+"/json", nil)
		ins, ok := data.(map[string]any)
		if st != 200 || !ok {
			c.Fail(http.StatusNotFound, c.M(fmt.Sprintf("Conteneur introuvable (HTTP %d)", st), fmt.Sprintf("Container not found (HTTP %d)", st)))
			return
		}
		image := str(mapv(ins, "Config"), "Image", "")
		if image == "" {
			image = inst.Image
		}
		c.JSON(J{"ok": true, "image": image, "config_path": nullable(dockerMountedConfig(ins, inst.Type))})
	}))

	route("DELETE /api/instance/{iid}", "api_instance_delete", perm(P("instances.delete"), deleteInstance))
	route("POST /api/instance/reinstall/{bin}", "api_instance_reinstall", perm(P("updates.install"), reinstallInstance))

	route("GET /api/config/{iid}", "api_config_get", perm(P("config.read"), func(c *Ctx) {
		detectFrp(false)
		inst := getInstance(c.Param("iid"))
		if inst == nil {
			c.Fail(http.StatusNotFound, c.M("Instance inconnue", "Unknown instance"))
			return
		}
		if inst.Source == "docker" {
			if content, ok := dockerFrpcConfig(inst.ContainerName); ok && content != "" {
				c.JSON(J{"ok": true, "content": content, "exists": true, "docker": true})
				return
			}
			c.JSON(J{"ok": true, "content": defaultConfigs[inst.Type], "exists": false, "docker": true,
				"msg": c.M("Config non trouvée — assurez-vous que le volume /etc/frp est monté.", "Config not found: make sure the /etc/frp volume is mounted.")})
			return
		}
		b, err := os.ReadFile(inst.Config)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				c.JSON(J{"ok": true, "content": defaultConfigs[inst.Type], "exists": false})
				return
			}
			c.Fail(http.StatusInternalServerError, err.Error())
			return
		}
		c.JSON(J{"ok": true, "content": validUTF8(string(b)), "exists": true})
	}))

	// État des proxys d'un frpc (adresse publique attribuée par frps), lu sur
	// son API d'administration : rien si [webServer] n'est pas configuré.
	route("GET /api/instance/{iid}/proxies", "api_instance_proxies", perm(P("config.read"), func(c *Ctx) {
		detectFrp(false)
		inst := getInstance(c.Param("iid"))
		if inst == nil || inst.Type != "frpc" {
			c.Fail(http.StatusNotFound, c.M("Instance inconnue", "Unknown instance"))
			return
		}
		var content string
		if inst.Source == "docker" {
			content, _ = dockerFrpcConfig(inst.ContainerName)
		} else if b, err := os.ReadFile(inst.Config); err == nil {
			content = string(b)
		}
		proxies, admin, err := frpcProxyStatus(content)
		res := J{"ok": true, "admin": admin, "reachable": admin && err == nil, "proxies": proxies}
		if err != nil {
			res["error"] = short(err.Error(), 160)
		}
		c.JSON(res)
	}))

	// Clients connectés à chaque frps, et les ports que chacun héberge
	// Clients connected to each frps, and the ports each one hosts
	route("GET /api/clients", "api_clients", perm(P("ports.view"), func(c *Ctx) {
		detectFrp(false)
		allowed := userInstances(c.currentUser())
		out := []J{}
		// Une seule lecture de ss pour tous les frps de la page.
		// A single ss read for every frps on the page.
		sockets, qualityOK := tcpSocketInfos()
		for _, inst := range frpsInstances() {
			if allowed != nil && !allowed[inst.ID] {
				continue
			}
			entry := J{"iid": inst.ID, "reachable": false, "error": "", "needs_dashboard": false, "quality": false, "clients": []frpsClient{}}
			text, ok := frpsConfigText(inst)
			var conf map[string]any
			if !ok || toml.Unmarshal([]byte(text), &conf) != nil || conf == nil {
				entry["error"] = c.M("Configuration illisible.", "Unreadable configuration.")
				out = append(out, entry)
				continue
			}
			// Conteneur : son 127.0.0.1 n'est pas celui du panel, on vise son
			// adresse sur le réseau Docker.
			// Container: its 127.0.0.1 is not the panel's, so aim at its Docker
			// network address.
			if reach := frpsAPIAddr(inst); reach != "" {
				if ws := mapv(conf, "webServer"); len(ws) > 0 {
					ws["addr"] = reach
				}
			}
			clients, err := frpsClients(conf)
			if err != nil {
				if errors.Is(err, errNoDashboard) {
					entry["needs_dashboard"] = true
					entry["error"] = c.M("Tableau de bord frps désactivé : ajoutez un bloc [webServer] à sa configuration pour voir ses clients.",
						"frps dashboard disabled: add a [webServer] block to its configuration to see its clients.")
				} else {
					entry["error"] = c.M("API du tableau de bord frps injoignable : ", "frps dashboard API unreachable: ") + short(err.Error(), 160)
				}
				out = append(out, entry)
				continue
			}
			entry["reachable"] = true
			if qualityOK {
				attachClientQuality(clients, frpsConfigBindPort(conf), sockets)
				entry["quality"] = true
			}
			entry["clients"] = clients
			out = append(out, entry)
		}
		c.JSON(J{"ok": true, "frps": out})
	}))

	// Active, à la demande, le tableau de bord de frps (mot de passe tiré au
	// hasard) : la page Clients y lit les clients connectés. Pour un conteneur,
	// le bloc écoute sur son réseau Docker (le panel n'atteint pas son 127.0.0.1).
	// frps ne relit pas sa config à chaud : le panel le redémarre automatiquement
	// pour l'appliquer.
	// Turns on frps's dashboard on demand (random password): the Clients page
	// reads connected clients from it. For a container, the block listens on its
	// Docker network (the panel cannot reach its 127.0.0.1). frps does not reread
	// its config live: the panel restarts it automatically to apply it.
	route("POST /api/clients/dashboard/{iid}", "api_clients_dashboard", perm(P("config.write"), func(c *Ctx) {
		detectFrp(false)
		inst := getInstance(c.Param("iid"))
		if inst == nil || inst.Type != "frps" {
			c.Fail(http.StatusNotFound, c.M("Instance inconnue", "Unknown instance"))
			return
		}
		text, ok := frpsConfigText(inst)
		if !ok {
			c.Fail(http.StatusBadRequest, c.M("Configuration illisible ou introuvable : ", "Unreadable or missing configuration: ")+inst.ID)
			return
		}
		docker := inst.Source == "docker"
		cfgPath := frpsConfigPath(inst)
		if docker && cfgPath == "" {
			c.Fail(http.StatusBadRequest, c.M("Aucun fichier de configuration monté pour ce conteneur : montez frps.toml pour que le panel puisse l’écrire.",
				"No mounted configuration file for this container: mount frps.toml so the panel can write it."))
			return
		}
		// Un conteneur en réseau Docker n'est joignable qu'à sa propre adresse
		// A container on a Docker network is only reachable at its own address
		listen := "127.0.0.1"
		if docker && inst.NetworkMode != "host" && inst.NetworkMode != "" {
			listen = "0.0.0.0"
		}
		port := freeFrpsDashboardPort(frpsConfigPath(inst))
		content, changed, err := enableFrpsDashboard(c.Lang, text, port, listen)
		if err != nil {
			c.Fail(http.StatusBadRequest, c.M("Config illisible : ", "Unreadable config: ")+err.Error())
			return
		}
		if !changed {
			c.JSON(J{"ok": true, "changed": false})
			return
		}
		var done bool
		var msg string
		status := http.StatusOK
		if docker {
			done = hostWriteFile(cfgPath, content, 0o600)
			msg = c.M("Sauvegardé : "+cfgPath, "Saved: "+cfgPath)
			if !done {
				msg, status = c.M("Erreur écriture : "+cfgPath, "Write error: "+cfgPath), http.StatusInternalServerError
			}
		} else {
			done, msg, status = c.Lang.writeInstanceConfig(inst, content)
		}
		applied, restarted, note := false, false, ""
		if done {
			applied, restarted, note = c.Lang.applyConfig(inst, text, content)
			invalidateCache(true)
		}
		res := J{"ok": done, "changed": done, "port": port, "addr": listen, "msg": msg}
		if done {
			res["applied"], res["restarted"], res["note"] = applied, restarted, note
		}
		c.JSON(res, status)
	}))

	// Active, à la demande, l'API d'administration de frpc (127.0.0.1, mot de
	// passe tiré au hasard) pour lire les ports attribués par frps ; prise en
	// compte au prochain redémarrage de frpc.
	route("POST /api/instance/{iid}/proxies/admin", "api_instance_admin", perm(P("config.write"), func(c *Ctx) {
		detectFrp(false)
		inst := getInstance(c.Param("iid"))
		if inst == nil || inst.Type != "frpc" {
			c.Fail(http.StatusNotFound, c.M("Instance inconnue", "Unknown instance"))
			return
		}
		if inst.Source == "docker" {
			c.Fail(http.StatusBadRequest, c.M("Pas pour un conteneur : le panel ne joint pas son 127.0.0.1",
				"Not for a container: the panel cannot reach its 127.0.0.1"))
			return
		}
		b, err := os.ReadFile(inst.Config)
		if err != nil {
			c.Fail(http.StatusInternalServerError, err.Error())
			return
		}
		before := string(b)
		content, changed, err := c.Lang.enableFrpcAdmin(before, freeAdminPort(inst.Config))
		if err != nil {
			c.Fail(http.StatusBadRequest, c.M("Config illisible : ", "Unreadable config: ")+err.Error())
			return
		}
		if !changed {
			c.JSON(J{"ok": true, "changed": false})
			return
		}
		done, msg, status := c.Lang.writeInstanceConfig(inst, content)
		applied, restarted, note := false, false, ""
		if done {
			applied, restarted, note = c.Lang.applyConfig(inst, before, content)
			invalidateCache(true)
		}
		c.JSON(J{"ok": done, "changed": done, "applied": applied, "restarted": restarted, "note": note, "msg": msg}, status)
	}))

	route("POST /api/config/{iid}", "api_config_save", perm(P("config.write"), func(c *Ctx) {
		iid := c.Param("iid")
		detectFrp(false)
		inst := getInstance(iid)
		if inst == nil {
			c.Fail(http.StatusNotFound, c.M("Instance inconnue", "Unknown instance"))
			return
		}
		raw, ok := c.Body()["content"]
		content := ""
		if ok {
			s, isStr := raw.(string)
			if !isStr {
				c.Fail(http.StatusBadRequest, c.M("Contenu invalide", "Invalid content"))
				return
			}
			content = s
		}
		// Config d'avant l'écriture : sert à savoir si frpc peut l'appliquer à chaud
		// Previous config: tells whether frpc can apply the new one live
		before := ""
		if inst.Config != "" {
			if b, err := os.ReadFile(inst.Config); err == nil {
				before = string(b)
			}
		}
		done, msg, status := c.Lang.writeInstanceConfig(inst, content)
		applied, restarted, note := false, false, ""
		if done {
			applied, restarted, note = c.Lang.applyConfig(inst, before, content)
		}
		if done {
			invalidateCache(true) // serverAddr, fichier créé…
			webhookEmitInstance("config.saved", [2]string{"Configuration de " + iid + " modifiée", "Configuration of " + iid + " changed"},
				[2]string{"La configuration a été enregistrée depuis le panel.", "The configuration was saved from the panel."}, iid, iid)
		}
		c.JSON(J{"ok": done, "applied": applied, "restarted": restarted, "note": note, "msg": msg}, status)
	}))

	route("GET /api/logs/{iid}", "api_logs", perm(P("logs.view"), func(c *Ctx) {
		detectFrp(false)
		inst := getInstance(c.Param("iid"))
		if inst == nil {
			c.JSON(J{"ok": false}, http.StatusNotFound)
			return
		}
		if inst.Source == "docker" {
			content := dockerLogsRaw(inst.ContainerName, 200)
			if content == "" {
				// Repli : l'id du conteneur
				if st, data := dockerAPI("GET", "/containers/"+inst.ContainerName+"/json", nil); st == 200 {
					if obj, ok := data.(map[string]any); ok {
						id := str(obj, "Id", "")
						if len(id) > 12 {
							id = id[:12]
						}
						content = dockerLogsRaw(id, 200)
					}
				}
			}
			if content == "" {
				content = c.M("(aucun log disponible)", "(no logs available)")
			}
			c.JSON(J{"ok": true, "content": content})
			return
		}
		if c.Query("source") == "file" {
			logPath, allowed := safeLogPath(inst.Log)
			if !allowed {
				c.JSON(J{"ok": true, "content": c.M("[frp-manager] fichier de log hors du dossier autorisé", "[frp-manager] log file outside the allowed directory")})
				return
			}
			// runHost : en mode Docker, le fichier de log est sur l'hôte
			ok, out, e := runHost([]string{"tail", "-n200", logPath}, 15*time.Second, nil)
			if !ok {
				out = e
				if out == "" {
					out = c.M("Fichier illisible : "+logPath, "Unreadable file: "+logPath)
				}
			}
			c.JSON(J{"ok": true, "content": validUTF8(out)})
			return
		}
		if inst.Source == "standalone" {
			// Pas de journal systemd : la sortie du programme lancé par le panel
			// No systemd journal: the output of the program run by the panel
			c.JSON(J{"ok": true, "content": c.Lang.standaloneConsole(inst.ID, 200)})
			return
		}
		if !validServiceName(inst.Service) {
			c.Fail(http.StatusBadRequest, c.M("Nom de service refusé", "Service name rejected"))
			return
		}
		ok, out, e := runCmd([]string{"journalctl", "-u", inst.Service, "-n200", "--no-pager", "-o", "short-iso"})
		if !ok {
			out = e
		}
		c.JSON(J{"ok": true, "content": validUTF8(out)})
	}))

	// Journal en direct en SSE : repli quand le WebSocket n'est pas disponible.
	route("GET /api/logs/stream/{iid}", "api_logs_stream", perm(P("logs.view"), func(c *Ctx) {
		detectFrp(false)
		inst := getInstance(c.Param("iid"))
		if inst == nil {
			c.Fail(http.StatusNotFound, "Instance inconnue")
			return
		}
		source, history := liveLogParams(c)
		ctx, cancel := context.WithCancel(c.R.Context())
		defer cancel()
		lines := liveLogLines(ctx, c.Lang, inst, source, history)
		h := c.W.Header()
		h.Set("Content-Type", "text/event-stream; charset=utf-8")
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Accel-Buffering", "no")
		c.W.WriteHeader(http.StatusOK)
		c.W.Flush()
		keep := time.NewTicker(keepaliveInterval)
		defer keep.Stop()
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					return
				}
				if _, err := fmt.Fprintf(c.W, "data: %s\n\n", line); err != nil {
					return
				}
				c.W.Flush()
				keep.Reset(keepaliveInterval)
			case <-keep.C:
				// Commentaire SSE, ignoré par le navigateur
				if _, err := c.W.Write([]byte(": keepalive\n\n")); err != nil {
					return
				}
				c.W.Flush()
			case <-ctx.Done():
				return
			}
		}
	}))

	route("GET /ws/status", "ws_status", wsStatus)
	route("GET /ws/logs/{iid}", "ws_logs", wsLogs)

	route("GET /api/manager/config", "api_manager_config_get", perm(P("settings.manage"), func(c *Ctx) {
		safe := J{}
		for k, v := range cfg() {
			switch k {
			// Profils de serveur retirés de l'interface : la clé reste masquée
			// tant qu'une configuration en garde encore (fichier non réécrit).
			// Server profiles removed from the interface: the key stays hidden
			// while a configuration still holds it (file not rewritten).
			case "password_hash", "secret_key", "setup_token", "webhooks", "users", "oidc", "firewall", ownerPasskeysKey, "sessions", removedServerProfilesKey:
			default:
				safe[k] = v
			}
		}
		safe["is_owner"] = c.currentUser()["id"] == ownerID
		safe["has_password"] = !needsSetup()
		// FRP_MANAGER_HOST (docker-compose.yml) donne l'adresse d'écoute réelle,
		// même quand bind_host garde l'ancienne valeur du fichier.
		// FRP_MANAGER_HOST (docker-compose.yml) gives the real listening
		// address, even when bind_host keeps the file's older value.
		if h := strings.TrimSpace(os.Getenv("FRP_MANAGER_HOST")); h != "" {
			safe["bind_host"] = h
			safe["bind_host_env"] = true
		}
		// Contenu exact des statistiques anonymes, montré avant de les activer
		// Exact content of the anonymous statistics, shown before turning them on
		safe["anonymous_stats_payload"] = statsPayload()
		// Proxy inverse absent de trusted_proxies : le panel voit l'adresse du
		// proxy pour tous les visiteurs, et le verrouillage des tentatives les
		// frappe tous ensemble. L'interface avertit et indique le fichier à
		// corriger.
		// Reverse proxy missing from trusted_proxies: the panel sees the proxy's
		// address for every visitor, and the attempt lockout hits them all at
		// once. The interface warns and points at the file to fix.
		safe["forwarded_for_ignored"] = forwardedForIgnored(c.R)
		safe["config_path"] = mgrConfFile
		c.JSON(J{"ok": true, "config": safe})
	}))

	route("POST /api/manager/config", "api_manager_config_set", perm(P("settings.manage"), func(c *Ctx) {
		data := c.Body()
		patch := Cfg{}
		_, hasUser := data["username"]
		if (hasUser || truthy(data["new_password"])) && c.currentUser()["id"] != ownerID {
			c.forbidden(c.M("Seul le propriétaire change ses identifiants ici.", "Only the owner changes their credentials here."))
			return
		}
		if hasUser {
			user := strings.TrimSpace(pyStr(data["username"]))
			if user == "" || !usernameRe.MatchString(user) || len([]rune(user)) > 64 {
				c.invalidUsername()
				return
			}
			if nameTaken(user, ownerID) {
				c.Fail(http.StatusConflict, c.M("Cet identifiant est déjà pris.", "This username is already taken."))
				return
			}
			patch["username"] = user
		}
		if v, ok := data["bind_host"]; ok {
			host := strings.TrimSpace(pyStr(v))
			if _, err := netip.ParseAddr(host); err != nil {
				c.Fail(http.StatusBadRequest, c.M("Adresse d'écoute invalide (ex. 127.0.0.1, 0.0.0.0 ou ::).", "Invalid listening address (e.g. 127.0.0.1, 0.0.0.0 or ::)."))
				return
			}
			patch["bind_host"] = host
		}
		badRange := func() {
			c.Fail(http.StatusBadRequest, c.M("Port (1 à 65535) ou durée de session (5 min à 30 jours) invalide.",
				"Invalid port (1 to 65535) or session length (5 min to 30 days)."))
		}
		if v, ok := data["bind_port"]; ok {
			p, ok := pyInt(v)
			if !ok || p < 1 || p > 65535 {
				badRange()
				return
			}
			patch["bind_port"] = float64(p)
		}
		if v, ok := data["session_timeout"]; ok {
			s, ok := pyInt(v)
			if !ok || s < 300 || s > 30*86400 {
				badRange()
				return
			}
			patch["session_timeout"] = float64(s)
		}
		if v, ok := data["ssl_enabled"]; ok {
			patch["ssl_enabled"] = truthy(v)
		}
		if v, ok := data["hsts"]; ok {
			patch["hsts"] = truthy(v)
		}
		if v, ok := data["trusted_proxies"]; ok {
			raw := strings.TrimSpace(pyStr(v))
			for _, f := range proxyFields(raw) {
				if _, err := netip.ParsePrefix(f); err != nil {
					if _, err := netip.ParseAddr(f); err != nil {
						c.Fail(http.StatusBadRequest, c.M("Proxy de confiance invalide : adresse ou réseau attendu (ex. 10.0.0.0/8, 192.168.1.10).",
							"Invalid trusted proxy: address or network expected (e.g. 10.0.0.0/8, 192.168.1.10)."))
						return
					}
				}
			}
			patch["trusted_proxies"] = raw
		}
		// Ports HTTPS en reverse proxy avec certificats (voir sitecerts.go)
		// HTTPS ports as a reverse proxy with certificates (see sitecerts.go)
		if v, ok := data["https_proxy_cert"]; ok {
			patch["https_proxy_cert"] = truthy(v)
		}
		if v, ok := data["https_proxy_cert_mode"]; ok {
			m := strings.TrimSpace(pyStr(v))
			if m != "https2http" && m != "https2https" {
				c.Fail(http.StatusBadRequest, c.M("Mode invalide : https2http ou https2https attendu.",
					"Invalid mode: https2http or https2https expected."))
				return
			}
			patch["https_proxy_cert_mode"] = m
		}
		if v, ok := data["https_proxy_cert_id"]; ok {
			id := strings.TrimSpace(pyStr(v))
			if id != "" && !siteCertExists(id) {
				c.Fail(http.StatusBadRequest, c.M("Certificat introuvable : importez-le dans Réglages → Proxy inverse HTTPS.",
					"Certificate not found: import it in Settings → HTTPS reverse proxy."))
				return
			}
			patch["https_proxy_cert_id"] = id
		}
		if v, ok := data["download_mirrors"]; ok {
			patch["download_mirrors"] = truthy(v)
		}
		// Sommes épinglées : une faute de copie est refusée, sinon elle
		// désactiverait silencieusement les miroirs pour cette version.
		// Pinned sums: a copy/paste mistake is rejected, otherwise it would
		// silently disable mirrors for that version.
		if v, ok := data["frp_checksums"]; ok {
			text, valid := normalizeFrpChecksums(pyStr(v))
			if !valid {
				c.Fail(http.StatusBadRequest, c.M("Sommes de contrôle invalides : une ligne par fichier, au format « empreinte SHA-256 (64 caractères hexadécimaux)  nom_du_fichier ».",
					"Invalid checksums: one line per file, in the format “SHA-256 digest (64 hex characters)  file_name”."))
				return
			}
			patch["frp_checksums"] = text
		}
		if v, ok := data["anonymous_stats"]; ok {
			patch["anonymous_stats"] = truthy(v)
		}
		newPw := truthy(data["new_password"])
		if newPw {
			pw := pyStr(data["new_password"])
			if p := c.Lang.passwordProblem(pw); p != "" {
				c.Fail(http.StatusBadRequest, p)
				return
			}
			patch["password_hash"] = hashPassword(pw)
		}
		if _, err := cfgUpdate(patch); err != nil {
			c.Fail(http.StatusInternalServerError, err.Error())
			return
		}
		if newPw {
			c.startSession(ownerID) // cette session reste ouverte, les autres sont déconnectées
			c.closeOtherSessions(ownerID)
		}
		if truthy(patch["anonymous_stats"]) {
			// Premier signal tout de suite, sans attendre la boucle horaire
			// First ping right away, without waiting for the hourly loop
			go sendStats()
		}
		msg := c.M("Sauvegardé. Redémarrez frp-manager pour appliquer bind_host/port.",
			"Saved. Restart frp-manager to apply bind_host/port.")
		if strings.TrimSpace(os.Getenv("FRP_MANAGER_HOST")) != "" {
			msg = c.M("Adresse enregistrée, mais FRP_MANAGER_HOST (docker-compose.yml) prend le dessus jusqu'à sa suppression.",
				"Address saved, but FRP_MANAGER_HOST (docker-compose.yml) takes precedence until it is removed.")
		}
		c.JSON(J{"ok": true, "msg": msg})
	}))

	route("GET /api/nicknames", "api_nicknames_get", perm(P("instances.view"), func(c *Ctx) {
		c.JSON(J{"ok": true, "nicknames": filterInstances(nicknames(), c.currentUser())})
	}))

	route("POST /api/nickname/{iid}", "api_nickname_set", perm(P("instances.control"), func(c *Ctx) {
		iid := c.Param("iid")
		if !validInstanceID(iid) {
			c.Fail(http.StatusBadRequest, c.M("Instance invalide", "Invalid instance"))
			return
		}
		nick := truncRunes(strings.TrimSpace(pyStrDefault(c.Body(), "nickname")), 64)
		cfgMu.Lock()
		nicks := copyCfg(nicknames())
		if nick != "" {
			nicks[iid] = nick
		} else {
			delete(nicks, iid)
		}
		_, err := cfgUpdateLocked(Cfg{"nicknames": nicks})
		cfgMu.Unlock()
		if err != nil {
			c.Fail(http.StatusInternalServerError, err.Error())
			return
		}
		c.JSON(J{"ok": true, "msg": c.M("Surnom mis à jour", "Nickname updated")})
	}))

	route("GET /api/ports", "api_ports", perm(P("ports.view"), func(c *Ctx) {
		var ports []J
		insts := detectFrp(false)
		for _, iid := range sortedKeys(insts) {
			inst := insts[iid]
			typ, _ := inst["type"].(string)
			if inst["source"] != "docker" {
				cfgPath, _ := inst["config_path"].(string)
				if cfgPath == "" || inst["config_exists"] != true {
					continue
				}
				b, err := os.ReadFile(cfgPath)
				if err != nil {
					continue
				}
				for _, p := range extractPortsFromConfig(string(b), typ) {
					p["iid"], p["type"], p["service"] = iid, typ, inst["service"]
					ports = append(ports, p)
				}
			} else if typ == "frpc" {
				name, _ := inst["container_name"].(string)
				if name == "" {
					name = iid
				}
				if content, ok := dockerFrpcConfig(name); ok && content != "" {
					for _, p := range extractPortsFromConfig(content, "frpc") {
						p["iid"], p["type"], p["service"], p["source"] = iid, "frpc", name, "docker"
						ports = append(ports, p)
					}
				}
			}
		}
		ufwOK, allowed := ufwAllowedPorts()
		for _, p := range ports {
			port, proto := p["port"].(int), p["proto"].(string)
			p["ufw_allowed"] = allowed[fmt.Sprintf("%d/%s", port, proto)] || allowed[fmt.Sprintf("%d/any", port)]
		}
		if ports == nil {
			ports = []J{}
		}
		c.JSON(J{"ok": true, "ports": c.Lang.withPortLabels(ports), "ufw_available": ufwOK})
	}))

	route("POST /api/ports/open", "api_ports_open", perm(P("ports.manage"), func(c *Ctx) {
		data := c.Body()
		var raw any = json.Number("0")
		if v, ok := data["port"]; ok {
			raw = v
		}
		port, ok := pyInt(raw)
		if !ok || port < 1 || port > 65535 {
			c.Fail(http.StatusBadRequest, c.M("Port invalide", "Invalid port"))
			return
		}
		proto := "tcp"
		if v, ok := data["proto"].(string); ok {
			proto = strings.ToLower(v)
		}
		if proto != "tcp" && proto != "udp" {
			proto = "tcp"
		}
		done, out, e := runCmd([]string{"ufw", "allow", fmt.Sprintf("%d/%s", port, proto)})
		msg := strings.TrimSpace(out)
		if msg == "" {
			msg = strings.TrimSpace(e)
		}
		if msg == "" {
			msg = fmt.Sprintf("Port %d/%s ", port, proto) + map[bool]string{true: c.M("ouvert", "opened"), false: c.M("erreur", "error")}[done]
		}
		c.JSON(J{"ok": done, "msg": msg})
	}))
}

// frpInstalledVersion : state.json, sinon « frps --version » ou « frpc --version ».
func frpInstalledVersion() any {
	if standalone {
		// Version du programme réellement lancé : celle de l'image peut avoir
		// changé depuis la dernière mise à jour faite depuis le panel
		// Version of the program actually run: the image's one may have changed
		// since the last update made from the panel
		for _, name := range frpBinaries {
			if v := semverOf(readVersion(findBinary(name))); v != "" {
				return v
			}
		}
		return nil
	}
	st := loadState()
	if v := st["installed_version"]; truthy(v) {
		return v
	}
	re := regexp.MustCompile(`(\d+\.\d+\.\d+)`)
	for _, name := range frpBinaries {
		for _, d := range binarySearchPaths {
			b := filepath.Join(d, binFile(name))
			if !isExecutable(b) {
				continue
			}
			if ok, out, _ := runCmd([]string{b, "--version"}); ok && strings.TrimSpace(out) != "" {
				if m := re.FindString(out); m != "" {
					st["installed_version"] = m
					saveState(st)
					return m
				}
			}
		}
	}
	return nil
}

// ── Suppression d'une instance ──────────────────────────────────────────────

// Seules les unités créées par l'admin sont supprimées ; celles d'un paquet
// (/usr/lib, /lib) seraient réinstallées à la prochaine mise à jour.
var unitDir = "/etc/systemd/system/"

// systemdAvailable : le panel peut créer des unités systemd sur cette machine.
// Faux sous Windows (session de test), où /etc/systemd/system ne serait lu par
// personne : les services frp ne peuvent pas y être créés.
// systemdAvailable: the panel can create systemd units on this machine. False
// under Windows (test session), where /etc/systemd/system would be read by
// nobody: frp services cannot be created there.
func systemdAvailable() bool {
	if dockerEnv {
		return true // Docker : systemctl passe par nsenter vers l'hôte / via nsenter to the host
	}
	return fileExists("/run/systemd/system")
}

var configSuffixes = []string{".toml", ".ini", ".yaml", ".yml"}

func hasConfigSuffix(name string) bool {
	for _, s := range configSuffixes {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

// forgetInstance oublie le surnom d'une instance supprimée ; une config
// conservée est écartée de la détection.
func forgetInstance(iid, keptConfig string) {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	nicks := copyCfg(nicknames())
	_, changed := nicks[iid]
	delete(nicks, iid)
	dismissed := toAnyList(stringList(cfg()["dismissed_configs"]))
	if keptConfig != "" {
		found := false
		for _, d := range dismissed {
			if d == keptConfig {
				found = true
			}
		}
		if !found {
			dismissed = append(dismissed, keptConfig)
			changed = true
		}
	}
	if changed {
		cfgUpdateLocked(Cfg{"nicknames": nicks, "dismissed_configs": dismissed})
	}
}

type dockerMount struct{ src, dest string }

// dockerMountedConfig : chemin HÔTE du fichier de config monté dans un
// conteneur, ou "". Strict : il sert à supprimer le fichier.
func dockerMountedConfig(inspect map[string]any, binType string) string {
	var mounts []dockerMount
	for _, item := range listv(inspect, "Mounts") {
		m, _ := item.(map[string]any)
		if str(m, "Type", "") == "bind" && str(m, "Source", "") != "" && str(m, "Destination", "") != "" {
			mounts = append(mounts, dockerMount{str(m, "Source", ""), str(m, "Destination", "")})
		}
	}
	// 1. Le -c/--config du conteneur, traduit via ses montages
	args := append(stringList(mapv(inspect, "Config")["Cmd"]), stringList(inspect["Args"])...)
	sorted := append([]dockerMount(nil), mounts...)
	sort.SliceStable(sorted, func(i, j int) bool { return len(sorted[i].dest) > len(sorted[j].dest) })
	for i, arg := range args {
		target := ""
		if (arg == "-c" || arg == "--config") && i+1 < len(args) {
			target = args[i+1]
		} else if strings.HasPrefix(arg, "--config=") {
			target = strings.SplitN(arg, "=", 2)[1]
		}
		if target == "" {
			continue
		}
		for _, m := range sorted {
			dest := strings.TrimRight(m.dest, "/")
			if target == dest {
				return m.src
			}
			if strings.HasPrefix(target, dest+"/") {
				return strings.TrimRight(m.src, "/") + target[len(dest):]
			}
		}
	}
	// 2. Un fichier monté seul, au nom du type (frpc.toml, frps.ini…)
	for _, m := range mounts {
		name := strings.ToLower(path.Base(m.src))
		if strings.HasPrefix(name, binType) && hasConfigSuffix(name) {
			return m.src
		}
	}
	return ""
}

// configUsers : autres instances frp qui utilisent ce fichier de config.
func configUsers(p, exceptIID string) []string {
	var users []string
	insts := instancesSnapshot()
	for _, o := range sortedKeys(insts) {
		other := insts[o]
		if o == exceptIID {
			continue
		}
		if other.Source == "docker" {
			st, data := dockerAPI("GET", "/containers/"+other.ContainerName+"/json", nil)
			if ins, ok := data.(map[string]any); st == 200 && ok && dockerMountedConfig(ins, other.Type) == p {
				users = append(users, o)
			}
		} else if other.Config != "" && other.Config == p {
			users = append(users, o)
		}
	}
	return users
}

func (l Lang) deleteContainer(iid string, inst *Instance, deleteImage, deleteConfig bool) (bool, string, int) {
	container := inst.ContainerName
	st, data := dockerAPI("GET", "/containers/"+container+"/json", nil)
	ins, ok := data.(map[string]any)
	if st != 200 || !ok {
		return false, l.M(fmt.Sprintf("Conteneur introuvable (HTTP %d)", st), fmt.Sprintf("Container not found (HTTP %d)", st)), 404
	}
	imageID := str(ins, "Image", "")
	imageName := str(mapv(ins, "Config"), "Image", "")
	if imageName == "" {
		imageName = imageID
	}
	conf := ""
	if deleteConfig {
		conf = dockerMountedConfig(ins, inst.Type)
		if conf == "" {
			return false, l.M("Aucun fichier de configuration monté n'a été trouvé pour ce conteneur.",
				"No mounted configuration file was found for this container."), 400
		}
		if shared := configUsers(conf, iid); len(shared) > 0 {
			list := strings.Join(shared, ", ")
			return false, l.M(conf+" est aussi utilisé par "+list+" : rien n'a été supprimé.", conf+" is also used by "+list+": nothing was deleted."), 400
		}
	}
	status, resp := dockerAPI("DELETE", "/containers/"+container+"?force=true", nil)
	if status != 204 && status != 404 {
		detail := ""
		if obj, ok := resp.(map[string]any); ok {
			detail = str(obj, "message", "")
		} else if s, ok := resp.(string); ok {
			detail = s
		}
		return false, strings.TrimSpace(l.M(fmt.Sprintf("Erreur Docker (HTTP %d) : %s", status, detail),
			fmt.Sprintf("Docker error (HTTP %d): %s", status, detail))), 500
	}
	done := []string{l.M("conteneur "+container, "container "+container)}
	var notes []string
	if deleteImage && imageID != "" {
		status, _ := dockerAPI("DELETE", "/images/"+imageID, nil, 60*time.Second)
		switch {
		case status == 200:
			done = append(done, "image "+imageName)
		case status == 409:
			notes = append(notes, l.M("image "+imageName+" conservée : un autre conteneur l'utilise", "image "+imageName+" kept: another container uses it"))
		case status != 404:
			notes = append(notes, l.M(fmt.Sprintf("image %s non supprimée (HTTP %d)", imageName, status), fmt.Sprintf("image %s not deleted (HTTP %d)", imageName, status)))
		}
	}
	if conf != "" {
		if hostRemoveFile(conf) {
			done = append(done, conf)
		} else {
			notes = append(notes, l.M("impossible de supprimer "+conf, "could not delete "+conf))
		}
	}
	msg := l.M("Supprimé : "+strings.Join(done, ", "), "Deleted: "+strings.Join(done, ", "))
	if len(notes) > 0 {
		msg += " — " + strings.Join(notes, " ; ")
	}
	return true, msg, 200
}

func deleteInstance(c *Ctx) {
	iid := c.Param("iid")
	detectFrp(true)
	inst := getInstance(iid)
	if inst == nil {
		c.unknownInstance(iid)
		return
	}
	opts := c.Body()
	deleteConfig := truthy(opts["delete_config"])
	if inst.Source == "docker" {
		ok, msg, code := c.Lang.deleteContainer(iid, inst, truthy(opts["delete_image"]), deleteConfig)
		invalidateCache(true)
		if ok {
			forgetInstance(iid, "")
		}
		c.JSON(J{"ok": ok, "msg": msg}, code)
		return
	}
	if inst.Source == "standalone" {
		// Arrêté et retiré du démarrage automatique ; pas d'unité à supprimer
		// Stopped and removed from automatic start; no unit to delete
		standaloneForget(iid)
	}
	unit := inst.Service + ".service"
	_, fragment, _ := runCmd([]string{"systemctl", "show", unit, "--property=FragmentPath", "--value"})
	if fragment = strings.TrimSpace(fragment); fragment != "" {
		fragment = path.Clean(fragment)
	}
	if !validServiceName(inst.Service) {
		c.Fail(http.StatusBadRequest, c.M("Nom de service refusé", "Service name rejected"))
		return
	}
	if fragment != "" && !strings.HasPrefix(fragment, unitDir) {
		c.Fail(http.StatusBadRequest, c.M(fragment+" appartient à un paquet système : supprimez-le avec le gestionnaire de paquets.",
			fragment+" belongs to a system package: remove it with the package manager."))
		return
	}
	conf := inst.Config
	if conf != "" && deleteConfig {
		if shared := configUsers(conf, iid); len(shared) > 0 {
			list := strings.Join(shared, ", ")
			c.Fail(http.StatusBadRequest, c.M(conf+" est aussi utilisé par "+list+" : il n'a pas été supprimé.", conf+" is also used by "+list+": it was not deleted."))
			return
		}
	}
	var done []string
	if fragment != "" {
		runCmd([]string{"systemctl", "disable", "--now", unit}, 30*time.Second)
		if !hostRemoveFile(fragment) {
			invalidateCache(true)
			c.Fail(http.StatusInternalServerError, c.M("Service arrêté, mais impossible de supprimer "+fragment, "Service stopped, but "+fragment+" could not be deleted"))
			return
		}
		runHost([]string{"rm", "-rf", unitDir + unit + ".d"}, 15*time.Second, nil)
		runCmd([]string{"systemctl", "daemon-reload"})
		runCmd([]string{"systemctl", "reset-failed", unit})
		done = append(done, "service "+unit)
	}
	if deleteConfig && conf != "" && fileExists(conf) {
		if err := os.Remove(conf); err != nil {
			invalidateCache(true)
			c.Fail(http.StatusInternalServerError, c.M("Service supprimé, mais pas "+conf+" : "+err.Error(), "Service deleted, but not "+conf+": "+err.Error()))
			return
		}
		done = append(done, conf)
	}
	kept := ""
	if conf != "" && fileExists(conf) {
		kept = conf
	}
	if kept != "" && len(done) == 0 {
		done = append(done, c.M(iid+" retiré du tableau de bord ("+kept+" conservé)", iid+" removed from the dashboard ("+kept+" kept)"))
	}
	forgetInstance(iid, kept)
	invalidateCache(true)
	list := strings.Join(done, ", ")
	c.JSON(J{"ok": true, "msg": c.M("Supprimé : "+list, "Deleted: "+list)})
}

// ── État des proxys d'un frpc ───────────────────────────────────────────────

// frpcProxyStatus interroge l'API d'administration de frpc ([webServer] de sa
// config TOML) → (état par nom de proxy, API configurée, erreur). remote_addr
// est l'adresse publique, port attribué par frps compris (remotePort = 0).
func frpcProxyStatus(content string) (map[string]J, bool, error) {
	var conf map[string]any
	if toml.Unmarshal([]byte(frpTOML(content)), &conf) != nil {
		return nil, false, nil
	}
	ws := mapv(conf, "webServer")
	port := tomlInt(ws["port"])
	if port == 0 {
		return nil, false, nil
	}
	addr := str(ws, "addr", "")
	if addr == "" || addr == "0.0.0.0" || addr == "::" {
		addr = "127.0.0.1"
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+urlHostPort(addr, port)+"/api/status", nil)
	if err != nil {
		// Adresse inutilisable : pas de panique
		// Unusable address: no panic
		return nil, true, err
	}
	if user := str(ws, "user", ""); user != "" {
		req.SetBasicAuth(user, str(ws, "password", ""))
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, true, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var byType map[string][]map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&byType); err != nil {
		return nil, true, err
	}
	out := map[string]J{}
	for _, list := range byType {
		for _, p := range list {
			if name := str(p, "name", ""); name != "" {
				out[name] = J{"status": str(p, "status", ""), "err": str(p, "err", ""), "remote_addr": str(p, "remote_addr", "")}
			}
		}
	}
	return out, true, nil
}

// enableFrpcAdmin ajoute à une config frpc un [webServer] local (clés à points,
// avant la première table pour rester au niveau racine). Rien à faire si un
// port est déjà configuré ; refus si [webServer] existe sans port.
// Le commentaire écrit au-dessus du bloc suit la langue l (celle de l'interface).
// The comment written above the block follows the l language (the interface's).
func (l Lang) enableFrpcAdmin(content string, port int) (string, bool, error) {
	var conf map[string]any
	if err := toml.Unmarshal([]byte(frpTOML(content)), &conf); err != nil {
		return "", false, err
	}
	if _, ok := conf["webServer"]; ok {
		if tomlInt(mapv(conf, "webServer")["port"]) != 0 {
			return content, false, nil
		}
		return "", false, errors.New(l.M("webServer sans port", "webServer without a port"))
	}
	block := fmt.Sprintf("# "+l.M("Tableau de bord local de frpc : FRP-Manager y lit les ports attribués par le serveur",
		"Local frpc dashboard: FRP-Manager reads the ports assigned by the server from it")+"\n"+
		"webServer.addr = \"127.0.0.1\"\nwebServer.port = %d\nwebServer.user = \"frp-manager\"\nwebServer.password = %q\n\n",
		port, tokenHex(16))
	lines := strings.SplitAfter(content, "\n")
	for i, line := range lines {
		// Avant la première table, ou avant la ligne « {{- range … }} » qui la
		// précède : dans la boucle, le bloc serait répété
		// Before the first table, or before the "{{- range … }}" line in front of
		// it: inside the loop, the block would be repeated
		if s := strings.TrimSpace(line); strings.HasPrefix(s, "[") || strings.HasPrefix(s, "{{") {
			return strings.Join(lines[:i], "") + block + strings.Join(lines[i:], ""), true, nil
		}
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if content != "" && !strings.HasSuffix(content, "\n\n") {
		content += "\n"
	}
	return content + strings.TrimSuffix(block, "\n"), true, nil
}

// freeAdminPort : port libre sur 127.0.0.1 à partir de 7400 (port par défaut
// de frpc), hors ceux des autres configs frpc, même arrêtées.
func freeAdminPort(self string) int {
	taken := map[int]bool{}
	for _, inst := range instancesSnapshot() {
		if inst.Type != "frpc" || inst.Config == "" || inst.Config == self {
			continue
		}
		var conf map[string]any
		if b, err := os.ReadFile(inst.Config); err == nil && toml.Unmarshal([]byte(frpTOML(string(b))), &conf) == nil {
			taken[tomlInt(mapv(conf, "webServer")["port"])] = true
		}
	}
	for p := 7400; p < 7500; p++ {
		if taken[p] {
			continue
		}
		if ln, err := net.Listen("tcp", netJoin("127.0.0.1", p)); err == nil {
			ln.Close()
			return p
		}
	}
	return 7400
}

// ── Réinstallation d'un service supprimé ────────────────────────────────────
// Recrée frps.service ou frpc.service comme install.sh, sur /etc/frp/<bin>.toml :
// la config conservée à la suppression, sinon celle par défaut. Le programme
// est retéléchargé s'il manque. Le service est créé arrêté et non activé.

const frpUnitTemplate = `[Unit]
Description=frp %s (%s)
After=network.target

[Service]
Type=simple
Environment=GODEBUG=multipathtcp=0
Restart=on-failure
RestartSec=5s
ExecStart=%s -c %s
LimitNOFILE=1048576

[Install]
WantedBy=multi-user.target
`

// installMissingBinary : télécharge et installe le programme bin, dans la
// version de frp installée (la dernière si elle est inconnue).
var installMissingBinary = func(l Lang, bin, installed string) bool {
	version, tag := reinstallVersion(installed)
	if version == "" {
		version, tag, _ = fetchLatestVersion(l)
		if version == "" {
			updateLog.add(l.M("[ERROR] Toutes les sources inaccessibles.", "[ERROR] All sources unreachable."))
			return false
		}
	}
	updateLog.add(fmt.Sprintf("[INFO] Version: %s", tag))
	return downloadAndInstall(l, version, tag, []string{bin})
}

func reinstallInstance(c *Ctx) {
	bin := c.Param("bin")
	if bin != "frps" && bin != "frpc" {
		c.Fail(http.StatusBadRequest, c.M("Programme inconnu (frps ou frpc)", "Unknown program (frps or frpc)"))
		return
	}
	if inDocker && !standalone {
		c.Fail(http.StatusBadRequest, c.M("Sous Docker, les services frp sont des conteneurs.", "Under Docker, frp services are containers."))
		return
	}
	if serviceExists(bin) {
		c.Fail(http.StatusConflict, c.M("Le service "+bin+".service existe déjà.", "The "+bin+".service service already exists."))
		return
	}
	// Avant tout téléchargement : sans systemd, le service ne pourrait pas être
	// créé et un binaire Linux serait installé pour rien.
	// Before any download: without systemd the service cannot be created, and a
	// Linux binary would be installed for nothing.
	if !standalone && !systemdAvailable() {
		c.Fail(http.StatusBadRequest, c.M(
			"Le panel crée les services frps et frpc avec systemd, absent de cette machine : "+bin+".service ne peut pas être créé. Installez frp à la main, ou utilisez le mode autonome (Docker).",
			"The panel creates the frps and frpc services with systemd, which this machine does not have: "+bin+".service cannot be created. Install frp by hand, or use standalone mode (Docker)."))
		return
	}
	if !updateMu.TryLock() {
		c.JSON(J{"ok": false, "msg": c.M("Mise à jour déjà en cours", "An update is already running")})
		return
	}
	updateLog.reset()
	l := c.Lang
	installed := pyStr(loadState()["installed_version"])
	go func() {
		defer updateMu.Unlock()
		updateLog.finish(reinstallService(l, bin, installed))
	}()
	c.JSON(J{"ok": true})
}

// serviceExists : une unité bin.service est-elle connue de systemd ?
func serviceExists(bin string) bool {
	if standalone {
		return standaloneInstances()[bin] != nil
	}
	if fileExists(unitDir + bin + ".service") {
		return true
	}
	_, out, _ := runCmd([]string{"systemctl", "list-unit-files", bin + ".service", "--no-pager", "--plain", "--no-legend"})
	return strings.HasPrefix(strings.TrimSpace(out), bin+".service")
}

func reinstallService(l Lang, bin, installed string) bool {
	logf := updateLog.add
	unit := bin + ".service"
	program := findBinary(bin)
	if program == "" {
		logf(l.M("[INFO] Programme "+bin+" introuvable : téléchargement.", "[INFO] "+bin+" program not found: downloading it."))
		if !installMissingBinary(l, bin, installed) {
			return false
		}
		program = filepath.Join(frpBinDir, binFile(bin))
	}
	logf(l.M("[INFO] Programme : "+program, "[INFO] Program: "+program))
	conf := filepath.Join(frpConfDir, bin+".toml")
	if fileExists(conf) {
		logf(l.M("[INFO] Configuration conservée : "+conf, "[INFO] Kept configuration: "+conf))
	} else {
		os.MkdirAll(frpConfDir, 0o755)
		if err := os.WriteFile(conf, []byte(defaultConfigs[bin]), 0o600); err != nil {
			logf("[ERROR] " + err.Error())
			return false
		}
		logf(l.M("[INFO] Configuration par défaut créée : "+conf, "[INFO] Default configuration created: "+conf))
	}
	os.MkdirAll(frpLogDir, 0o755)
	if standalone {
		// Pas d'unité systemd : la config suffit, le panel lance le programme
		// No systemd unit: the config is enough, the panel runs the program
		undismissConfig(conf)
		invalidateCache(true)
		logf(l.M("[OK] "+bin+" recréé, arrêté : démarrez-le depuis sa carte.", "[OK] "+bin+" recreated, stopped: start it from its card."))
		return true
	}
	role := map[string]string{"frps": "server", "frpc": "client"}[bin]
	// Dossier d'unités absent (image minimale) : créé avant d'écrire, sinon
	// l'écriture échoue sur un chemin brut.
	// Missing unit folder (minimal image): created before writing, otherwise the
	// write fails on a raw path.
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		logf("[ERROR] " + err.Error())
		return false
	}
	if err := os.WriteFile(unitDir+unit, []byte(fmt.Sprintf(frpUnitTemplate, role, bin, program, conf)), 0o644); err != nil {
		logf("[ERROR] " + err.Error())
		return false
	}
	runCmd([]string{"systemctl", "daemon-reload"})
	logf(l.M("[INFO] Service créé : "+unitDir+unit, "[INFO] Service created: "+unitDir+unit))
	undismissConfig(conf)
	invalidateCache(true)
	logf(l.M("[OK] "+unit+" réinstallé, arrêté : démarrez-le depuis sa carte.", "[OK] "+unit+" reinstalled, stopped: start it from its card."))
	return true
}

// undismissConfig : la config d'un service recréé revient dans la détection.
func undismissConfig(conf string) {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	kept := []any{}
	changed := false
	for _, d := range stringList(cfg()["dismissed_configs"]) {
		if d == conf {
			changed = true
			continue
		}
		kept = append(kept, d)
	}
	if changed {
		cfgUpdateLocked(Cfg{"dismissed_configs": kept})
	}
}

// ── Écriture des configs : validation et confinement ────────────────────────
// Le panel n'écrit une config que dans les dossiers où il en cherche (/etc/frp
// en tête), après résolution des liens symboliques et des « .. ». Une config
// TOML doit se lire avant d'être écrite : un fichier cassé n'arrive jamais sur
// le disque.

const configMaxBytes = 1 << 20

// realPath : chemin réel, même si le fichier (ou ses derniers dossiers) n'existe pas.
func realPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	dir, base := filepath.Split(abs)
	dir = filepath.Clean(dir)
	if dir == abs || dir == "." || dir == "/" {
		return abs
	}
	return filepath.Join(realPath(dir), base)
}

func within(child, root string) bool {
	rel, err := filepath.Rel(root, child)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// safeConfigPath : chemin réel d'une config autorisée en écriture.
func (l Lang) safeConfigPath(p string) (string, error) {
	real := realPath(p)
	if !hasConfigSuffix(filepath.Ext(real)) || filepath.Ext(real) == "" {
		list := strings.Join(configSuffixes, ", ")
		return "", errors.New(l.M(p+" : extension refusée (attendu "+list+")", p+": extension rejected (expected "+list+")"))
	}
	for _, root := range configSearchPaths {
		if within(real, realPath(root)) {
			return real, nil
		}
	}
	dirs := strings.Join(configSearchPaths, ", ")
	return "", errors.New(l.M(p+" est hors des dossiers de configuration autorisés ("+dirs+")",
		p+" is outside the allowed configuration directories ("+dirs+")"))
}

func (l Lang) validateConfigContent(p, content string) error {
	if len(content) > configMaxBytes {
		return errors.New(l.M("Configuration trop volumineuse (1 Mo au plus)", "Configuration too large (1 MB at most)"))
	}
	if strings.ContainsRune(content, 0) {
		return errors.New(l.M("Configuration invalide : caractère nul", "Invalid configuration: null character"))
	}
	if filepath.Ext(p) == ".toml" {
		// Modèle frp (plages de ports…) : vérifié sans être exécuté, puis neutralisé
		// Frp template (port ranges…): checked without being executed, then neutralized
		if err := checkFrpTemplate(content); err != nil {
			return errors.New(l.M("Modèle frp invalide, rien n'a été écrit : "+err.Error(), "Invalid frp template, nothing was written: "+err.Error()))
		}
		var v map[string]any
		if err := toml.Unmarshal([]byte(frpTOML(content)), &v); err != nil {
			return errors.New(l.M("TOML invalide, rien n'a été écrit : "+tomlErrorText(err), "Invalid TOML, nothing was written: "+tomlErrorText(err)))
		}
	}
	return nil
}

func tomlErrorText(err error) string {
	var de *toml.DecodeError
	if errors.As(err, &de) {
		row, col := de.Position()
		return fmt.Sprintf("%s (line %d, column %d)", de.Error(), row, col)
	}
	return err.Error()
}

// writeConfigFile → (ok, message, code HTTP).
func (l Lang) writeConfigFile(p, content string) (bool, string, int) {
	return l.writeConfigFileAt(p, content, false)
}

// writeConfigFileAt → (ok, message, code HTTP). trusted autorise un chemin
// découvert dans les montages Docker, hors des dossiers de config habituels.
// writeConfigFileAt → (ok, message, HTTP code). trusted allows a path found in
// Docker mounts, outside the usual config directories.
func (l Lang) writeConfigFileAt(p, content string, trusted bool) (bool, string, int) {
	real := realPath(p)
	var err error
	if trusted {
		if ext := filepath.Ext(real); !hasConfigSuffix(ext) || ext == "" {
			list := strings.Join(configSuffixes, ", ")
			err = errors.New(l.M(p+" : extension refusée (attendu "+list+")", p+": extension rejected (expected "+list+")"))
		}
	} else {
		real, err = l.safeConfigPath(p)
	}
	if err == nil {
		err = l.validateConfigContent(real, content)
	}
	if err != nil {
		return false, err.Error(), 400
	}
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		return false, l.M("Erreur écriture : "+err.Error(), "Write error: "+err.Error()), 500
	}
	// Nouveau fichier : root seulement (le jeton frp y est en clair). Un
	// fichier existant garde ses droits : un chmod volontaire n'est pas annulé.
	// New file: root only (the frp token is in clear text). An existing file
	// keeps its mode: a deliberate chmod is not undone.
	mode := os.FileMode(0o600)
	if st, err := os.Stat(real); err == nil {
		mode = st.Mode().Perm()
	}
	if err := os.WriteFile(real, []byte(content), mode); err != nil {
		return false, l.M("Erreur écriture : "+err.Error(), "Write error: "+err.Error()), 500
	}
	return true, l.M("Sauvegardé : "+real, "Saved: "+real), 200
}

// writeInstanceConfig : config TOML d'une instance (fichier monté pour un conteneur).
func (l Lang) writeInstanceConfig(inst *Instance, content string) (bool, string, int) {
	if inst.Source == "docker" {
		cfgPath := ""
		trusted := false
		// Chercher via docker inspect → Mounts
		if st, data := dockerAPI("GET", "/containers/"+inst.ContainerName+"/json", nil); st == 200 {
			if ins, ok := data.(map[string]any); ok {
				for _, item := range listv(ins, "Mounts") {
					m, _ := item.(map[string]any)
					src := str(m, "Source", "")
					if src == "" {
						continue
					}
					ext := filepath.Ext(src)
					if (ext == ".toml" || ext == ".ini") && strings.Contains(strings.ToLower(filepath.Base(src)), "frpc") {
						cfgPath = src
						trusted = true
						break
					}
					if st, err := os.Stat(src); err == nil && st.IsDir() {
						if m, _ := filepath.Glob(filepath.Join(src, "frpc*.toml")); len(m) > 0 {
							sort.Strings(m)
							cfgPath = m[0]
							trusted = true
						}
					}
					if cfgPath != "" {
						break
					}
				}
			}
		}
		// Repli : les dossiers de configuration
		if cfgPath == "" {
			for _, d := range configSearchPaths {
				if m, _ := filepath.Glob(filepath.Join(d, "frpc*.toml")); len(m) > 0 {
					sort.Strings(m)
					cfgPath = m[0]
					break
				}
			}
		}
		if cfgPath == "" {
			cfgPath = filepath.Join(frpConfDir, "frpc.toml")
		}
		return l.writeConfigFileAt(cfgPath, content, trusted)
	}
	if inst.Config == "" {
		return false, l.M("Aucun fichier de config associé", "No configuration file associated"), 400
	}
	return l.writeConfigFile(inst.Config, content)
}

// dockerFrpcConfig : config TOML d'un conteneur frpc (montages, dossiers
// standards, puis -c du conteneur).
func dockerFrpcConfig(containerName string) (string, bool) {
	st, data := dockerAPI("GET", "/containers/"+containerName+"/json", nil)
	ins, ok := data.(map[string]any)
	if st != 200 || !ok {
		alt := strings.ReplaceAll(containerName, "docker_", "")
		st, data = dockerAPI("GET", "/containers/"+alt+"/json", nil)
		if ins, ok = data.(map[string]any); st != 200 || !ok {
			return "", false
		}
	}
	read := func(p string) (string, bool) {
		b, err := os.ReadFile(p)
		return validUTF8(string(b)), err == nil
	}
	for _, item := range listv(ins, "Mounts") {
		m, _ := item.(map[string]any)
		src := str(m, "Source", "")
		if src == "" {
			continue
		}
		ext := filepath.Ext(src)
		if (ext == ".toml" || ext == ".ini") && strings.Contains(strings.ToLower(filepath.Base(src)), "frpc") {
			if s, ok := read(src); ok {
				return s, true
			}
		}
		if st, err := os.Stat(src); err == nil && st.IsDir() {
			matches, _ := filepath.Glob(filepath.Join(src, "frpc*.toml"))
			sort.Strings(matches)
			for _, f := range matches {
				if s, ok := read(f); ok {
					return s, true
				}
			}
		}
	}
	for _, d := range configSearchPaths {
		matches, _ := filepath.Glob(filepath.Join(d, "frpc*.toml"))
		sort.Strings(matches)
		for _, f := range matches {
			if s, ok := read(f); ok {
				return s, true
			}
		}
	}
	for _, list := range [][]string{stringList(mapv(ins, "Config")["Cmd"]), stringList(ins["Args"])} {
		for i, arg := range list {
			if (arg == "-c" || arg == "--config") && i+1 < len(list) {
				if s, ok := read(list[i+1]); ok {
					return s, true
				}
			}
		}
	}
	return "", false
}

// readInstanceConfig : texte de la config d'une instance.
func readInstanceConfig(inst *Instance) (string, bool) {
	if inst.Source == "docker" {
		return dockerFrpcConfig(inst.ContainerName)
	}
	if inst.Config == "" {
		return "", false
	}
	b, err := os.ReadFile(inst.Config)
	return validUTF8(string(b)), err == nil
}

// ── Ports ───────────────────────────────────────────────────────────────────

var (
	// La clé peut être entre guillemets, comme le lit le reste du panel
	// ("name" = "a" vaut name = "a")
	// The key may be quoted, as the rest of the panel reads it ("name" = "a"
	// means name = "a")
	nameLineRe     = regexp.MustCompile(`^["']?name["']?\s*=\s*["']?([^"']+)["']?`)
	typeLineRe     = regexp.MustCompile(`^["']?type["']?\s*=\s*["']?(\w+)["']?`)
	remotePortRe   = regexp.MustCompile(`^["']?remotePort["']?\s*=\s*(\d[\d_]*)`)
	bindAddrLineRe = regexp.MustCompile(`^["']?bindAddr["']?\s*=\s*["']?([^"']+)["']?`)
	bindPortLineRe = regexp.MustCompile(`^["']?bindPort["']?\s*=\s*(\d[\d_]*)`)
	portLineRe     = regexp.MustCompile(`^["']?port["']?\s*=\s*(\d[\d_]*)`)
	frpsTopPorts   = []struct {
		re           *regexp.Regexp
		proto, label string
	}{
		{regexp.MustCompile(`(?mi)^["']?bindPort["']?\s*=\s*(\d[\d_]*)`), "tcp", "Connexion frpc"},
		{regexp.MustCompile(`(?mi)^["']?kcpBindPort["']?\s*=\s*(\d[\d_]*)`), "udp", "KCP"},
		{regexp.MustCompile(`(?mi)^["']?quicBindPort["']?\s*=\s*(\d[\d_]*)`), "udp", "QUIC"},
		{regexp.MustCompile(`(?mi)^["']?vhostHTTPPort["']?\s*=\s*(\d[\d_]*)`), "tcp", "vhost HTTP"},
		{regexp.MustCompile(`(?mi)^["']?vhostHTTPSPort["']?\s*=\s*(\d[\d_]*)`), "tcp", "vhost HTTPS"},
	}
	serverPortRe = regexp.MustCompile(`(?mi)^["']?serverPort["']?\s*=\s*(\d[\d_]*)`)
)

func atoi(s string) int { n, _ := strconv.Atoi(strings.ReplaceAll(s, "_", "")); return n }

func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// extractPortsFromConfig : numéros de port d'une config frp TOML.
func extractPortsFromConfig(content, binType string) []J {
	var ports []J
	// Lecture ligne à ligne sur un texte sans l'intérieur des chaînes sur
	// plusieurs lignes ; le lecteur TOML de la forme en ligne garde l'original
	// Line-by-line reading on a text without the inside of multi-line strings;
	// the TOML reader of the inline form keeps the original
	full := content
	content = withoutTOMLStrings(content)
	switch binType {
	case "frps":
		for _, p := range frpsTopPorts {
			if m := p.re.FindStringSubmatch(content); m != nil {
				ports = append(ports, J{"port": atoi(m[1]), "proto": p.proto, "label": p.label})
			}
		}
	case "frpc":
		if m := serverPortRe.FindStringSubmatch(content); m != nil {
			ports = append(ports, J{"port": atoi(m[1]), "proto": "tcp", "label": "Connexion serveur"})
		}
		// remotePort de chaque [[proxies]] (ports exposés côté serveur frps)
		inProxy, proxyName, proxyType := false, "", "tcp"
		// Plage de ports (modèle de la page Ports) : un tunnel par paire de ports,
		// nommé comme frpc le fera (« nom-<port local> »)
		// Port range (Ports page template): one tunnel per pair of ports, named the
		// way frpc will name it ("name-<local port>")
		var pendingRange, proxyRange [][2]int
		for _, line := range splitLines(content) {
			s := strings.TrimSpace(line)
			if m := frpRangeLineRe.FindStringSubmatch(s); m != nil {
				pendingRange = frpRangePairs(m)
				continue
			}
			h := tomlHead(s)
			if h == "[[proxies]]" {
				inProxy, proxyName, proxyType = true, "", "tcp"
				proxyRange, pendingRange = pendingRange, nil
				continue
			}
			if strings.HasPrefix(s, "[") && !strings.HasPrefix(h, "[[proxies]]") {
				// La ligne « range » d'un [[visitors]] n'est pas pour le tunnel suivant
				// The "range" line of a [[visitors]] is not for the next tunnel
				inProxy, pendingRange = false, nil
				continue
			}
			if inProxy {
				if m := nameLineRe.FindStringSubmatch(s); m != nil {
					proxyName = strings.TrimSpace(m[1])
				}
				if m := typeLineRe.FindStringSubmatch(s); m != nil {
					proxyType = strings.TrimSpace(m[1])
				}
				if frpSecondRe.MatchString(s) {
					proto := "tcp"
					if proxyType == "udp" {
						proto = "udp"
					}
					for _, pair := range proxyRange {
						label := frpFirstRe.ReplaceAllString(proxyName, strconv.Itoa(pair[0]))
						ports = append(ports, J{"port": pair[1], "proto": proto, "label": "Tunnel " + label + " (remotePort)"})
					}
				}
				if m := remotePortRe.FindStringSubmatch(s); m != nil {
					proto := "tcp"
					if proxyType == "udp" {
						proto = "udp"
					}
					label := proxyName
					if label == "" {
						label = proxyType
					}
					ports = append(ports, J{"port": atoi(m[1]), "proto": proto, "label": "Tunnel " + label + " (remotePort)"})
				}
			}
		}
		// bindPort de chaque [[visitors]] (écoute LOCALE côté frpc), seulement
		// si bindAddr n'est pas une adresse de bouclage.
		inVisitor, visName, visAddr, visPort := false, "", "127.0.0.1", 0
		// Plage de ports d'un visiteur : un visiteur par port local, « nom-<port> »
		// Visitor port range: one visitor per local port, "name-<port>"
		var visPending, visRange [][2]int
		visRanged := false
		flush := func() {
			if visAddr == "127.0.0.1" || visAddr == "::1" || visAddr == "localhost" {
				return
			}
			if visRanged {
				for _, pair := range visRange {
					label := frpFirstRe.ReplaceAllString(visName, strconv.Itoa(pair[0]))
					ports = append(ports, J{"port": pair[0], "proto": "tcp", "label": strings.TrimSpace("Visiteur " + label + " (bindPort)")})
				}
			} else if visPort != 0 {
				ports = append(ports, J{"port": visPort, "proto": "tcp", "label": strings.TrimSpace("Visiteur " + visName + " (bindPort)")})
			}
		}
		for _, line := range splitLines(content) {
			s := strings.TrimSpace(line)
			if m := frpRangeLineRe.FindStringSubmatch(s); m != nil {
				visPending = frpRangePairs(m)
				continue
			}
			h := tomlHead(s)
			if h == "[[visitors]]" {
				flush()
				inVisitor, visName, visAddr, visPort, visRanged = true, "", "127.0.0.1", 0, false
				visRange, visPending = visPending, nil
				continue
			}
			if strings.HasPrefix(s, "[") && h != "[[visitors]]" {
				flush()
				inVisitor, visPort, visRanged, visPending = false, 0, false, nil
				continue
			}
			if inVisitor {
				if m := nameLineRe.FindStringSubmatch(s); m != nil {
					visName = strings.TrimSpace(m[1])
				}
				if m := bindAddrLineRe.FindStringSubmatch(s); m != nil {
					visAddr = strings.TrimSpace(m[1])
				}
				if m := bindPortLineRe.FindStringSubmatch(s); m != nil {
					visPort = atoi(m[1])
				}
				if frpBindFirstRe.MatchString(s) {
					visRanged = true
				}
			}
		}
		flush()
		// Forme en ligne « proxies = [ { … } ] » : lue avec le lecteur TOML
		// Inline form "proxies = [ { … } ]": read with the TOML reader
		if inlineFormRe.MatchString(content) {
			ports = append(ports, inlineFormPorts(full)...)
		}
	}
	// Port du webServer (section [webServer]) : frps et frpc
	inWS := false
	for _, line := range splitLines(content) {
		s := strings.TrimSpace(line)
		switch {
		case tomlHead(s) == "[webServer]":
			inWS = true
		case strings.HasPrefix(s, "["):
			inWS = false
		case inWS:
			if m := portLineRe.FindStringSubmatch(s); m != nil {
				ports = append(ports, J{"port": atoi(m[1]), "proto": "tcp", "label": "Dashboard web"})
			}
		}
	}
	return ports
}

var ufwAllowRe = regexp.MustCompile(`(?i)^\s*(\d+)(?:/(\w+))?\s+ALLOW`)

// ufwAllowedPorts → (ufw disponible, ports autorisés « port/proto »).
func ufwAllowedPorts() (bool, map[string]bool) {
	_, out, e := runCmd([]string{"ufw", "status"})
	combined := strings.ToLower(out + e)
	for _, x := range []string{"not found", "command not found", "no such file", "executable file not found"} {
		if strings.Contains(combined, x) {
			return false, map[string]bool{}
		}
	}
	allowed := map[string]bool{}
	if strings.Contains(strings.ToLower(out), "inactive") {
		return true, allowed // UFW disponible mais inactif
	}
	for _, line := range strings.Split(out, "\n") {
		if m := ufwAllowRe.FindStringSubmatch(line); m != nil {
			proto := strings.ToLower(m[2])
			if proto == "" {
				proto = "tcp"
			}
			allowed[m[1]+"/"+proto] = true
			allowed[m[1]+"/any"] = true
		}
	}
	return true, allowed
}

// ── WebSocket ───────────────────────────────────────────────────────────────
// Un reverse proxy coupe une connexion qu'il juge inactive (nginx : 60 s par
// défaut) : sans nouvelle ligne ni changement d'état, on envoie un petit message
// applicatif, le ping WebSocket de bas niveau n'étant pas compté par tous.

const (
	keepaliveInterval = 20 * time.Second
	wsKeepaliveLogs   = "\x00" // ignoré par l'interface
	wsKeepaliveState  = `{"keepalive": true}`
	wsPingInterval    = 25 * time.Second
)

func liveLogParams(c *Ctx) (string, int) {
	history := 50
	if v := c.Query("history"); v != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			history = max(0, min(200, n))
		}
	}
	source := c.Query("source")
	if source != "file" {
		source = "journal"
	}
	return source, history
}

// sameOrigin : handshake WebSocket venu d'une page du panel (pas de jeton CSRF
// possible sur une requête GET d'upgrade : on vérifie l'en-tête Origin, s'il est là).
func (c *Ctx) sameOrigin() bool {
	origin := c.R.Header.Get("Origin")
	if origin == "" {
		return true // client hors navigateur : il lui faut quand même la session
	}
	if i := strings.Index(origin, "://"); i >= 0 {
		origin = origin[i+3:]
	}
	netloc := strings.TrimRight(origin, "/")
	// Seul Host compte : X-Forwarded-Host vient du client, qui peut le poser
	// librement et faire accepter une origine étrangère.
	// Only Host counts: X-Forwarded-Host comes from the client, who can set it
	// freely and get a foreign origin accepted.
	return netloc == c.R.Host
}

// wsAccept ouvre la connexion puis vérifie le compte → (connexion, fonction qui
// renvoie la fiche à jour du compte ou nil s'il a perdu le droit). nil si refusé.
func (c *Ctx) wsAccept(permName, iid string) (*websocket.Conn, func() User) {
	conn, err := websocket.Accept(c.W, c.R, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return nil, nil
	}
	u := c.currentUser()
	if u == nil || !c.sameOrigin() || !userCan(u, permName) || (iid != "" && !instanceAllowed(u, iid)) {
		conn.Close(websocket.StatusPolicyViolation, c.M("Non authentifié", "Not authenticated"))
		return nil, nil
	}
	uid, fp := str(u, "id", ""), c.sess.get("pwfp")
	var mu sync.Mutex
	checkedAt, current := time.Now(), u
	return conn, func() User {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(checkedAt) >= 5*time.Second {
			nu := allUsers()[uid]
			ok := nu != nil && boolv(nu, "enabled", true) && fp == sessionFingerprint(nu) &&
				userCan(nu, permName) && (iid == "" || instanceAllowed(nu, iid))
			checkedAt = time.Now()
			if ok {
				current = nu
			} else {
				current = nil
			}
		}
		return current
	}
}

// wsKeepPing : ping de bas niveau toutes les 25 s, comme les versions Python.
func wsKeepPing(ctx context.Context, conn *websocket.Conn) {
	t := time.NewTicker(wsPingInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Ping(pctx)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

// État des instances poussé au navigateur : vérifié toutes les 2 s côté serveur
// (et aussitôt après une action), envoyé seulement s'il a changé.
func wsStatus(c *Ctx) {
	conn, allowed := c.wsAccept("instances.view", "")
	if conn == nil {
		return
	}
	defer conn.CloseNow()
	ctx := conn.CloseRead(c.R.Context())
	go wsKeepPing(ctx, conn)
	last, lastSent := "", time.Now()
	for {
		u := allowed()
		if u == nil {
			conn.Close(websocket.StatusPolicyViolation, c.M("Accès retiré", "Access revoked"))
			return
		}
		changed := statusChangedChan()
		data, err := json.Marshal(J{"instances": withTunnelHealth(filterInstances(detectFrp(false), u)), "in_docker": inDocker, "standalone": standalone})
		if err == nil && string(data) != last {
			if conn.Write(ctx, websocket.MessageText, data) != nil {
				return
			}
			last, lastSent = string(data), time.Now()
		} else if time.Since(lastSent) >= keepaliveInterval {
			if conn.Write(ctx, websocket.MessageText, []byte(wsKeepaliveState)) != nil {
				return
			}
			lastSent = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-time.After(2 * time.Second):
		}
	}
}

// Journal en direct par WebSocket : une ligne par message texte.
func wsLogs(c *Ctx) {
	iid := c.Param("iid")
	conn, allowed := c.wsAccept("logs.view", iid)
	if conn == nil {
		return
	}
	defer conn.CloseNow()
	detectFrp(false)
	inst := getInstance(iid)
	if inst == nil {
		conn.Close(websocket.StatusPolicyViolation, c.M("Instance inconnue", "Unknown instance"))
		return
	}
	ctx := conn.CloseRead(c.R.Context())
	go wsKeepPing(ctx, conn)
	source, history := liveLogParams(c)
	lines := liveLogLines(ctx, c.Lang, inst, source, history)
	lastSent := time.Now()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case line, ok := <-lines:
			if !ok {
				conn.Close(websocket.StatusNormalClosure, "")
				return
			}
			if conn.Write(ctx, websocket.MessageText, []byte(line)) != nil {
				return
			}
			lastSent = time.Now()
		case <-tick.C:
			// Attente avec délai : droits revérifiés, maintien de connexion
			if allowed() == nil {
				conn.Close(websocket.StatusPolicyViolation, c.M("Accès retiré", "Access revoked"))
				return
			}
			if time.Since(lastSent) >= keepaliveInterval {
				if conn.Write(ctx, websocket.MessageText, []byte(wsKeepaliveLogs)) != nil {
					return
				}
				lastSent = time.Now()
			}
		}
	}
}

// tomlHead : en-tête de tableau sans commentaire de fin de ligne ni espace
// (« [[ proxies ]] # note » devient « [[proxies]] »)
// tomlHead: table header without an end-of-line comment or spaces
// ("[[ proxies ]] # note" becomes "[[proxies]]")
func tomlHead(s string) string {
	if !strings.HasPrefix(s, "[") {
		return s
	}
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
	}
	return plainTOMLName(strings.Join(strings.Fields(s), ""))
}

// Segment de nom entre guillemets qui n'est qu'un simple nom : « "proxies" » se
// lit comme « proxies »
// Quoted name segment that is just a plain name: « "proxies" » reads as « proxies »
var quotedSegRe = regexp.MustCompile(`"([A-Za-z0-9_-]+)"|'([A-Za-z0-9_-]+)'`)

// plainTOMLName : nom de table (ou en-tête) sans les guillemets de ses segments
// simples (« [["proxies"]] » devient « [[proxies]] »).
// plainTOMLName: table name (or header) without the quotes of its plain
// segments (« [["proxies"]] » becomes « [[proxies]] »).
func plainTOMLName(s string) string {
	return quotedSegRe.ReplaceAllString(s, "$1$2")
}

var inlineFormRe = regexp.MustCompile(`(?m)^[ \t]*["']?(proxies|visitors)["']?[ \t]*=[ \t]*\[`)

// inlineFormPorts : ports publics (remotePort) et d'écoute locale (bindPort)
// des tunnels et visiteurs écrits en forme en ligne.
// inlineFormPorts: public ports (remotePort) and local listening ports
// (bindPort) of tunnels and visitors written in inline form.
func inlineFormPorts(content string) []J {
	var conf struct {
		Proxies  []map[string]any `toml:"proxies"`
		Visitors []map[string]any `toml:"visitors"`
	}
	if toml.Unmarshal([]byte(frpTOML(content)), &conf) != nil {
		return nil
	}
	// Un genre écrit aussi en blocs [[…]] est déjà lu ligne à ligne
	// A kind also written as [[…]] blocks is already read line by line
	for _, line := range splitLines(withoutTOMLStrings(content)) {
		switch tomlHead(strings.TrimSpace(line)) {
		case "[[proxies]]":
			conf.Proxies = nil
		case "[[visitors]]":
			conf.Visitors = nil
		}
	}
	num := func(v any) int {
		switch n := v.(type) {
		case int64:
			return int(n)
		case float64:
			return int(n)
		}
		return 0
	}
	text := func(v any) string { s, _ := v.(string); return s }
	var out []J
	for _, p := range conf.Proxies {
		port := num(p["remotePort"])
		if port == 0 {
			continue
		}
		proto := "tcp"
		if text(p["type"]) == "udp" {
			proto = "udp"
		}
		label := text(p["name"])
		if label == "" {
			label = text(p["type"])
		}
		out = append(out, J{"port": port, "proto": proto, "label": "Tunnel " + label + " (remotePort)"})
	}
	for _, v := range conf.Visitors {
		addr := text(v["bindAddr"])
		if addr == "" || addr == "127.0.0.1" || addr == "::1" || addr == "localhost" {
			continue
		}
		if port := num(v["bindPort"]); port != 0 {
			out = append(out, J{"port": port, "proto": "tcp", "label": strings.TrimSpace("Visiteur " + text(v["name"]) + " (bindPort)")})
		}
	}
	return out
}
