// Profils de serveur d'une instance frpc : enregistrer plusieurs serveurs frps
// (adresse, port, jeton, ports HTTP/HTTPS disponibles) et basculer les tunnels
// de l'un à l'autre sans les recréer. Chaque profil retient les ports qu'il
// laissait en pause : on les retrouve en revenant dessus.
// Server profiles of an frpc instance: save several frps servers (address,
// port, token, HTTP/HTTPS ports available) and switch the tunnels from one to
// the other without recreating them. Each profile remembers the ports it left
// paused: they are restored when switching back.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	serverProfilesKey = "frpc_profiles"
	serverProfilesMax = 20
	profileNameMax    = 64
	profileTokenMax   = 1024
	profilePausedMax  = 128
)

var profileIDRe = regexp.MustCompile(`^[a-f0-9]{8,16}$`)

type ServerProfile struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Addr   string   `json:"addr"`
	Port   int      `json:"port"`
	Token  string   `json:"token"`
	User   string   `json:"user"`
	NoHTTP bool     `json:"no_http"`
	Paused []string `json:"paused,omitempty"`
}

type ServerProfiles struct {
	Active   string          `json:"active"`
	Profiles []ServerProfile `json:"profiles"`
}

// loadServerProfiles : profils enregistrés pour l'instance iid (liste vide si
// aucun).
// loadServerProfiles: profiles saved for the iid instance (empty list if none).
func loadServerProfiles(iid string) ServerProfiles {
	set := ServerProfiles{Profiles: []ServerProfile{}}
	raw, err := json.Marshal(mapv(cfg(), serverProfilesKey)[iid])
	if err != nil {
		return set
	}
	if json.Unmarshal(raw, &set) != nil || set.Profiles == nil {
		set.Profiles = []ServerProfile{}
	}
	return set
}

// saveServerProfiles : remplace les profils de l'instance iid.
// saveServerProfiles: replaces the iid instance's profiles.
func saveServerProfiles(iid string, set ServerProfiles) error {
	all, _ := deepCopy(mapv(cfg(), serverProfilesKey)).(map[string]any)
	if all == nil {
		all = map[string]any{}
	}
	raw, err := json.Marshal(set)
	if err != nil {
		return err
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	all[iid] = v
	_, err = cfgUpdate(Cfg{serverProfilesKey: all})
	return err
}

func newProfileID(used map[string]bool) string {
	for i := 0; i < 50; i++ {
		id := tokenHex(4)
		if !used[id] {
			return id
		}
	}
	return tokenHex(8)
}

// unbracketAddr retire les crochets d'une IPv6 (« [::1] » → « ::1 ») : frp les
// ajoute lui-même.
// unbracketAddr removes the brackets of an IPv6 ("[::1]" → "::1"): frp adds
// them itself.
func unbracketAddr(addr string) string {
	if len(addr) > 1 && addr[0] == '[' && addr[len(addr)-1] == ']' {
		return addr[1 : len(addr)-1]
	}
	return addr
}

// validProfileAddr : adresse de serveur plausible (hôte, IPv4 ou IPv6 sans
// crochets), sans schéma ni caractère qui casserait le TOML.
// validProfileAddr: plausible server address (host, IPv4 or IPv6 without
// brackets), without a scheme or a character that would break the TOML.
func validProfileAddr(addr string) bool {
	if addr == "" || len(addr) > 253 || strings.Contains(addr, "://") {
		return false
	}
	for _, r := range addr {
		if r <= ' ' || r == 0x7f || strings.ContainsRune(`/\[]"'#;{},?`, r) {
			return false
		}
	}
	return true
}

// normalizePaused : noms de tunnels en pause, sans doublon, triés.
// normalizePaused: paused tunnel names, without duplicates, sorted.
func normalizePaused(names []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, n := range names {
		if n == "" {
			continue
		}
		if len(n) > profilePausedMax || strings.ContainsAny(n, "\x00\r\n") {
			return nil, langErr("nom de tunnel invalide dans les ports en pause",
				"invalid tunnel name in the paused ports")
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out, nil
}

// normalizeServerProfiles vérifie et complète une liste reçue de l'interface :
// identifiants générés pour les nouveaux profils, noms uniques, adresse, port
// et jeton valides, ports en pause triés. Le profil actif doit exister.
// normalizeServerProfiles checks and completes a list received from the
// interface: identifiers generated for new profiles, unique names, valid
// address, port and token, sorted paused ports. The active profile must exist.
func (l Lang) normalizeServerProfiles(set *ServerProfiles) error {
	if len(set.Profiles) > serverProfilesMax {
		return errors.New(l.M(fmt.Sprintf("Au plus %d serveurs par instance.", serverProfilesMax),
			fmt.Sprintf("At most %d servers per instance.", serverProfilesMax)))
	}
	if set.Profiles == nil {
		set.Profiles = []ServerProfile{}
	}
	ids, names := map[string]bool{}, map[string]bool{}
	for i := range set.Profiles {
		p := &set.Profiles[i]
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" {
			return errors.New(l.M("Nom de serveur obligatoire.", "Server name required."))
		}
		if utf8.RuneCountInString(p.Name) > profileNameMax || strings.ContainsAny(p.Name, "\r\n\t") {
			return errors.New(l.M(fmt.Sprintf("Nom de serveur trop long (%d caractères au plus).", profileNameMax),
				fmt.Sprintf("Server name too long (%d characters at most).", profileNameMax)))
		}
		if names[strings.ToLower(p.Name)] {
			return errors.New(l.M("Deux serveurs portent le même nom : "+p.Name, "Two servers have the same name: "+p.Name))
		}
		names[strings.ToLower(p.Name)] = true

		p.Addr = unbracketAddr(strings.TrimSpace(p.Addr))
		if !validProfileAddr(p.Addr) {
			return errors.New(l.M("Adresse de serveur invalide : "+p.Addr, "Invalid server address: "+p.Addr))
		}
		if p.Port < 1 || p.Port > 65535 {
			return errors.New(l.M("Port de serveur invalide : entre 1 et 65535.", "Invalid server port: between 1 and 65535."))
		}
		if len(p.Token) > profileTokenMax || strings.ContainsAny(p.Token, "\x00\r\n") {
			return errors.New(l.M("Jeton de serveur invalide.", "Invalid server token."))
		}
		p.User = strings.TrimSpace(p.User)
		if len(p.User) > profileNameMax || strings.ContainsAny(p.User, "\x00\r\n\t") {
			return errors.New(l.M("Identifiant frpc invalide.", "Invalid frpc user."))
		}
		var err error
		if p.Paused, err = normalizePaused(p.Paused); err != nil {
			return errors.New(l.M("Ports en pause invalides : "+err.Error(), "Invalid paused ports: "+err.Error()))
		}
		if p.ID == "" {
			p.ID = newProfileID(ids)
		} else if !profileIDRe.MatchString(p.ID) || ids[p.ID] {
			return errors.New(l.M("Identifiant de serveur invalide ou en double.", "Invalid or duplicate server identifier."))
		}
		ids[p.ID] = true
	}
	if set.Active != "" && !ids[set.Active] {
		set.Active = ""
	}
	return nil
}

// ── enabled dans les [[proxies]] ────────────────────────────────────────────
// ── enabled in [[proxies]] ──────────────────────────────────────────────────

// proxyState : ce que la bascule a besoin de lire dans un bloc [[proxies]].
// proxyState: what a switch needs to read in a [[proxies]] block.
type proxyState struct {
	Name        string
	Type        string
	Enabled     bool
	HasEnabled  bool
	NameLine    int
	TypeLine    int
	EnabledLine int
	Indent      string
}

func lineIndent(line string) string {
	return line[:len(line)-len(strings.TrimLeft(line, " \t"))]
}

// tomlLineValue : valeur d'une ligne « clé = valeur », sans commentaire de fin
// ni guillemets.
// tomlLineValue: value of a "key = value" line, without the end comment or
// quotes.
func tomlLineValue(line string) string {
	_, raw, ok := cutTOMLKey(line)
	if !ok {
		return ""
	}
	raw = strings.TrimSpace(raw)
	var quote byte
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#':
			raw = strings.TrimSpace(raw[:i])
			i = len(raw)
		}
	}
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		if s, err := strconv.Unquote(raw); err == nil {
			return s
		}
		return raw[1 : len(raw)-1]
	}
	if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		return raw[1 : len(raw)-1]
	}
	return raw
}

// proxyStates lit les blocs [[proxies]] sans exécuter les modèles frp. inline
// signale une forme « proxies = [ … ] », que la bascule ne sait pas réécrire.
// proxyStates reads the [[proxies]] blocks without running the frp templates.
// inline reports a "proxies = [ … ]" form, which a switch cannot rewrite.
func proxyStates(content string) (states []proxyState, inline bool) {
	text := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	inString := tomlStringLines(text)
	cur, top := -1, false
	for i, line := range lines {
		if inString[i] {
			continue
		}
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, "{{") {
			continue
		}
		if name, array, ok := tomlHeader(s); ok {
			if array && name == "proxies" {
				states = append(states, proxyState{NameLine: -1, TypeLine: -1, EnabledLine: -1})
				cur, top = len(states)-1, true
				continue
			}
			if cur >= 0 {
				if strings.HasPrefix(name, "proxies.") {
					top = false
					continue
				}
				cur, top = -1, false
			}
			continue
		}
		k := tomlKeyOf(s)
		if k == "" {
			continue
		}
		if cur < 0 {
			if k == "proxies" {
				inline = true
			}
			continue
		}
		if !top {
			continue
		}
		st := &states[cur]
		switch k {
		case "name", "type", "enabled":
			v := tomlLineValue(s)
			switch k {
			case "name":
				st.Name, st.NameLine, st.Indent = v, i, lineIndent(line)
			case "type":
				st.Type, st.TypeLine = v, i
				if st.Indent == "" {
					st.Indent = lineIndent(line)
				}
			case "enabled":
				st.HasEnabled, st.Enabled, st.EnabledLine = true, v != "false", i
			}
		}
	}
	return states, inline
}

// pausedProxyNames : noms des tunnels dont le bloc porte enabled = false.
// pausedProxyNames: names of the tunnels whose block carries enabled = false.
func pausedProxyNames(content string) []string {
	states, _ := proxyStates(content)
	seen := map[string]bool{}
	out := []string{}
	for _, st := range states {
		if st.Name != "" && st.HasEnabled && !st.Enabled && !seen[st.Name] {
			seen[st.Name] = true
			out = append(out, st.Name)
		}
	}
	sort.Strings(out)
	return out
}

// applyProxyPaused écrit enabled = false dans les blocs dont le nom est dans
// paused (et, si autoHTTP, dans les tunnels http/https), et retire la clé des
// autres. Le reste du fichier — commentaires, ordre, modèles — ne bouge pas.
// applyProxyPaused writes enabled = false in the blocks whose name is in paused
// (and, when autoHTTP, in http/https tunnels), and removes the key from the
// others. The rest of the file — comments, order, templates — stays put.
func applyProxyPaused(content string, paused map[string]bool, autoHTTP bool) (string, error) {
	states, inline := proxyStates(content)
	if inline && (len(paused) > 0 || autoHTTP) {
		return "", langErr("proxies = [ … ] : la bascule ne peut pas mettre ces tunnels en pause",
			"proxies = [ … ]: a switch cannot pause these tunnels")
	}
	type edit struct {
		at     int
		del    bool
		insert bool
		text   string
	}
	var edits []edit
	for _, st := range states {
		if st.Name == "" {
			continue
		}
		want := paused[st.Name] || (autoHTTP && (st.Type == "http" || st.Type == "https"))
		if want {
			switch {
			case st.EnabledLine >= 0 && st.HasEnabled && !st.Enabled:
				// Déjà en pause : rien à écrire.
				// Already paused: nothing to write.
			case st.EnabledLine >= 0:
				edits = append(edits, edit{at: st.EnabledLine, text: st.Indent + "enabled = false"})
			case st.TypeLine >= 0:
				edits = append(edits, edit{at: st.TypeLine + 1, insert: true, text: st.Indent + "enabled = false"})
			case st.NameLine >= 0:
				edits = append(edits, edit{at: st.NameLine + 1, insert: true, text: st.Indent + "enabled = false"})
			}
		} else if st.EnabledLine >= 0 {
			edits = append(edits, edit{at: st.EnabledLine, del: true})
		}
	}
	if len(edits) == 0 {
		return content, nil
	}
	crlf := strings.Contains(content, "\r\n")
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].at > edits[j].at })
	for _, e := range edits {
		if e.at < 0 || e.at > len(lines) {
			continue
		}
		if e.del {
			lines = append(lines[:e.at], lines[e.at+1:]...)
		} else if e.insert {
			lines = append(lines[:e.at], append([]string{e.text}, lines[e.at:]...)...)
		} else if e.at == len(lines) {
			lines = append(lines, e.text)
		} else {
			lines[e.at] = e.text
		}
	}
	out := strings.Join(lines, "\n")
	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out, nil
}

// applyServerProfile : config à écrire pour rejoindre target → (texte, noms en
// pause du profil, erreur). Les tunnels http/https sont mis en pause quand le
// serveur n'ouvre pas leurs ports.
// applyServerProfile: config to write to join target → (text, profile's paused
// names, error). http/https tunnels are paused when the server does not open
// their ports.
func applyServerProfile(content string, target ServerProfile) (string, []string, error) {
	next := content
	next = setTOMLKey(next, "serverAddr", tomlString(target.Addr))
	next = setTOMLKey(next, "serverPort", strconv.Itoa(target.Port))
	next = setTOMLKey(next, "user", tomlString(target.User))
	next = setTOMLKey(next, "auth.token", tomlString(target.Token))

	paused := map[string]bool{}
	for _, n := range target.Paused {
		paused[n] = true
	}
	if target.NoHTTP {
		states, _ := proxyStates(next)
		for _, st := range states {
			if st.Name != "" && (st.Type == "http" || st.Type == "https") {
				paused[st.Name] = true
			}
		}
	}
	next, err := applyProxyPaused(next, paused, target.NoHTTP)
	if err != nil {
		return "", nil, err
	}
	return next, sortedKeys(paused), nil
}

// profileConfigText : texte et chemin de validation de la config d'une instance
// frpc (fichier monté pour un conteneur).
// profileConfigText: text and validation path of an frpc instance's config
// (mounted file for a container).
func profileConfigText(inst *Instance) (string, string, bool) {
	if inst.Source == "docker" {
		content, ok := dockerFrpcConfig(inst.ContainerName)
		return validUTF8(content), filepath.Join(frpConfDir, inst.ID+".toml"), ok
	}
	if inst.Config == "" {
		return "", "", false
	}
	b, err := os.ReadFile(inst.Config)
	return validUTF8(string(b)), inst.Config, err == nil
}

// currentServer : adresse et port frps lus dans la config de l'instance.
// currentServer: frps address and port read from the instance's config.
func currentServer(inst *Instance) (string, int, bool) {
	content, _, ok := profileConfigText(inst)
	if !ok {
		return "", 0, false
	}
	conf, err := parseFrpConfig(content)
	if err != nil {
		return "", 0, false
	}
	port := tomlInt(conf["serverPort"])
	if port == 0 {
		port = 7000
	}
	return unbracketAddr(str(conf, "serverAddr", "")), port, true
}

// switchServerProfile écrit la config de l'instance pour target, puis met à
// jour le profil actif et les ports en pause. → (changé, redémarré, message
// d'avertissement, erreur).
// switchServerProfile writes the instance's config for target, then updates the
// active profile and paused ports. → (changed, restarted, warning, error).
func (l Lang) switchServerProfile(inst *Instance, set *ServerProfiles, target *ServerProfile) (bool, bool, string, error) {
	content, path, ok := profileConfigText(inst)
	if !ok || strings.TrimSpace(content) == "" {
		return false, false, "", errors.New(l.M("Configuration de "+inst.ID+" illisible ou introuvable.",
			"Configuration of "+inst.ID+" unreadable or missing."))
	}
	conf, err := parseFrpConfig(content)
	if err != nil {
		return false, false, "", errors.New(l.M("Configuration illisible : "+tomlErrorText(err),
			"Unreadable configuration: "+tomlErrorText(err)))
	}
	if str(mapv(conf, "auth"), "method", "token") == "oidc" {
		return false, false, "", errors.New(l.M("Les profils de serveur ne changent pas une authentification OIDC : modifiez la configuration à la main.",
			"Server profiles do not change an OIDC authentication: edit the configuration by hand."))
	}

	// Profil actuel : le déclaré, sinon celui dont l'adresse et le port sont
	// ceux de la config. Ses ports en pause sont relevés avant la bascule.
	// Current profile: the declared one, otherwise the one whose address and
	// port are the config's. Its paused ports are read before the switch.
	curAddr := unbracketAddr(str(conf, "serverAddr", ""))
	curPort := tomlInt(conf["serverPort"])
	if curPort == 0 {
		curPort = 7000
	}
	curID := set.Active
	if curID == "" {
		for _, p := range set.Profiles {
			if p.Addr == curAddr && p.Port == curPort {
				curID = p.ID
				break
			}
		}
	}
	if curID != "" {
		for i := range set.Profiles {
			if set.Profiles[i].ID == curID {
				set.Profiles[i].Paused = pausedProxyNames(content)
				break
			}
		}
	}

	next, paused, err := applyServerProfile(content, *target)
	if err != nil {
		return false, false, "", errors.New(l.M("Bascule impossible : "+err.Error(),
			"Cannot switch: "+err.Error()))
	}
	target.Paused = paused
	set.Active = target.ID
	if next == content {
		if err := saveServerProfiles(inst.ID, *set); err != nil {
			return false, false, l.M("Profils non enregistrés : "+err.Error(),
				"Profiles not saved: "+err.Error()), nil
		}
		return false, false, "", nil
	}
	if err := l.validateConfigContent(path, next); err != nil {
		return false, false, "", errors.New(l.M("Rien n'a été écrit : "+err.Error(),
			"Nothing was written: "+err.Error()))
	}

	wasRunning := instanceRunning(inst.ID)
	ok, msg, status := l.writeInstanceConfig(inst, next)
	if !ok {
		return false, false, "", errors.New(msg + fmt.Sprintf(" (HTTP %d)", status))
	}
	invalidateCache(true)

	warning := ""
	if err := saveServerProfiles(inst.ID, *set); err != nil {
		warning = l.M("Profils non enregistrés : "+err.Error(), "Profiles not saved: "+err.Error())
	}
	restarted := false
	if wasRunning {
		notePanelAction(inst.ID)
		if inst.Source == "docker" {
			st, _ := dockerAPI("POST", "/containers/"+inst.ContainerName+"/restart", nil)
			restarted = st == http.StatusOK || st == http.StatusNoContent
			if !restarted {
				warning = l.M(fmt.Sprintf("frpc n'a pas redémarré (Docker HTTP %d) : redémarrez-le depuis son tableau de bord.", st),
					fmt.Sprintf("frpc did not restart (Docker HTTP %d): restart it from its dashboard.", st))
			}
		} else if ok, out := l.serviceAction(inst.Service, "restart"); ok {
			restarted = true
		} else {
			if out == "" {
				out = l.M("commande refusée", "command rejected")
			}
			warning = l.M("frpc n'a pas redémarré : "+out, "frpc did not restart: "+out)
		}
	}
	return true, restarted, warning, nil
}

func init() {
	// Profils enregistrés d'une instance frpc, avec l'adresse actuelle pour
	// préremplir un nouveau profil.
	// Saved profiles of an frpc instance, with the current address to prefill a
	// new profile.
	route("GET /api/instance/{iid}/profiles", "api_instance_profiles", perm(P("config.read"), func(c *Ctx) {
		detectFrp(false)
		inst := getInstance(c.Param("iid"))
		if inst == nil || inst.Type != "frpc" {
			c.Fail(http.StatusNotFound, c.M("Instance frpc inconnue", "Unknown frpc instance"))
			return
		}
		set := loadServerProfiles(inst.ID)
		if set.Active != "" {
			found := false
			for _, p := range set.Profiles {
				if p.ID == set.Active {
					found = true
					break
				}
			}
			if !found {
				set.Active = ""
			}
		}
		current := J{}
		if content, _, ok := profileConfigText(inst); ok {
			if conf, err := parseFrpConfig(content); err == nil {
				port := tomlInt(conf["serverPort"])
				if port == 0 {
					port = 7000
				}
				current = J{"addr": str(conf, "serverAddr", ""), "port": float64(port), "user": str(conf, "user", "")}
			}
		}
		if set.Active == "" {
			for _, p := range set.Profiles {
				if p.Addr == unbracketAddr(str(current, "addr", "")) && p.Port == tomlInt(current["port"]) {
					set.Active = p.ID
					break
				}
			}
		}
		c.JSON(J{"ok": true, "active": set.Active, "profiles": set.Profiles, "current": current})
	}))

	// Liste complète des profils (création, modification, suppression) : le
	// profil actif et les ports en pause déjà relevés sont renvoyés tels quels
	// par l'interface.
	// Full profile list (create, change, delete): the active profile and the
	// paused ports already read are sent back unchanged by the interface.
	route("PUT /api/instance/{iid}/profiles", "api_instance_profiles_save", perm(P("config.write"), func(c *Ctx) {
		detectFrp(false)
		inst := getInstance(c.Param("iid"))
		if inst == nil || inst.Type != "frpc" {
			c.Fail(http.StatusNotFound, c.M("Instance frpc inconnue", "Unknown frpc instance"))
			return
		}
		set := ServerProfiles{Active: str(c.Body(), "active", "")}
		raw, err := json.Marshal(c.Body()["profiles"])
		if err != nil || json.Unmarshal(raw, &set.Profiles) != nil {
			c.Fail(http.StatusBadRequest, c.M("Liste de serveurs invalide.", "Invalid server list."))
			return
		}
		if err := c.Lang.normalizeServerProfiles(&set); err != nil {
			c.Fail(http.StatusBadRequest, err.Error())
			return
		}
		// Le serveur de la config devient actif quand il correspond à un profil :
		// enregistrer le serveur actuel le marque tout de suite comme actif.
		// The server in the config becomes active when it matches a profile:
		// saving the current server marks it active right away.
		if set.Active == "" {
			if addr, port, ok := currentServer(inst); ok {
				for _, p := range set.Profiles {
					if p.Addr == addr && p.Port == port {
						set.Active = p.ID
						break
					}
				}
			}
		}
		if err := saveServerProfiles(inst.ID, set); err != nil {
			c.Fail(http.StatusInternalServerError, c.M("Profils non enregistrés : "+err.Error(),
				"Profiles not saved: "+err.Error()))
			return
		}
		c.JSON(J{"ok": true, "active": set.Active, "profiles": set.Profiles,
			"msg": c.M("Serveurs enregistrés.", "Servers saved.")})
	}))

	// Bascule : écrit l'adresse, le port, le jeton et les ports en pause du
	// profil choisi, puis redémarre frpc s'il tournait.
	// Switch: writes the chosen profile's address, port, token and paused ports,
	// then restarts frpc if it was running.
	route("POST /api/instance/{iid}/profiles/switch", "api_instance_profiles_switch", perm(P("config.write", "instances.control"), func(c *Ctx) {
		detectFrp(false)
		inst := getInstance(c.Param("iid"))
		if inst == nil || inst.Type != "frpc" {
			c.Fail(http.StatusNotFound, c.M("Instance frpc inconnue", "Unknown frpc instance"))
			return
		}
		set := loadServerProfiles(inst.ID)
		id := str(c.Body(), "id", "")
		var target *ServerProfile
		for i := range set.Profiles {
			if set.Profiles[i].ID == id {
				target = &set.Profiles[i]
				break
			}
		}
		if target == nil {
			c.Fail(http.StatusNotFound, c.M("Serveur inconnu : "+id, "Unknown server: "+id))
			return
		}
		changed, restarted, warning, err := c.Lang.switchServerProfile(inst, &set, target)
		if err != nil {
			c.Fail(http.StatusBadRequest, err.Error())
			return
		}
		msg := c.M("Connecté à "+target.Name+".", "Connected to "+target.Name+".")
		switch {
		case !changed:
			msg = c.M("Déjà connecté à "+target.Name+".", "Already connected to "+target.Name+".")
		case !restarted && !instanceRunning(inst.ID):
			msg = c.M("Serveur "+target.Name+" enregistré : frpc le rejoindra à son démarrage.",
				"Server "+target.Name+" saved: frpc will join it when it starts.")
		}
		if warning != "" {
			msg += " " + warning
		}
		c.JSON(J{"ok": true, "changed": changed, "restarted": restarted, "active": set.Active,
			"profiles": set.Profiles, "msg": msg})
	}))
}
