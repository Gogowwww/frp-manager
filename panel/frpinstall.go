// GitHub (API et site en repli), versions, téléchargement vérifié et
// installation des binaires frp.

package main

import (
	"archive/tar"
	"archive/zip"
	"compress/flate"
	"compress/gzip"
	"crypto/sha256"
	"crypto/subtle"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	panelGitHubRepo = "Gogowwww/frp-manager"
	panelGitHubAPI  = "https://api.github.com/repos/" + panelGitHubRepo + "/releases/latest"

	frpReleaseDownload = "https://github.com/fatedier/frp/releases/download/{tag}/{filename}"
	frpChecksumsFile   = "frp_sha256_checksums.txt" // joint à chaque release de fatedier/frp
	downloadMaxBytes   = 100 << 20                  // archive frp : ~15 Mo
	archiveMaxMembers  = 1000
	// Sommes épinglées (Réglages) : fichier complet d'une release, plafonné.
	// Pinned sums (Settings): a release's whole file, capped.
	frpChecksumsMaxBytes = 64 << 10
	frpChecksumsMaxLines = 500
)

// Taille décompressée maximale d'une archive frp (bombe de décompression)
var archiveMaxUnpacked int64 = 300 << 20

var (
	versionSources = [][2]string{
		{"github", "https://api.github.com/repos/fatedier/frp/releases/latest"},
		// Le site lui-même (redirection de /releases/latest) : pas soumis au quota de l'API
		{"github.com", "https://github.com/fatedier/frp/releases/latest"},
	}
	// Miroirs TIERS, essayés seulement si github.com échoue et si download_mirrors
	// est vrai (Réglages) : ils voient passer et pourraient modifier le fichier, d'où
	// la vérification par la somme SHA-256 publiée avec chaque release de frp.
	thirdPartyMirrors = []string{
		"https://mirror.ghproxy.com/" + frpReleaseDownload,
		"https://ghfast.top/" + frpReleaseDownload,
		"https://gh-proxy.com/" + frpReleaseDownload,
	}
	frpBinaries = []string{"frps", "frpc"}
)

func buildDownloadMirrors(tag, filename string) []string {
	tpls := []string{frpReleaseDownload}
	if mirrorsAllowed() {
		tpls = append(tpls, thirdPartyMirrors...)
	}
	out := make([]string, len(tpls))
	for i, t := range tpls {
		out[i] = strings.NewReplacer("{tag}", tag, "{filename}", filename).Replace(t)
	}
	return out
}

func isThirdParty(url string) bool { return !strings.HasPrefix(url, "https://github.com/") }

func urlHost(url string) string {
	parts := strings.SplitN(url, "/", 4)
	if len(parts) >= 3 {
		return parts[2]
	}
	return url
}

// ── GitHub : l'API, et le site en repli ─────────────────────────────────────
// Sans compte, l'API n'accepte que 60 appels par heure et par adresse IP. Une
// fois ce quota épuisé, on ne la sollicite plus avant sa remise à zéro et on lit
// les mêmes informations sur le site : redirection de /releases/latest et flux
// releases.atom.

var (
	ghMu           sync.Mutex
	ghBlockedUntil float64
)

// httpGet : GET HTTP simple, remplaçable dans les tests.
// httpGet: plain HTTP GET, replaceable in tests.
var httpGet = func(url string, timeout time.Duration, headers map[string]string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "frp-manager")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return (&http.Client{Timeout: timeout}).Do(req)
}

// ghAPI : GET sur l'API GitHub (chemin ou URL complète) → JSON.
func ghAPI(l Lang, path string, timeout time.Duration) (any, error) {
	ghMu.Lock()
	blocked := nowFunc() < ghBlockedUntil
	ghMu.Unlock()
	if blocked {
		return nil, errors.New(l.M("quota de l'API GitHub épuisé, repli sur github.com", "GitHub API quota exhausted, falling back to github.com"))
	}
	url := path
	if !strings.HasPrefix(path, "http") {
		url = "https://api.github.com/" + path
	}
	resp, err := httpGet(url, timeout, map[string]string{"Accept": "application/vnd.github.v3+json"})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if (resp.StatusCode == 403 || resp.StatusCode == 429) && resp.Header.Get("X-RateLimit-Remaining") == "0" {
		ghMu.Lock()
		if reset, err := strconv.ParseFloat(resp.Header.Get("X-RateLimit-Reset"), 64); err == nil {
			ghBlockedUntil = reset
		} else {
			ghBlockedUntil = nowFunc() + 3600
		}
		ghMu.Unlock()
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var data any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&data); err != nil {
		return nil, err
	}
	return data, nil
}

var latestTagRe = regexp.MustCompile(`/releases/tag/([^/?#]+)$`)

// ghWebLatestTag : tag de la release « latest » d'un dépôt, lu sur le site.
func ghWebLatestTag(l Lang, repo string, timeout time.Duration) (string, error) {
	req, _ := http.NewRequest(http.MethodHead, "https://github.com/"+repo+"/releases/latest", nil)
	req.Header.Set("User-Agent", "frp-manager")
	client := &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	if m := latestTagRe.FindStringSubmatch(resp.Header.Get("Location")); m != nil {
		return m[1], nil
	}
	return "", errors.New(l.M(fmt.Sprintf("github.com : pas de release « latest » pour %s (HTTP %d)", repo, resp.StatusCode),
		fmt.Sprintf("github.com: no \"latest\" release for %s (HTTP %d)", repo, resp.StatusCode)))
}

var atomTagRe = regexp.MustCompile(`/releases/tag/([^"'<>\s]+)`)

// ghWebTags : tags des releases publiées (pré-releases comprises), du flux releases.atom.
func ghWebTags(repo string, timeout time.Duration) ([]string, error) {
	resp, err := httpGet("https://github.com/"+repo+"/releases.atom", timeout, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var tags []string
	seen := map[string]bool{}
	for _, m := range atomTagRe.FindAllStringSubmatch(string(body), -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			tags = append(tags, m[1])
		}
	}
	return tags, nil
}

var (
	webLatestRe = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/releases/latest$`)
	frpTagRe    = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)
)

func fetchVersionSource(l Lang, url string) (string, error) {
	if m := webLatestRe.FindStringSubmatch(url); m != nil {
		return ghWebLatestTag(l, m[1], 12*time.Second)
	}
	data, err := ghAPI(l, url, 12*time.Second)
	if err != nil {
		return "", err
	}
	obj, _ := data.(map[string]any)
	if t := str(obj, "tag_name", ""); t != "" {
		return t, nil
	}
	return str(obj, "tag", ""), nil
}

// fetchLatestVersion → (version, tag, source) ; version vide si introuvable.
func fetchLatestVersion(l Lang) (string, string, string) {
	for _, s := range versionSources {
		tag, err := fetchVersionSource(l, s[1])
		// Le tag finit dans des adresses de téléchargement : format strict
		if err == nil && frpTagRe.MatchString(tag) {
			return strings.TrimPrefix(tag, "v"), tag, s[0]
		}
	}
	return "", "", l.M("toutes les sources inaccessibles", "all sources unreachable")
}

// ── Versions (semver simplifié) ─────────────────────────────────────────────

var versionRe = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.]+))?$`)

type versionKey struct {
	core    [3]int
	release bool // une pré-release passe avant la release du même numéro
	pre     []string
}

func parseVersion(v string) *versionKey {
	m := versionRe.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return nil
	}
	k := &versionKey{}
	for i := 0; i < 3; i++ {
		k.core[i], _ = strconv.Atoi(m[i+1])
	}
	if m[4] == "" {
		k.release = true
	} else {
		k.pre = strings.Split(m[4], ".")
	}
	return k
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// cmpVersionKey : <0, 0, >0 (identifiants numériques avant les textuels, comme semver).
func cmpVersionKey(a, b *versionKey) int {
	for i := 0; i < 3; i++ {
		if a.core[i] != b.core[i] {
			if a.core[i] < b.core[i] {
				return -1
			}
			return 1
		}
	}
	if a.release != b.release {
		if a.release {
			return 1
		}
		return -1
	}
	for i := 0; i < len(a.pre) && i < len(b.pre); i++ {
		pa, pb := a.pre[i], b.pre[i]
		da, db := isDigits(pa), isDigits(pb)
		switch {
		case da && db:
			na, _ := strconv.Atoi(pa)
			nb, _ := strconv.Atoi(pb)
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
		case da != db:
			if da {
				return -1
			}
			return 1
		default:
			if c := strings.Compare(pa, pb); c != 0 {
				return c
			}
		}
	}
	return len(a.pre) - len(b.pre)
}

// isPrereleaseVersion : tout ce qui n'est pas une release X.Y.Z.
func isPrereleaseVersion(v string) bool {
	k := parseVersion(v)
	return k == nil || !k.release
}

func versionNewer(candidate, current string) bool {
	a, b := parseVersion(candidate), parseVersion(current)
	return a != nil && b != nil && cmpVersionKey(a, b) > 0
}

// ── Téléchargement vérifié ──────────────────────────────────────────────────

var checksumLineRe = regexp.MustCompile(`^\s*([0-9a-fA-F]{64})\s+\*?(\S+)\s*$`)

// parseChecksums : fichier au format sha256sum → {nom: empreinte}.
func parseChecksums(text string) map[string]string {
	sums := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if m := checksumLineRe.FindStringSubmatch(strings.TrimRight(line, "\r")); m != nil {
			sums[m[2]] = strings.ToLower(m[1])
		}
	}
	return sums
}

// pinnedFrpChecksums : sommes épinglées par l'administrateur (Réglages →
// Téléchargements), au format du fichier frp_sha256_checksums.txt.
// pinnedFrpChecksums: sums pinned by the administrator (Settings → Downloads),
// in the frp_sha256_checksums.txt file format.
func pinnedFrpChecksums() map[string]string {
	text, _ := cfg()["frp_checksums"].(string)
	return parseChecksums(text)
}

// normalizeFrpChecksums : texte saisi dans les Réglages → lignes « empreinte
// nom » normalisées. Toute ligne non vide doit être au format sha256sum : une
// faute de copie est signalée plutôt qu'ignorée en silence.
// normalizeFrpChecksums: text entered in Settings → normalized “digest name”
// lines. Every non-empty line must use the sha256sum format: a copy/paste
// mistake is reported instead of silently ignored.
func normalizeFrpChecksums(text string) (string, bool) {
	if len(text) > frpChecksumsMaxBytes {
		return "", false
	}
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		m := checksumLineRe.FindStringSubmatch(line)
		if m == nil {
			return "", false
		}
		lines = append(lines, strings.ToLower(m[1])+"  "+m[2])
		if len(lines) > frpChecksumsMaxLines {
			return "", false
		}
	}
	return strings.Join(lines, "\n"), true
}

// fetchFrpChecksums : sommes SHA-256 de la release → {nom: empreinte}.
// Seule une source de confiance compte : github.com (l'asset publié avec la
// release) ou les sommes épinglées dans les Réglages. Un miroir tiers ne
// fournit jamais la somme qui vérifie l'archive : il pourrait sinon modifier
// les deux et l'installation ne verrait rien.
// fetchFrpChecksums: SHA-256 sums of the release → {name: digest}.
// Only a trusted source counts: github.com (the asset published with the
// release) or the sums pinned in Settings. A third-party mirror never provides
// the sum that verifies the archive: it could otherwise alter both and the
// install would not notice.
func fetchFrpChecksums(l Lang, tag string, logf func(string)) map[string]string {
	url := strings.NewReplacer("{tag}", tag, "{filename}", frpChecksumsFile).Replace(frpReleaseDownload)
	if resp, err := httpGet(url, 30*time.Second, nil); err == nil {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1_000_000))
		resp.Body.Close()
		if resp.StatusCode < 400 {
			if sums := parseChecksums(string(body)); len(sums) > 0 {
				return sums
			}
		}
	}
	if sums := pinnedFrpChecksums(); len(sums) > 0 {
		logf(l.M("[INFO] Sommes de contrôle épinglées dans les Réglages utilisées (aucune obtenue depuis github.com)",
			"[INFO] Using checksums pinned in Settings (none obtained from github.com)"))
		return sums
	}
	return map[string]string{}
}

// downloadToTemp : fichier temporaire → (chemin, sha256). Taille plafonnée.
func downloadToTemp(l Lang, url, suffix string, maxBytes int64) (string, string, error) {
	resp, err := httpGet(url, 120*time.Second, nil)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	tmp, err := os.CreateTemp("", "frpm-*"+suffix)
	if err != nil {
		return "", "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, maxBytes+1))
	tmp.Close()
	if err == nil && n > maxBytes {
		err = errors.New(l.M(fmt.Sprintf("fichier plus gros que %d Mo", maxBytes>>20), fmt.Sprintf("file larger than %d MB", maxBytes>>20)))
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", "", err
	}
	return tmp.Name(), hex.EncodeToString(h.Sum(nil)), nil
}

// frpArchive : nom du fichier de la release pour cette plateforme (.zip de la
// release Windows, .tar.gz sinon).
// frpArchive: release file name for this platform (.zip from the Windows
// release, .tar.gz otherwise).
func frpArchive(version string) string {
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("frp_%s_windows_%s.zip", version, getArch())
	}
	return fmt.Sprintf("frp_%s_linux_%s.tar.gz", version, getArch())
}

// downloadArchive : archive frp téléchargée ET vérifiée (SHA-256) → (chemin, nom).
func downloadArchive(l Lang, version, tag string, logf func(string)) (string, string) {
	filename := frpArchive(version)
	sums := fetchFrpChecksums(l, tag, logf)
	expected := sums[filename]
	if expected == "" {
		logf(l.M("[WARN] Aucune somme de contrôle publiée ou épinglée pour "+filename+" : seule l'archive de github.com peut être utilisée, sans vérification",
			"[WARN] No published or pinned checksum for "+filename+": only github.com's archive can be used, without verification"))
	}
	if !mirrorsAllowed() {
		logf(l.M("[INFO] Miroirs tiers désactivés : github.com uniquement", "[INFO] Third-party mirrors disabled: github.com only"))
	}
	for _, url := range buildDownloadMirrors(tag, filename) {
		source, third := urlHost(url), isThirdParty(url)
		if third && expected == "" {
			logf(l.M("[WARN] "+source+" ignoré : un miroir tiers n'est utilisé qu'avec une somme de contrôle de confiance (github.com ou épinglée)",
				"[WARN] "+source+" skipped: a third-party mirror is only used with a trusted checksum (github.com or pinned)"))
			continue
		}
		msg := l.M("[INFO] Tentative : "+source+" …", "[INFO] Trying "+source+"…")
		if third {
			msg += l.M(" (miroir tiers)", " (third-party mirror)")
		}
		logf(msg)
		path, digest, err := downloadToTemp(l, url, ".tar.gz", downloadMaxBytes)
		if err != nil {
			logf("[WARN] " + source + " : " + err.Error())
			continue
		}
		if expected != "" && subtle.ConstantTimeCompare([]byte(digest), []byte(expected)) != 1 {
			os.Remove(path)
			logf(l.M("[ERROR] "+source+" : somme SHA-256 différente de celle publiée, fichier rejeté",
				"[ERROR] "+source+": SHA-256 differs from the published one, file rejected"))
			continue
		}
		if expected != "" {
			logf(l.M("[OK] Téléchargé depuis "+source+", SHA-256 vérifiée", "[OK] Downloaded from "+source+", SHA-256 verified"))
		} else {
			logf(l.M("[OK] Téléchargé depuis "+source+" (non vérifié)", "[OK] Downloaded from "+source+" (not verified)"))
		}
		return path, filename
	}
	if expected == "" {
		logf(l.M("[ERROR] github.com n'a fourni ni archive ni somme de contrôle pour "+filename+" ; aucun miroir tiers n'est utilisé sans somme de contrôle de confiance. Collez la ligne correspondante de frp_sha256_checksums.txt dans Réglages → Téléchargements, ou réessayez quand GitHub répond.",
			"[ERROR] github.com provided neither an archive nor a checksum for "+filename+"; no third-party mirror is used without a trusted checksum. Paste the matching frp_sha256_checksums.txt line in Settings → Downloads, or retry when GitHub responds."))
	} else {
		logf(l.M("[ERROR] Aucune source n'a fourni "+filename+" avec la somme attendue.",
			"[ERROR] No source provided "+filename+" with the expected checksum."))
	}
	return "", filename
}

// stopRunningFrpServices arrête les services actifs qui lancent l'un des
// programmes bins → services stoppés (à redémarrer).
func stopRunningFrpServices(bins []string) []string {
	if standalone {
		// Programmes lancés par le panel / Programs run by the panel
		running := standaloneRunning(bins)
		for _, id := range running {
			procFor(id).stop(systemLang())
		}
		return running
	}
	_, out, _ := runCmd([]string{"systemctl", "list-units", "--type=service", "--state=active", "--no-pager", "--plain", "--no-legend"})
	var running []string
	for _, line := range strings.Split(out, "\n") {
		parts := strings.Fields(line)
		if len(parts) == 0 {
			continue
		}
		unit := strings.Trim(parts[0], "●▶ ")
		if !strings.HasSuffix(unit, ".service") {
			continue
		}
		_, prop, _ := runCmd([]string{"systemctl", "show", unit, "--property=ExecStart", "--value"})
		for _, b := range bins {
			if strings.Contains(prop, "/"+b) {
				running = append(running, strings.TrimSuffix(unit, ".service"))
				break
			}
		}
	}
	for _, svc := range running {
		runCmd([]string{"systemctl", "stop", svc})
	}
	return running
}

// frpServiceAlive : le service frp svc tourne encore (ou démarre).
// frpServiceAlive: the frp service svc is still running (or starting).
func frpServiceAlive(svc string) bool {
	if standalone {
		return procFor(svc).status(false)["running"] == true
	}
	_, out, _ := runCmd([]string{"systemctl", "is-active", svc})
	s := strings.TrimSpace(out)
	return s == "active" || s == "activating"
}

// frpServicePort : port de contrôle du frps lancé par le service svc, 0 si inconnu.
// frpServicePort: control port of the frps run by the svc service, 0 if unknown.
func frpServicePort(svc string) int {
	if standalone {
		return frpsControlPort(standaloneInstances()[svc])
	}
	for _, inst := range instancesSnapshot() {
		if inst.Source == "systemd" && inst.Service == svc {
			return frpsControlPort(inst)
		}
	}
	return 0
}

// posixParts : composants d'un chemin d'archive (sans « . » ni vides).
func posixParts(name string) []string {
	var parts []string
	for _, p := range strings.Split(name, "/") {
		if p != "" && p != "." {
			parts = append(parts, p)
		}
	}
	return parts
}

// elfMachines : processeur ELF attendu pour chaque GOARCH (absent : pas vérifié).
// elfMachines: expected ELF processor for each GOARCH (missing: not checked).
var elfMachines = map[string]elf.Machine{
	"amd64": elf.EM_X86_64, "386": elf.EM_386, "arm64": elf.EM_AARCH64, "arm": elf.EM_ARM,
	"riscv64": elf.EM_RISCV, "loong64": elf.EM_LOONGARCH, "s390x": elf.EM_S390,
	"ppc64le": elf.EM_PPC64, "mips": elf.EM_MIPS, "mipsle": elf.EM_MIPS,
	"mips64": elf.EM_MIPS, "mips64le": elf.EM_MIPS,
}

// extractFrpBinaries extrait frps/frpc d'une archive .tar.gz dans dest : chemins
// absolus ou avec « .. », liens et fichiers spéciaux refusés, taille
// décompressée plafonnée (bombe de décompression). → {nom: chemin extrait}.
// isFlateErr : flux deflate corrompu (erreur du paquet compress/flate)
// isFlateErr: corrupt deflate stream (compress/flate error)
func isFlateErr(err error) bool {
	var ce flate.CorruptInputError
	var ie flate.InternalError
	return errors.As(err, &ce) || errors.As(err, &ie)
}

func extractFrpBinaries(l Lang, archive, dest string) (map[string]string, error) {
	// Release Windows : archive .zip (MZ), pas .tar.gz (ELF)
	// Windows release: a .zip archive (MZ), not .tar.gz (ELF)
	if f, err := os.Open(archive); err == nil {
		head := make([]byte, 4)
		io.ReadFull(f, head)
		f.Close()
		if string(head) == "PK\x03\x04" {
			return extractFrpZip(l, archive, dest)
		}
	}
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// Fichier qui n'est pas un .tar.gz, tronqué ou abîmé
	// File that is not a .tar.gz, truncated or damaged
	unreadable := func(err error) error {
		// Détail en français pour les erreurs connues de Go
		// Detail in French for the known Go errors
		fr := err.Error()
		switch {
		case isFlateErr(err):
			fr = "flux compressé abîmé"
		case errors.Is(err, gzip.ErrHeader):
			fr = "en-tête gzip invalide"
		case errors.Is(err, gzip.ErrChecksum):
			fr = "somme de contrôle gzip invalide"
		case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
			fr = "fin de fichier inattendue"
		case errors.Is(err, tar.ErrHeader):
			fr = "en-tête tar invalide"
		}
		return errors.New(l.M("archive illisible (pas un .tar.gz valide, tronquée ou abîmée) : "+fr,
			"unreadable archive (not a valid .tar.gz, truncated or damaged): "+err.Error()))
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, unreadable(err)
	}
	tr := tar.NewReader(gz)
	found := map[string]string{}
	var total int64
	count := 0
	isBin := func(b string) bool { return b == "frps" || b == "frpc" }
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			// Fin du tar : le reste du flux gzip est lu pour vérifier sa somme
			// de contrôle (archive coupée ou altérée).
			// End of the tar: the rest of the gzip stream is read to check its
			// checksum (cut or altered archive).
			rest, err := io.Copy(io.Discard, io.LimitReader(gz, archiveMaxUnpacked-total+1))
			if err != nil {
				return nil, unreadable(err)
			}
			if total+rest > archiveMaxUnpacked {
				return nil, errors.New(l.M("archive refusée : trop volumineuse une fois décompressée", "archive rejected: too large once decompressed"))
			}
			break
		}
		if err != nil {
			return nil, unreadable(err)
		}
		count++
		if count > archiveMaxMembers {
			return nil, errors.New(l.M("archive refusée : trop d'entrées", "archive rejected: too many entries"))
		}
		parts := posixParts(hdr.Name)
		hasDotDot := false
		for _, p := range parts {
			if p == ".." {
				hasDotDot = true
			}
		}
		if strings.HasPrefix(hdr.Name, "/") || strings.HasPrefix(hdr.Name, "\\") || hasDotDot || strings.Contains(hdr.Name, "\\") {
			return nil, errors.New(l.M("archive refusée : chemin suspect « "+hdr.Name+" »", "archive rejected: suspicious path “"+hdr.Name+"”"))
		}
		base := ""
		if len(parts) > 0 {
			base = parts[len(parts)-1]
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			if isBin(base) {
				return nil, errors.New(l.M("archive refusée : "+hdr.Name+" est un lien", "archive rejected: "+hdr.Name+" is a link"))
			}
			continue
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA && hdr.Typeflag != tar.TypeCont {
			continue // dossiers, périphériques, FIFO : ignorés
		}
		total += hdr.Size
		if total > archiveMaxUnpacked {
			return nil, errors.New(l.M("archive refusée : trop volumineuse une fois décompressée", "archive rejected: too large once decompressed"))
		}
		if !isBin(base) || len(parts) > 2 || found[base] != "" {
			continue
		}
		out := filepath.Join(dest, base)
		w, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
		if err != nil {
			return nil, err
		}
		n, err := io.Copy(w, io.LimitReader(tr, hdr.Size+1))
		w.Close()
		if err != nil {
			return nil, unreadable(err)
		}
		if n > hdr.Size {
			return nil, errors.New(l.M("archive refusée : taille incohérente", "archive rejected: inconsistent size"))
		}
		head := make([]byte, 4)
		if r, err := os.Open(out); err == nil {
			io.ReadFull(r, head)
			r.Close()
		}
		if string(head) != "\x7fELF" {
			return nil, errors.New(l.M("archive refusée : "+hdr.Name+" n'est pas un exécutable Linux",
				"archive rejected: "+hdr.Name+" is not a Linux executable"))
		}
		// En-tête ELF lisible et du processeur de cette machine : un programme
		// d'une autre architecture ne démarrerait pas une fois installé.
		// Readable ELF header for this machine's processor: a program for another
		// architecture would not start once installed.
		ef, err := elf.Open(out)
		if err != nil {
			return nil, errors.New(l.M("archive refusée : "+hdr.Name+" n'est pas un exécutable Linux",
				"archive rejected: "+hdr.Name+" is not a Linux executable"))
		}
		machine := ef.Machine
		ef.Close()
		if want, ok := elfMachines[runtime.GOARCH]; ok && machine != want {
			return nil, errors.New(l.M("archive refusée : "+hdr.Name+" est prévu pour un autre processeur ("+machine.String()+", ici "+runtime.GOARCH+")",
				"archive rejected: "+hdr.Name+" is built for another processor ("+machine.String()+", here "+runtime.GOARCH+")"))
		}
		found[base] = out
	}
	return found, nil
}

// extractFrpZip : frps.exe et frpc.exe d'une archive .zip (release Windows) →
// {nom sans extension: chemin extrait}. Mêmes refus que pour le tar.gz :
// chemins absolus ou avec « .. », liens, taille décompressée plafonnée.
// extractFrpZip: frps.exe and frpc.exe from a .zip archive (Windows release) →
// {name without extension: extracted path}. Same rejections as for the tar.gz:
// absolute or “..” paths, links, capped decompressed size.
func extractFrpZip(l Lang, archive, dest string) (map[string]string, error) {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return nil, errors.New(l.M("archive illisible (pas un .zip valide, tronquée ou abîmée) : "+err.Error(),
			"unreadable archive (not a valid .zip, truncated or damaged): "+err.Error()))
	}
	defer zr.Close()
	found := map[string]string{}
	var total int64
	for i, f := range zr.File {
		if i >= archiveMaxMembers {
			return nil, errors.New(l.M("archive refusée : trop d'entrées", "archive rejected: too many entries"))
		}
		if strings.HasPrefix(f.Name, "/") || strings.Contains(f.Name, "..") || strings.Contains(f.Name, "\\") {
			return nil, errors.New(l.M("archive refusée : chemin suspect « "+f.Name+" »", "archive rejected: suspicious path “"+f.Name+"”"))
		}
		parts := posixParts(f.Name)
		if len(parts) == 0 {
			continue
		}
		base := parts[len(parts)-1]
		name := strings.TrimSuffix(base, ".exe")
		if (name != "frps" && name != "frpc") || len(parts) > 2 || found[name] != "" {
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New(l.M("archive refusée : "+f.Name+" est un lien", "archive rejected: "+f.Name+" is a link"))
		}
		total += int64(f.UncompressedSize64)
		if total > archiveMaxUnpacked {
			return nil, errors.New(l.M("archive refusée : trop volumineuse une fois décompressée", "archive rejected: too large once decompressed"))
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		out := filepath.Join(dest, base)
		w, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
		if err != nil {
			rc.Close()
			return nil, err
		}
		n, err := io.Copy(w, io.LimitReader(rc, int64(f.UncompressedSize64)+1))
		rc.Close()
		w.Close()
		if err != nil {
			return nil, err
		}
		if n > int64(f.UncompressedSize64) {
			return nil, errors.New(l.M("archive refusée : taille incohérente", "archive rejected: inconsistent size"))
		}
		head := make([]byte, 2)
		if r, err := os.Open(out); err == nil {
			io.ReadFull(r, head)
			r.Close()
		}
		if string(head) != "MZ" {
			return nil, errors.New(l.M("archive refusée : "+f.Name+" n'est pas un exécutable Windows",
				"archive rejected: "+f.Name+" is not a Windows executable"))
		}
		found[name] = out
	}
	return found, nil
}

// installFile copie src vers dst par un fichier voisin renommé : jamais de
// binaire à moitié écrit, et pas d'erreur « text file busy ».
func installFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".frpm-new"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		// Remplacement refusé (programme en cours, droits) : pas de fichier
		// temporaire laissé à côté du binaire.
		// Replacement refused (program running, rights): no temporary file left
		// next to the binary.
		os.Remove(tmp)
		return err
	}
	return nil
}

// installFromArchive installe les programmes only de l'archive (tous si nil) :
// seuls les services qui les lancent sont arrêtés puis redémarrés.
func installFromArchive(l Lang, archive, version string, only []string, logf func(string)) bool {
	bins := frpBinaries
	if only != nil {
		bins = only
	}
	logf(l.M("[INFO] Extraction …", "[INFO] Extracting…"))
	tmpdir, err := os.MkdirTemp("", "frpm-extract-")
	if err != nil {
		logf("[ERROR] " + err.Error())
		return false
	}
	defer os.RemoveAll(tmpdir)
	extracted, err := extractFrpBinaries(l, archive, tmpdir)
	if err != nil {
		logf(l.M("[ERROR] "+err.Error()+" ; rien n'est installé, les services continuent.",
			"[ERROR] "+err.Error()+"; nothing is installed, the services keep running."))
		return false
	}
	// Archive vérifiée AVANT d'arrêter quoi que ce soit : une archive illisible,
	// tronquée ou incomplète ne coupe pas les tunnels pour rien.
	// Archive checked BEFORE stopping anything: an unreadable, truncated or
	// incomplete archive does not cut the tunnels for nothing.
	for _, b := range bins {
		if extracted[b] == "" {
			logf(l.M("[ERROR] "+b+" absent de l'archive : rien n'est installé, les services continuent.",
				"[ERROR] "+b+" missing from the archive: nothing is installed, the services keep running."))
			return false
		}
	}
	logf(l.M("[INFO] Arrêt des services frp …", "[INFO] Stopping frp services…"))
	running := stopRunningFrpServices(bins)
	if len(running) > 0 {
		list := strings.Join(running, ", ")
		logf(l.M("[INFO] Stoppés : "+list, "[INFO] Stopped: "+list))
	}
	defer func() {
		if len(running) > 0 {
			list := strings.Join(running, ", ")
			logf(l.M("[INFO] Redémarrage : "+list+" …", "[INFO] Restarting: "+list+"…"))
			// frps d'abord, et frpc seulement une fois frps à l'écoute
			// frps first, and frpc only once frps is listening
			start := func(svc string) (bool, string) {
				var ok bool
				var e string
				if standalone {
					ok, e = l.standaloneAction(svc, "start")
				} else {
					ok, _, e = runCmd([]string{"systemctl", "start", svc})
				}
				if ok {
					return true, svc
				}
				return false, svc + " : " + e
			}
			startServersFirst(l, running, start, frpServiceAlive, frpServicePort,
				func(level, msg string) { logf(level + " " + msg) })
		}
	}()
	var installed []string
	os.MkdirAll(frpBinDir, 0o755) // dossier persistant du mode autonome / standalone mode persistent folder
	for _, b := range bins {
		src := extracted[b]
		dst := filepath.Join(frpBinDir, binFile(b))
		if err := installFile(src, dst, 0o755); err != nil {
			logf("[ERROR] " + err.Error())
			return false
		}
		logf("[INFO] " + b + " → " + dst)
		installed = append(installed, b)
	}
	if len(installed) == 0 {
		logf(l.M("[ERROR] Aucun binaire trouvé dans l'archive.", "[ERROR] No binary found in the archive."))
		return false
	}
	os.MkdirAll(frpConfDir, 0o755)
	os.MkdirAll(frpLogDir, 0o755)
	// On ne crée PAS de configs par défaut : l'utilisateur les gère lui-même
	st := loadState()
	// Un seul programme réinstallé ne dit rien de la version de l'autre
	if only == nil || !truthy(st["installed_version"]) {
		st["installed_version"] = version
	}
	st["last_update_check"] = time.Now().Format("2006-01-02T15:04:05.000000")
	st["last_update_result"] = "Installed " + version
	if err := saveState(st); err != nil {
		logf("[WARN] " + err.Error())
	}
	invalidateCache(true)
	name := "frp"
	if only != nil {
		name = strings.Join(installed, ", ")
	}
	logf(l.M("[OK] "+name+" "+version+" installé.", "[OK] "+name+" "+version+" installed."))
	webhookEmit("update.frp_installed", [2]string{name + " " + version + " installé", name + " " + version + " installed"},
		[2]string{name + " " + version + " a été installé depuis le panel.", name + " " + version + " was installed from the panel."},
		version, J{"version": version, "binaries": installed})
	return true
}

// installFrpCLI : frp-manager --install-frp, installe la dernière version de frp
// si frps/frpc manquent (utilisé par install.sh). → code de sortie.
func installFrpCLI() int {
	l := systemLang()
	if fileExists(filepath.Join(frpBinDir, binFile("frps"))) && fileExists(filepath.Join(frpBinDir, binFile("frpc"))) {
		fmt.Println(l.M("frps et frpc sont déjà installés.", "frps and frpc are already installed."))
		return 0
	}
	version, tag, _ := fetchLatestVersion(l)
	if version == "" {
		fmt.Println(l.M("[ERROR] Dernière version de frp introuvable (réseau ?).", "[ERROR] Could not find the latest frp version (network?)."))
		return 1
	}
	logf := func(s string) { fmt.Println(s) }
	tmp, _ := downloadArchive(l, version, tag, logf)
	if tmp == "" {
		return 1
	}
	defer os.Remove(tmp)
	if installFromArchive(l, tmp, version, nil, logf) {
		return 0
	}
	return 1
}
