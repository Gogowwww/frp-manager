// Déplacement d'un tunnel d'une instance frpc vers une autre : extraction des
// blocs [[proxies]], contrôle de la cible, écriture des deux configurations et
// redémarrage des instances qui tournent. Un tunnel appartient à l'instance
// frpc, qui porte la connexion frps : déplacer un port, c'est donc le déplacer
// vers un autre frpc, pas changer un champ « serveur » du tunnel.
// Moving a tunnel from one frpc instance to another: extract [[proxies]]
// blocks, check the target, write both configurations and restart the running
// instances. A tunnel belongs to the frpc instance, which carries the frps
// connection: moving a port therefore means moving it to another frpc, not
// changing a per-tunnel "server" field.

package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Une écriture de déplacement à la fois : le plan et l'écriture ne doivent pas
// s'entrelacer avec un autre déplacement.
// One move write at a time: the plan and the write must not interleave with
// another move.
var proxyMoveMu sync.Mutex

// proxyBlock : un bloc [[proxies]] avec ses lignes (Start inclus, End exclu)
// dans le texte normalisé en LF.
// proxyBlock: a [[proxies]] block with its lines (Start included, End
// excluded) in the LF-normalized text.
type proxyBlock struct {
	Name       string
	Type       string
	RemotePort string
	Domains    string
	Enabled    bool
	Start      int
	End        int
	Text       string
}

// proxyMove : un déplacement calculé, prêt à être écrit.
// proxyMove: a computed move, ready to be written.
type proxyMove struct {
	src, dst               *Instance
	srcContent, dstContent string
	srcNext, dstNext       string
	srcPath, dstPath       string
	blocks                 []proxyBlock
	names                  []string
	dstAddr                string
	dstPort                int
	sameServer             bool
	visitors               []string
	srcRunning, dstRunning bool
}

// proxyBlocks lit les blocs [[proxies]] de premier niveau, sous-tables
// comprises, et signale la forme en ligne « proxies = [ … ] ».
// proxyBlocks reads the top-level [[proxies]] blocks, sub-tables included, and
// reports the inline form "proxies = [ … ]".
func proxyBlocks(content string) ([]proxyBlock, bool) {
	text := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	inString := tomlStringLines(text)
	blocks := []proxyBlock{}
	inline := false
	cur := -1
	top := false

	closeBlock := func(end int) {
		if cur < 0 {
			return
		}
		// Les lignes vides avant l'en-tête suivant restent dans le fichier
		// source ; le bloc déplacé n'emporte pas cette séparation.
		// Blank lines before the next header stay in the source file; the moved
		// block does not carry that separation.
		for end > blocks[cur].Start+1 && strings.TrimSpace(lines[end-1]) == "" {
			end--
		}
		blocks[cur].End = end
		blocks[cur].Text = strings.Join(lines[blocks[cur].Start:end], "\n")
		cur = -1
		top = false
	}

	for i, line := range lines {
		if inString[i] {
			continue
		}
		s := strings.TrimSpace(line)
		if name, array, ok := tomlHeader(s); ok {
			// Une sous-table [proxies.transport] reste dans le bloc courant.
			// A [proxies.transport] sub-table stays in the current block.
			sub := strings.HasPrefix(name, "proxies.")
			if cur >= 0 && !sub {
				closeBlock(i)
			}
			if array && name == "proxies" {
				blocks = append(blocks, proxyBlock{Start: i, End: i + 1, Enabled: true})
				cur = len(blocks) - 1
				top = true
				continue
			}
			if cur >= 0 && sub {
				top = false
			}
			continue
		}
		if cur < 0 {
			if tomlKeyOf(s) == "proxies" {
				inline = true
			}
			continue
		}
		if !top {
			continue
		}
		switch tomlKeyOf(s) {
		case "name":
			blocks[cur].Name = tomlLineValue(s)
		case "type":
			blocks[cur].Type = tomlLineValue(s)
		case "remotePort":
			blocks[cur].RemotePort = tomlLineValue(s)
		case "customDomains":
			blocks[cur].Domains = tomlLineValue(s)
		case "enabled":
			blocks[cur].Enabled = tomlLineValue(s) != "false"
		}
	}
	closeBlock(len(lines))
	return blocks, inline
}

// removeProxyBlocks retire les blocs donnés, du bas vers le haut pour garder
// les index valides.
// removeProxyBlocks removes the given blocks, from bottom to top to keep the
// indexes valid.
func removeProxyBlocks(content string, blocks []proxyBlock) string {
	crlf := strings.Contains(content, "\r\n")
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	ordered := append([]proxyBlock(nil), blocks...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Start > ordered[j].Start })
	for _, b := range ordered {
		if b.Start < 0 || b.Start >= b.End || b.End > len(lines) {
			continue
		}
		lines = append(lines[:b.Start], lines[b.End:]...)
	}
	out := strings.Join(lines, "\n")
	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out
}

// appendProxyBlocks ajoute les blocs à la fin de la cible, en gardant son style
// de fin de ligne.
// appendProxyBlocks appends the blocks at the end of the target, keeping its
// line-ending style.
func appendProxyBlocks(content string, blocks []proxyBlock) string {
	crlf := strings.Contains(content, "\r\n")
	base := strings.ReplaceAll(content, "\r\n", "\n")
	texts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		texts = append(texts, strings.TrimRight(b.Text, "\n"))
	}
	out := strings.TrimRight(base, "\n")
	if out != "" {
		out += "\n\n"
	}
	out += strings.Join(texts, "\n\n")
	if out != "" {
		out += "\n"
	}
	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out
}

// frpServerOf : adresse et port frps d'une configuration (7000 par défaut).
// frpServerOf: frps address and port of a configuration (7000 by default).
func frpServerOf(conf map[string]any) (string, int) {
	port := tomlInt(conf["serverPort"])
	if port == 0 {
		port = 7000
	}
	return unbracketAddr(str(conf, "serverAddr", "")), port
}

// effectiveProxyName : nom vu par frps : frp préfixe les tunnels avec le champ
// user du client quand il est renseigné.
// effectiveProxyName: name seen by frps: frp prefixes tunnels with the client's
// user field when it is set.
func effectiveProxyName(user, name string) string {
	if user != "" {
		return user + "." + name
	}
	return name
}

// effectiveProxyNames : noms de tunnels d'une configuration, vus par frps.
// effectiveProxyNames: tunnel names of a configuration, as seen by frps.
func effectiveProxyNames(conf map[string]any) map[string]bool {
	user := str(conf, "user", "")
	out := map[string]bool{}
	for _, v := range listv(conf, "proxies") {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if n := str(m, "name", ""); n != "" {
			out[effectiveProxyName(user, n)] = true
		}
	}
	return out
}

// cleanDomains : domaines lisibles pour le dialogue, sans la syntaxe TOML.
// cleanDomains: readable domains for the dialog, without TOML syntax.
func cleanDomains(s string) string {
	s = strings.NewReplacer("[", "", "]", "", "\"", "", "'", "").Replace(s)
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, ", ")
}

// planJSON : ce que le dialogue affiche avant de confirmer.
// planJSON: what the dialog shows before confirming.
func (m *proxyMove) planJSON() J {
	blocks := make([]J, 0, len(m.blocks))
	for _, b := range m.blocks {
		blocks = append(blocks, J{
			"name": b.Name, "type": b.Type, "remote_port": b.RemotePort,
			"domains": cleanDomains(b.Domains), "paused": !b.Enabled,
		})
	}
	visitors := m.visitors
	if visitors == nil {
		visitors = []string{}
	}
	return J{
		"ok": true, "dry_run": true,
		"source": m.src.ID, "target": m.dst.ID,
		"server":      J{"addr": m.dstAddr, "port": m.dstPort},
		"same_server": m.sameServer,
		"blocks":      blocks, "visitors": visitors,
		"source_running": m.srcRunning, "target_running": m.dstRunning,
	}
}

// buildProxyMove vérifie et prépare le déplacement, sans rien écrire.
// buildProxyMove checks and prepares the move without writing anything.
func (l Lang) buildProxyMove(src, dst *Instance, names []string) (*proxyMove, error) {
	if src == nil || dst == nil {
		return nil, errors.New(l.M("Instance source ou cible introuvable.", "Source or target instance not found."))
	}
	if src.ID == dst.ID {
		return nil, errors.New(l.M("La source et la cible sont la même instance.", "The source and target are the same instance."))
	}
	if src.Type != "frpc" || dst.Type != "frpc" {
		return nil, errors.New(l.M("Le déplacement ne concerne que des instances frpc.", "Only frpc instances can be moved between."))
	}

	clean := []string{}
	seen := map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || seen[n] {
			continue
		}
		if utf8.RuneCountInString(n) > 128 || strings.ContainsAny(n, "\x00\r\n") {
			return nil, errors.New(l.M("Nom de tunnel invalide.", "Invalid tunnel name."))
		}
		seen[n] = true
		clean = append(clean, n)
	}
	if len(clean) == 0 {
		return nil, errors.New(l.M("Aucun tunnel à déplacer.", "No tunnel to move."))
	}

	srcContent, srcPath, ok := instanceConfigText(src)
	if !ok || strings.TrimSpace(srcContent) == "" {
		return nil, errors.New(l.M("Configuration de "+src.ID+" illisible ou introuvable.",
			"Configuration of "+src.ID+" unreadable or missing."))
	}
	dstContent, dstPath, ok := instanceConfigText(dst)
	if !ok || strings.TrimSpace(dstContent) == "" {
		return nil, errors.New(l.M("Configuration de "+dst.ID+" illisible ou introuvable.",
			"Configuration of "+dst.ID+" unreadable or missing."))
	}
	srcConf, err := parseFrpConfig(srcContent)
	if err != nil {
		return nil, errors.New(l.M("Configuration de "+src.ID+" illisible : "+tomlErrorText(err),
			"Configuration of "+src.ID+" unreadable: "+tomlErrorText(err)))
	}
	dstConf, err := parseFrpConfig(dstContent)
	if err != nil {
		return nil, errors.New(l.M("Configuration de "+dst.ID+" illisible : "+tomlErrorText(err),
			"Configuration of "+dst.ID+" unreadable: "+tomlErrorText(err)))
	}
	dstAddr, dstPort := frpServerOf(dstConf)
	if dstAddr == "" {
		return nil, errors.New(l.M("L'instance cible n'a pas de serveur frps configuré (serverAddr).",
			"The target instance has no frps server configured (serverAddr)."))
	}

	blocks, inline := proxyBlocks(srcContent)
	if inline {
		return nil, errors.New(l.M("Le tunnel est déclaré sous la forme « proxies = [ … ] » : déplacez-le à la main.",
			"The tunnel is declared in the \"proxies = [ … ]\" form: move it by hand."))
	}
	if _, dstInline := proxyBlocks(dstContent); dstInline {
		return nil, errors.New(l.M("La cible déclare ses tunnels sous la forme « proxies = [ … ] » : ajoutez-les à la main.",
			"The target declares its tunnels in the \"proxies = [ … ]\" form: add them by hand."))
	}

	byName := map[string]proxyBlock{}
	for _, b := range blocks {
		if b.Name == "" {
			continue
		}
		if _, exists := byName[b.Name]; exists {
			return nil, errors.New(l.M("Le tunnel "+b.Name+" est déclaré deux fois dans "+src.ID+".",
				"Tunnel "+b.Name+" is declared twice in "+src.ID+"."))
		}
		byName[b.Name] = b
	}
	selected := make([]proxyBlock, 0, len(clean))
	for _, n := range clean {
		b, ok := byName[n]
		if !ok {
			return nil, errors.New(l.M("Tunnel "+n+" introuvable dans "+src.ID+".",
				"Tunnel "+n+" not found in "+src.ID+"."))
		}
		if strings.Contains(b.Text, "{{") {
			return nil, errors.New(l.M("Le tunnel "+n+" utilise un modèle frp : déplacez-le à la main.",
				"Tunnel "+n+" uses an frp template: move it by hand."))
		}
		selected = append(selected, b)
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].Start < selected[j].Start })

	targetUser := str(dstConf, "user", "")
	existing := effectiveProxyNames(dstConf)
	for _, b := range selected {
		if existing[effectiveProxyName(targetUser, b.Name)] {
			return nil, errors.New(l.M("Le tunnel "+b.Name+" existe déjà dans "+dst.ID+".",
				"Tunnel "+b.Name+" already exists in "+dst.ID+"."))
		}
	}
	// Autres frpc du panel qui visent le même frps : frps refuserait un nom
	// déjà pris, même dans un autre fichier.
	// Other panel frpc instances pointing at the same frps: frps would reject a
	// name already taken, even in another file.
	for id, inst := range instancesSnapshot() {
		if id == src.ID || id == dst.ID || inst.Type != "frpc" {
			continue
		}
		content, _, ok := instanceConfigText(inst)
		if !ok {
			continue
		}
		conf, err := parseFrpConfig(content)
		if err != nil {
			continue
		}
		addr, port := frpServerOf(conf)
		if addr != dstAddr || port != dstPort {
			continue
		}
		their := effectiveProxyNames(conf)
		for _, b := range selected {
			if their[effectiveProxyName(targetUser, b.Name)] {
				return nil, errors.New(l.M("Le tunnel "+b.Name+" est déjà déclaré vers ce serveur par "+id+".",
					"Tunnel "+b.Name+" is already declared to that server by "+id+"."))
			}
		}
	}

	visitors := []string{}
	moved := map[string]bool{}
	for _, b := range selected {
		moved[b.Name] = true
	}
	for _, v := range listv(srcConf, "visitors") {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if moved[str(m, "serverName", "")] {
			if n := str(m, "name", ""); n != "" {
				visitors = append(visitors, n)
			}
		}
	}
	sort.Strings(visitors)

	srcAddr, srcPort := frpServerOf(srcConf)
	m := &proxyMove{
		src: src, dst: dst,
		srcContent: srcContent, dstContent: dstContent,
		srcPath: srcPath, dstPath: dstPath,
		blocks: selected, names: clean,
		dstAddr: dstAddr, dstPort: dstPort,
		sameServer: srcAddr == dstAddr && srcPort == dstPort,
		visitors:   visitors,
		srcRunning: instanceRunning(src.ID), dstRunning: instanceRunning(dst.ID),
	}
	m.srcNext = removeProxyBlocks(srcContent, selected)
	m.dstNext = appendProxyBlocks(dstContent, selected)
	if err := l.validateConfigContent(srcPath, m.srcNext); err != nil {
		return nil, errors.New(l.M("Déplacement impossible : "+err.Error(),
			"Cannot move: "+err.Error()))
	}
	if err := l.validateConfigContent(dstPath, m.dstNext); err != nil {
		return nil, errors.New(l.M("Déplacement impossible : "+err.Error(),
			"Cannot move: "+err.Error()))
	}
	return m, nil
}

// restartMovedInstance redémarre une instance si elle tourne, sans échouer le
// déplacement quand le redémarrage échoue : la configuration est déjà écrite.
// restartMovedInstance restarts an instance if it is running, without failing
// the move when the restart fails: the configuration is already written.
func (l Lang) restartMovedInstance(inst *Instance) (bool, string) {
	if !instanceRunning(inst.ID) {
		return false, ""
	}
	notePanelAction(inst.ID)
	if inst.Source == "docker" {
		st, _ := dockerAPI("POST", "/containers/"+inst.ContainerName+"/restart", nil)
		if st == http.StatusOK || st == http.StatusNoContent {
			return true, ""
		}
		return false, l.M(fmt.Sprintf("frpc n'a pas redémarré (Docker HTTP %d) : redémarrez-le depuis son tableau de bord.", st),
			fmt.Sprintf("frpc did not restart (Docker HTTP %d): restart it from its dashboard.", st))
	}
	if ok, out := l.serviceAction(inst.Service, "restart"); ok {
		return true, ""
	} else {
		if out == "" {
			out = l.M("commande refusée", "command rejected")
		}
		return false, l.M("frpc n'a pas redémarré : "+out, "frpc did not restart: "+out)
	}
}

// moveProxyBlocks prépare puis écrit le déplacement. dryRun ne touche à rien.
// moveProxyBlocks prepares then writes the move. dryRun changes nothing.
func (l Lang) moveProxyBlocks(src, dst *Instance, names []string, dryRun bool) (J, error) {
	proxyMoveMu.Lock()
	defer proxyMoveMu.Unlock()

	m, err := l.buildProxyMove(src, dst, names)
	if err != nil {
		return nil, err
	}
	if dryRun {
		return m.planJSON(), nil
	}

	if ok, msg, _ := l.writeInstanceConfig(m.src, m.srcNext); !ok {
		l.writeInstanceConfig(m.src, m.srcContent)
		return nil, errors.New(l.M("Rien n'a été écrit : "+msg, "Nothing was written: "+msg))
	}
	if ok, msg, _ := l.writeInstanceConfig(m.dst, m.dstNext); !ok {
		// Restaure les deux fichiers : le premier a déjà été modifié.
		// Restore both files: the first one has already been changed.
		l.writeInstanceConfig(m.src, m.srcContent)
		l.writeInstanceConfig(m.dst, m.dstContent)
		return nil, errors.New(l.M("Rien n'a été écrit : "+msg, "Nothing was written: "+msg))
	}
	invalidateCache(true)

	// La source d'abord : sur le même frps, elle libère le nom et le port avant
	// que la cible ne les ouvre.
	// Source first: on the same frps, it releases the name and port before the
	// target opens them.
	srcRestarted, srcWarn := l.restartMovedInstance(m.src)
	dstRestarted, dstWarn := false, ""
	if !m.srcRunning || srcRestarted {
		dstRestarted, dstWarn = l.restartMovedInstance(m.dst)
	}
	warnings := []string{}
	for _, w := range []string{srcWarn, dstWarn} {
		if w != "" {
			warnings = append(warnings, w)
		}
	}
	msg := l.M("Tunnel "+strings.Join(m.names, ", ")+" déplacé vers "+m.dst.ID+".",
		"Tunnel "+strings.Join(m.names, ", ")+" moved to "+m.dst.ID+".")
	return J{
		"ok": true, "msg": msg,
		"source": m.src.ID, "target": m.dst.ID, "moved": m.names,
		"source_restarted": srcRestarted, "target_restarted": dstRestarted,
		"warning": strings.Join(warnings, " "),
	}, nil
}

func init() {
	// Déplacement : le corps donne l'instance cible et les noms réels des blocs
	// [[proxies]] (une paire TCP + UDP en a deux). dry_run prépare seulement.
	// Move: the body gives the target instance and the real [[proxies]] block
	// names (a TCP + UDP pair has two). dry_run only prepares.
	route("POST /api/instance/{iid}/proxies/move", "api_instance_proxies_move",
		perm(P("config.write", "instances.control"), func(c *Ctx) {
			detectFrp(false)
			src := getInstance(c.Param("iid"))
			if src == nil || src.Type != "frpc" {
				c.Fail(http.StatusNotFound, c.M("Instance frpc inconnue", "Unknown frpc instance"))
				return
			}
			to := str(c.Body(), "to", "")
			if to == "" {
				c.Fail(http.StatusBadRequest, c.M("Instance cible manquante.", "Target instance missing."))
				return
			}
			dst := getInstance(to)
			if dst == nil || dst.Type != "frpc" {
				c.Fail(http.StatusNotFound, c.M("Instance frpc cible inconnue : "+to,
					"Unknown target frpc instance: "+to))
				return
			}
			if !instanceAllowed(c.currentUser(), to) {
				c.forbidden(c.M("Accès refusé à cette instance", "Access to this instance is denied"))
				return
			}
			names := stringList(c.Body()["names"])
			if len(names) == 0 {
				c.Fail(http.StatusBadRequest, c.M("Aucun tunnel à déplacer.", "No tunnel to move."))
				return
			}
			res, err := c.Lang.moveProxyBlocks(src, dst, names, truthy(c.Body()["dry_run"]))
			if err != nil {
				c.Fail(http.StatusBadRequest, err.Error())
				return
			}
			c.JSON(res)
		}))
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

// instanceConfigText : texte et chemin de validation de la config d'une
// instance frpc (fichier monté pour un conteneur).
// instanceConfigText: text and validation path of an frpc instance's config
// (mounted file for a container).
func instanceConfigText(inst *Instance) (string, string, bool) {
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
