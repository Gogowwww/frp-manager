// Jetons par compte : liens de connexion (une adresse qui ouvre une session,
// après confirmation) et jetons d'API (en-tête Authorization: Bearer). Le
// secret n'est jamais enregistré en clair : seule son empreinte SHA-256 l'est,
// avec un identifiant qui permet de retrouver la fiche sans parcourir la liste.
// Per-account tokens: sign-in links (an address that opens a session, after a
// confirmation page) and API tokens (Authorization: Bearer header). The secret
// is never stored in clear text: only its SHA-256 digest is, with an identifier
// that finds the record without scanning the list.

package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	apiTokensKey  = "api_tokens"
	loginLinksKey = "login_links"
	loginLinkPath = "/login/link/"

	// tokensMax : jetons (ou liens) gardés par compte, dans chaque table.
	// tokensMax: tokens (or links) kept per account, in each table.
	tokensMax = 20

	loginLinkDefaultDays = 30
	loginLinkMaxDays     = 365
	loginLinkNeverMax    = 1 // liens sans expiration par compte / never-expiring links per account

	// loginLinkCookie : preuve que la page de confirmation a bien été ouverte
	// dans ce navigateur. Sans elle, un autre site pourrait poster le lien d'un
	// attaquant et connecter la victime à ce compte (CSRF de connexion).
	// loginLinkCookie: proof that the confirmation page was opened in this
	// browser. Without it, another site could post an attacker's link and sign
	// the victim in to that account (login CSRF).
	loginLinkCookie     = "loginlink_confirm"
	loginLinkCookiePath = "/login/link"
	loginLinkTTL        = 10 * time.Minute

	// tokenSeenGap : intervalle minimal entre deux notes de « dernière
	// utilisation » en mémoire (le fichier n'est pas réécrit à chaque requête).
	// tokenSeenGap: minimum interval between two in-memory "last used" marks
	// (the file is not rewritten on every request).
	tokenSeenGap = 5 * time.Minute
)

const (
	apiTokenPrefix  = "fma_"
	loginLinkPrefix = "fml_"
)

var tokenIDRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

// loginLinksMu : sérialise la vérification du quota et l'écriture, pour qu'un
// double envoi simultané ne crée pas deux liens permanents.
// loginLinksMu: serializes the quota check and the write, so a simultaneous
// double submit does not create two permanent links.
var loginLinksMu sync.Mutex

// tokenKind : où les jetons de ce genre vivent et ce qui les distingue dans une
// URL ou un en-tête.
// tokenKind: where tokens of this kind live and what identifies them in a URL
// or a header.
type tokenKind struct{ key, prefix string }

var (
	apiTokensKind  = tokenKind{key: apiTokensKey, prefix: apiTokenPrefix}
	loginLinksKind = tokenKind{key: loginLinksKey, prefix: loginLinkPrefix}
)

func tokenDigest(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// newTokenFor : identifiant court (12 caractères hexadécimaux) et secret de
// 256 bits ; le texte brut n'existe qu'ici, pour la réponse qui l'affiche.
// newTokenFor: short identifier (12 hexadecimal characters) and a 256-bit
// secret; the raw text only exists here, for the response that shows it.
func newTokenFor(k tokenKind) (id, secret, raw string) {
	id = tokenHex(6)
	secret = tokenURLSafe(32)
	return id, secret, k.prefix + id + "_" + secret
}

// splitToken : texte brut → (identifiant, secret). Le préfixe évite qu'un
// jeton d'un autre genre soit accepté par erreur.
// splitToken: raw text → (identifier, secret). The prefix keeps a token of
// another kind from being accepted by mistake.
func splitToken(raw, prefix string) (id, secret string, ok bool) {
	if !strings.HasPrefix(raw, prefix) {
		return "", "", false
	}
	id, secret, found := strings.Cut(raw[len(prefix):], "_")
	if !found || !tokenIDRe.MatchString(id) || len(secret) < 32 || len(secret) > 128 {
		return "", "", false
	}
	return id, secret, true
}

// tokensUpdate : mutation d'une table de jetons, enregistrée comme le reste de
// la configuration (même verrou : deux écritures ne se perdent pas).
// tokensUpdate: token table mutation, saved like the rest of the configuration
// (same lock: two writes do not get lost).
func tokensUpdate(key string, mutate func(tokens map[string]any)) error {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	tokens, _ := deepCopy(mapv(cfg(), key)).(map[string]any)
	if tokens == nil {
		tokens = map[string]any{}
	}
	mutate(tokens)
	_, err := cfgUpdateLocked(Cfg{key: tokens})
	return err
}

// tokenAccount : compte d'un jeton encore valable (compte actif, lien non
// expiré). La comparaison de l'empreinte est en temps constant.
// tokenAccount: account of a token that is still valid (active account, link
// not expired). The digest comparison is constant-time.
func tokenAccount(k tokenKind, raw string) (User, string, bool) {
	id, secret, ok := splitToken(raw, k.prefix)
	if !ok {
		return nil, "", false
	}
	rec, ok := mapv(cfg(), k.key)[id].(map[string]any)
	if !ok {
		return nil, "", false
	}
	if subtle.ConstantTimeCompare([]byte(tokenDigest(secret)), []byte(str(rec, "hash", ""))) != 1 {
		return nil, "", false
	}
	uid := str(rec, "uid", "")
	u := allUsers()[uid]
	if u == nil || !boolv(u, "enabled", true) {
		return nil, "", false
	}
	if k.key == loginLinksKey {
		// expires = 0 : lien sans expiration.
		// expires = 0: link that never expires.
		if exp := num(rec, "expires", 0); exp > 0 && exp <= float64(time.Now().Unix()) {
			return nil, "", false
		}
	}
	return u, id, true
}

// bearerToken : jeton de l'en-tête Authorization (présent, même illisible).
// bearerToken: token from the Authorization header (present, even unreadable).
func bearerToken(r *http.Request) (string, bool) {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if h == "" {
		return "", false
	}
	parts := strings.Fields(h)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", true
	}
	return parts[1], true
}

var (
	tokenTouchMu sync.Mutex
	tokenTouched = map[string]time.Time{}
)

// touchToken : note la dernière utilisation d'un jeton. En mémoire seulement,
// comme l'activité des sessions : le fichier n'est pas réécrit à chaque requête.
// touchToken: marks a token's last use. In memory only, like session activity:
// the file is not rewritten on every request.
func touchToken(k tokenKind, id string) {
	key := k.key + "\x00" + id
	now := time.Now()
	tokenTouchMu.Lock()
	if t, ok := tokenTouched[key]; ok && now.Sub(t) < tokenSeenGap {
		tokenTouchMu.Unlock()
		return
	}
	if len(tokenTouched) > 512 {
		tokenTouched = map[string]time.Time{}
	}
	tokenTouched[key] = now
	tokenTouchMu.Unlock()

	cfgMu.Lock()
	defer cfgMu.Unlock()
	tokens, _ := deepCopy(mapv(cfg(), k.key)).(map[string]any)
	rec, ok := tokens[id].(map[string]any)
	if !ok {
		return
	}
	rec["last_used"] = float64(now.Unix())
	next := copyCfg(cfg())
	next[k.key] = tokens
	setCfg(next)
}

// loginLinkExpiry : date d'expiration d'un lien ; 0 pour un lien sans
// expiration. Les valeurs positives sont bornées très loin dans le futur pour
// que le calcul ne déborde pas (la durée, elle, est plafonnée à l'enregistrement).
// loginLinkExpiry: a link's expiry date; 0 for a link that never expires.
// Positive values are clamped very far in the future so the computation cannot
// overflow (the duration itself is capped when the link is saved).
func loginLinkExpiry(days int) float64 {
	if days <= 0 {
		return 0
	}
	const maxDays = 3652058 // de 1970 à l'an 10000
	if days > maxDays {
		days = maxDays
	}
	return float64(time.Now().AddDate(0, 0, days).Unix())
}

// permanentLoginLinks : liens sans expiration d'un compte, hors except.
// permanentLoginLinks: an account's never-expiring links, except one.
func permanentLoginLinks(uid, except string) int {
	n := 0
	for id, v := range mapv(cfg(), loginLinksKey) {
		rec, ok := v.(map[string]any)
		if !ok || id == except || str(rec, "uid", "") != uid {
			continue
		}
		if num(rec, "expires", 0) == 0 {
			n++
		}
	}
	return n
}

// loginLinkValidity : durée demandée, ou lien permanent explicitement confirmé.
// Un lien permanent vaut un mot de passe : il faut le demander (never_expires)
// et il est limité à un par compte.
// loginLinkValidity: requested duration, or explicitly confirmed permanent link.
// A permanent link is worth a password: it must be requested (never_expires) and
// is limited to one per account.
func (l Lang) loginLinkValidity(data map[string]any, uid, except string) (int, bool, string) {
	days := intv(data, "days", loginLinkDefaultDays)
	if days == 0 {
		if !truthy(data["never_expires"]) {
			return 0, false, l.M("Pour un lien sans expiration, confirmez-le explicitement.",
				"For a link that never expires, confirm it explicitly.")
		}
		if permanentLoginLinks(uid, except) >= loginLinkNeverMax {
			return 0, false, l.M("Un seul lien sans expiration par compte : révoquez l'ancien, ou choisissez une durée.",
				"One link that never expires per account: revoke the old one, or choose a duration.")
		}
		return 0, true, ""
	}
	if days < 1 || days > loginLinkMaxDays {
		return 0, false, l.M(fmt.Sprintf("Validité : 1 à %d jours, ou sans expiration avec confirmation.", loginLinkMaxDays),
			fmt.Sprintf("Validity: 1 to %d days, or never with confirmation.", loginLinkMaxDays))
	}
	return days, false, ""
}

// pruneLoginLinks : retire les liens expirés au passage d'une écriture (les
// liens sans expiration restent).
// pruneLoginLinks: drops expired links when a write happens (links that never
// expire stay).
func pruneLoginLinks(tokens map[string]any) {
	now := float64(time.Now().Unix())
	for id, v := range tokens {
		rec, ok := v.(map[string]any)
		exp := num(rec, "expires", 0)
		if !ok || (exp > 0 && exp < now) {
			delete(tokens, id)
		}
	}
}

// tokenView : fiche telle que l'interface la reçoit (jamais l'empreinte).
// tokenView: record as the interface receives it (never the digest).
func tokenView(k tokenKind, id string, rec map[string]any) J {
	return J{"id": id, "name": str(rec, "name", ""), "prefix": k.prefix + id + "_…",
		"created": str(rec, "created", ""), "last_used": int64(num(rec, "last_used", 0)),
		"expires": int64(num(rec, "expires", 0))}
}

// tokenViews : jetons d'un compte, le plus récent d'abord. Les liens expirés ne
// sont pas listés.
// tokenViews: an account's tokens, most recent first. Expired links are not
// listed.
func tokenViews(k tokenKind, uid string) []J {
	out := []J{}
	now := float64(time.Now().Unix())
	for id, v := range mapv(cfg(), k.key) {
		rec, ok := v.(map[string]any)
		if !ok || str(rec, "uid", "") != uid {
			continue
		}
		if exp := num(rec, "expires", 0); k.key == loginLinksKey && exp > 0 && exp < now {
			continue
		}
		out = append(out, tokenView(k, id, rec))
	}
	sort.Slice(out, func(i, j int) bool { return pyStr(out[i]["created"]) > pyStr(out[j]["created"]) })
	return out
}

// sessionOnly : créer ou révoquer un identifiant de connexion depuis un jeton
// d'API rendrait la révocation inutile (un jeton volé s'en fabriquerait un
// autre). Ces routes demandent donc une session de navigateur.
// sessionOnly: creating or revoking a sign-in credential from an API token
// would defeat revocation (a stolen token would mint another one). These routes
// therefore require a browser session.
func (c *Ctx) sessionOnly() bool {
	if !c.apiToken {
		return true
	}
	c.forbidden(c.M("Cette action demande une session ouverte dans le navigateur, pas un jeton d'API.",
		"This action requires a signed-in browser session, not an API token."))
	return false
}

// confirmPassword : redemande le mot de passe du compte local avant de créer
// un identifiant durable (une session volée ne doit pas en fabriquer un).
// confirmPassword: asks for the local account's password again before creating
// a durable credential (a stolen session must not mint one).
func (c *Ctx) confirmPassword(u User, data map[string]any) bool {
	if u["source"] != "local" {
		return true
	}
	ip := c.RemoteIP()
	if wait := loginRetryAfter(ip); wait > 0 {
		c.tooManyAttempts(wait)
		return false
	}
	if ok, _ := verifyPassword(truncRunes(pyStrDefault(data, "current_password"), passwordMaxLength),
		str(u, "password_hash", "")); !ok {
		loginFailed(ip)
		c.Fail(http.StatusForbidden, c.M("Mot de passe actuel incorrect.", "Wrong current password."))
		return false
	}
	loginSucceeded(ip)
	return true
}

// loginLinkError : page de lien invalide, avec son code HTTP.
// loginLinkError: invalid-link page, with its HTTP status.
func (c *Ctx) loginLinkError(status int, msg string) {
	c.renderPage("loginlink.html", J{"link_ok": false, "link_error": true, "link_error_text": msg,
		"link_title": c.M("Connexion par lien", "Sign in with a link"),
		"link_back":  c.M("Aller à la connexion", "Go to sign-in")}, status)
}

// loginLinkPage : page de confirmation (aucune connexion sans le POST qui suit).
// loginLinkPage: confirmation page (no sign-in without the POST that follows).
func (c *Ctx) loginLinkPage(token string) {
	u, id, ok := tokenAccount(loginLinksKind, token)
	if !ok {
		c.loginLinkError(http.StatusNotFound, c.M("Ce lien de connexion est invalide ou a expiré.",
			"This sign-in link is invalid or has expired."))
		return
	}
	if cur := c.currentUser(); cur != nil && str(cur, "id", "") == str(u, "id", "") {
		c.Redirect("/")
		return
	}
	nonce := tokenURLSafe(16)
	exp := time.Now().Add(loginLinkTTL).Unix()
	payload, _ := json.Marshal(J{"id": id, "nonce": nonce, "exp": exp})
	http.SetCookie(c.W.ResponseWriter, &http.Cookie{Name: loginLinkCookie, Value: signValue("loginlink", payload),
		Path: loginLinkCookiePath, HttpOnly: true, Secure: sessionCookieSecure,
		SameSite: http.SameSiteStrictMode, MaxAge: int(loginLinkTTL.Seconds())})

	rec, _ := mapv(cfg(), loginLinksKey)[id].(map[string]any)
	expires := c.M("Jamais", "Never")
	if at := int64(num(rec, "expires", 0)); at > 0 {
		expires = time.Unix(at, 0).Format("2006-01-02 15:04")
	}
	c.renderPage("loginlink.html", J{
		"link_ok":    true,
		"link_error": false,
		"link_token": token,
		"link_nonce": nonce,
		"link_user":  str(u, "username", ""),
		"link_title": c.M("Connexion par lien", "Sign in with a link"),
		"link_intro": c.M("Ce lien ouvre ce compte sans mot de passe. Confirmez pour continuer.",
			"This link opens this account without a password. Confirm to continue."),
		"link_account_label": c.M("Compte", "Account"),
		"link_expires_label": c.M("Lien valable jusqu’au", "Link valid until"),
		"link_expires":       expires,
		"link_confirm":       c.M("Se connecter", "Sign in"),
		"link_cancel":        c.M("Annuler", "Cancel"),
	}, http.StatusOK)
}

// loginLinkSubmit : le POST du formulaire de confirmation. La preuve du cookie
// (signée, liée à ce lien, valable dix minutes) empêche un autre site de faire
// poster ce formulaire à la victime.
// loginLinkSubmit: the confirmation form's POST. The cookie proof (signed,
// bound to this link, valid ten minutes) keeps another site from making the
// victim post this form.
func (c *Ctx) loginLinkSubmit() {
	ip := c.RemoteIP()
	if wait := loginRetryAfter(ip); wait > 0 {
		c.W.Header().Set("Retry-After", strconv.Itoa(wait))
		c.loginLinkError(http.StatusTooManyRequests, c.M(fmt.Sprintf("Trop de tentatives : réessayez dans %d s.", wait),
			fmt.Sprintf("Too many attempts: try again in %d s.", wait)))
		return
	}
	_ = c.R.ParseForm()
	token := c.R.PostFormValue("token")
	nonce := c.R.PostFormValue("nonce")
	ck, err := c.R.Cookie(loginLinkCookie)
	if err != nil {
		c.loginLinkFailed(ip)
		return
	}
	payload, ok := unsignValue("loginlink", ck.Value)
	if !ok {
		c.loginLinkFailed(ip)
		return
	}
	var conf struct {
		ID    string `json:"id"`
		Nonce string `json:"nonce"`
		Exp   int64  `json:"exp"`
	}
	if json.Unmarshal(payload, &conf) != nil || conf.Exp < time.Now().Unix() ||
		subtle.ConstantTimeCompare([]byte(conf.Nonce), []byte(nonce)) != 1 {
		c.loginLinkFailed(ip)
		return
	}
	u, id, ok := tokenAccount(loginLinksKind, token)
	if !ok || subtle.ConstantTimeCompare([]byte(conf.ID), []byte(id)) != 1 {
		c.loginLinkFailed(ip)
		return
	}
	// La preuve a servi : le cookie disparaît.
	// The proof has been used: the cookie goes away.
	http.SetCookie(c.W.ResponseWriter, &http.Cookie{Name: loginLinkCookie, Value: "", Path: loginLinkCookiePath,
		MaxAge: -1, HttpOnly: true, Secure: sessionCookieSecure, SameSite: http.SameSiteStrictMode})

	// La session précédente de ce navigateur, si elle existait, sort du registre.
	// This browser's previous session, if any, leaves the registry.
	if sid := c.sess.get("sid"); sid != "" {
		if err := closeSession(sid); err != nil {
			log.Printf("[WARN] %s", systemLang().M("Session non fermée : "+err.Error(), "Session not closed: "+err.Error()))
		}
	}
	uid := str(u, "id", ownerID)
	c.startSession(uid)
	recordLogin(uid)
	touchToken(loginLinksKind, id)
	loginSucceeded(ip)
	webhookEmit("login.success", [2]string{"Connexion de " + str(u, "username", ""), str(u, "username", "") + " signed in"},
		[2]string{"Connexion au panel depuis " + ip + " par un lien de connexion.",
			"Panel sign-in from " + ip + " with a sign-in link."}, ip, J{"ip": ip, "user": str(u, "username", ""), "via": "login_link"})
	c.Redirect("/")
}

// loginLinkFailed : lien ou preuve invalide, compté pour cette adresse.
// loginLinkFailed: invalid link or proof, counted for this address.
func (c *Ctx) loginLinkFailed(ip string) {
	loginFailed(ip)
	if wait := loginRetryAfter(ip); wait > 0 {
		c.W.Header().Set("Retry-After", strconv.Itoa(wait))
		c.loginLinkError(http.StatusTooManyRequests, c.M(fmt.Sprintf("Trop de tentatives : réessayez dans %d s.", wait),
			fmt.Sprintf("Too many attempts: try again in %d s.", wait)))
		return
	}
	c.loginLinkError(http.StatusNotFound, c.M("Ce lien de connexion est invalide ou a expiré.",
		"This sign-in link is invalid or has expired."))
}

// tokenFromInput : jeton collé dans le formulaire de connexion. L'utilisateur
// copie souvent l'adresse complète du lien affiché : elle est acceptée, seul le
// jeton qui la termine est gardé.
// tokenFromInput: token pasted into the sign-in form. Users often copy the full
// address of the displayed link: it is accepted, only the token at its end is
// kept.
func tokenFromInput(raw string) string {
	raw = strings.TrimSpace(raw)
	if i := strings.LastIndex(raw, loginLinkPath); i >= 0 {
		raw = raw[i+len(loginLinkPath):]
	}
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	return truncRunes(strings.TrimRight(strings.TrimSpace(raw), "/"), 512)
}

// tokenLoginAccount : compte d'un jeton présenté au formulaire de connexion,
// lien de connexion ou jeton d'API.
// tokenLoginAccount: account for a token presented to the sign-in form, either
// a sign-in link or an API token.
func tokenLoginAccount(raw string) (User, string, tokenKind, bool) {
	if u, id, ok := tokenAccount(loginLinksKind, raw); ok {
		return u, id, loginLinksKind, true
	}
	if u, id, ok := tokenAccount(apiTokensKind, raw); ok {
		return u, id, apiTokensKind, true
	}
	return nil, "", tokenKind{}, false
}

// loginTokenSubmit : connexion par jeton collé dans la page de connexion. Le
// jeton vaut authentification, puis la session prend le relais : le secret
// n'est pas gardé dans le navigateur.
// loginTokenSubmit: sign-in with a token pasted into the login page. The token
// authenticates, then the session takes over: the secret is not kept in the
// browser.
func (c *Ctx) loginTokenSubmit() {
	ip := c.RemoteIP()
	if wait := loginRetryAfter(ip); wait > 0 {
		c.tooManyAttempts(wait)
		return
	}
	raw := tokenFromInput(pyStrDefault(c.Body(), "token"))
	u, id, kind, ok := tokenLoginAccount(raw)
	if !ok {
		c.loginRejected(ip, c.M("Jeton invalide ou expiré.", "Invalid or expired token."))
		return
	}
	// La session précédente de ce navigateur, si elle existait, sort du registre.
	// This browser's previous session, if any, leaves the registry.
	if sid := c.sess.get("sid"); sid != "" {
		if err := closeSession(sid); err != nil {
			log.Printf("[WARN] %s", systemLang().M("Session non fermée : "+err.Error(), "Session not closed: "+err.Error()))
		}
	}
	uid := str(u, "id", ownerID)
	c.startSession(uid)
	recordLogin(uid)
	touchToken(kind, id)
	loginSucceeded(ip)
	via := "api_token"
	if kind.key == loginLinksKey {
		via = "login_link"
	}
	webhookEmit("login.success", [2]string{"Connexion de " + str(u, "username", ""), str(u, "username", "") + " signed in"},
		[2]string{"Connexion au panel depuis " + ip + " par jeton.",
			"Panel sign-in from " + ip + " with a token."},
		ip, J{"ip": ip, "user": str(u, "username", ""), "via": via})
	c.JSON(J{"ok": true})
}

// registerTokenRoutes : gestion par le compte connecté (création, liste,
// révocation) et page de connexion par lien.
// registerTokenRoutes: management by the signed-in account (create, list,
// revoke) and the link sign-in page.
func registerTokenRoutes() {
	route("GET /login/link/{token}", "login_link_page", func(c *Ctx) {
		c.loginLinkPage(c.Param("token"))
	})

	route("POST /login/link", "login_link_submit", func(c *Ctx) {
		c.loginLinkSubmit()
	})

	route("POST /api/login/token", "api_login_token", func(c *Ctx) {
		c.loginTokenSubmit()
	})

	route("GET /api/me/login-links", "api_me_login_links", loginRequired(func(c *Ctx) {
		u := c.currentUser()
		c.JSON(J{"ok": true, "links": tokenViews(loginLinksKind, str(u, "id", ownerID)),
			"available": u["source"] == "local", "max": tokensMax})
	}))

	route("POST /api/me/login-links", "api_me_login_links_create", loginRequired(func(c *Ctx) {
		u := c.currentUser()
		if u["source"] != "local" {
			c.Fail(http.StatusBadRequest, c.M("Les liens de connexion sont réservés aux comptes locaux : un compte OpenID Connect se connecte par son fournisseur d’identité.",
				"Sign-in links are for local accounts only: an OpenID Connect account signs in through its identity provider."))
			return
		}
		data := c.Body()
		if !c.sessionOnly() || !c.confirmPassword(u, data) {
			return
		}
		name, ok := cleanDisplayName(data["name"])
		if !ok {
			c.Fail(http.StatusBadRequest, c.M("Nom invalide (64 caractères au plus, sans caractère de contrôle).",
				"Invalid name (64 characters at most, no control character)."))
			return
		}
		uid := str(u, "id", ownerID)
		loginLinksMu.Lock()
		defer loginLinksMu.Unlock()
		days, never, msg := c.Lang.loginLinkValidity(data, uid, "")
		if msg != "" {
			c.Fail(http.StatusBadRequest, msg)
			return
		}
		if len(tokenViews(loginLinksKind, uid)) >= tokensMax {
			c.Fail(http.StatusBadRequest, c.M(fmt.Sprintf("%d liens de connexion au plus par compte.", tokensMax),
				fmt.Sprintf("%d sign-in links at most per account.", tokensMax)))
			return
		}
		id, secret, raw := newTokenFor(loginLinksKind)
		rec := map[string]any{"uid": uid, "name": name, "hash": tokenDigest(secret),
			"created": nowISO(), "last_used": float64(0),
			"expires": loginLinkExpiry(days)}
		err := tokensUpdate(loginLinksKey, func(tokens map[string]any) {
			pruneLoginLinks(tokens)
			tokens[id] = rec
		})
		if err != nil {
			c.Fail(http.StatusInternalServerError, err.Error())
			return
		}
		if never {
			log.Printf("[INFO] %s", systemLang().M(fmt.Sprintf("Lien de connexion permanent créé pour %s (%s)", str(u, "username", ""), id),
				fmt.Sprintf("Permanent sign-in link created for %s (%s)", str(u, "username", ""), id)))
		}
		c.JSON(J{"ok": true, "url": c.externalURL(loginLinkPath + raw), "link": tokenView(loginLinksKind, id, rec),
			"msg": c.M("Lien de connexion créé", "Sign-in link created")})
	}))

	route("PATCH /api/me/login-links/{lid}", "api_me_login_links_update", loginRequired(func(c *Ctx) {
		if !c.sessionOnly() {
			return
		}
		u := c.currentUser()
		id := c.Param("lid")
		rec, ok := mapv(cfg(), loginLinksKey)[id].(map[string]any)
		if !ok || str(rec, "uid", "") != str(u, "id", ownerID) {
			c.Fail(http.StatusNotFound, c.M("Lien de connexion inconnu.", "Unknown sign-in link."))
			return
		}
		data := c.Body()
		if !c.confirmPassword(u, data) {
			return
		}
		uid := str(u, "id", ownerID)
		loginLinksMu.Lock()
		defer loginLinksMu.Unlock()
		days, never, msg := c.Lang.loginLinkValidity(data, uid, id)
		if msg != "" {
			c.Fail(http.StatusBadRequest, msg)
			return
		}
		updated := map[string]any{}
		for k, v := range rec {
			updated[k] = v
		}
		updated["expires"] = loginLinkExpiry(days)
		if err := tokensUpdate(loginLinksKey, func(tokens map[string]any) { tokens[id] = updated }); err != nil {
			c.Fail(http.StatusInternalServerError, err.Error())
			return
		}
		if never {
			log.Printf("[INFO] %s", systemLang().M(fmt.Sprintf("Lien de connexion permanent défini pour %s (%s)", str(u, "username", ""), id),
				fmt.Sprintf("Permanent sign-in link set for %s (%s)", str(u, "username", ""), id)))
		}
		c.JSON(J{"ok": true, "link": tokenView(loginLinksKind, id, updated),
			"msg": c.M("Expiration du lien modifiée", "Sign-in link expiry updated")})
	}))

	route("DELETE /api/me/login-links/{lid}", "api_me_login_links_delete", loginRequired(func(c *Ctx) {
		if !c.sessionOnly() {
			return
		}
		u := c.currentUser()
		id := c.Param("lid")
		rec, ok := mapv(cfg(), loginLinksKey)[id].(map[string]any)
		if !ok || str(rec, "uid", "") != str(u, "id", ownerID) {
			c.Fail(http.StatusNotFound, c.M("Lien de connexion inconnu.", "Unknown sign-in link."))
			return
		}
		if err := tokensUpdate(loginLinksKey, func(tokens map[string]any) { delete(tokens, id) }); err != nil {
			c.Fail(http.StatusInternalServerError, err.Error())
			return
		}
		c.JSON(J{"ok": true, "msg": c.M("Lien de connexion révoqué", "Sign-in link revoked")})
	}))

	route("GET /api/me/api-tokens", "api_me_api_tokens", loginRequired(func(c *Ctx) {
		u := c.currentUser()
		c.JSON(J{"ok": true, "tokens": tokenViews(apiTokensKind, str(u, "id", ownerID)), "max": tokensMax})
	}))

	route("POST /api/me/api-tokens", "api_me_api_tokens_create", loginRequired(func(c *Ctx) {
		u := c.currentUser()
		data := c.Body()
		if !c.sessionOnly() || !c.confirmPassword(u, data) {
			return
		}
		name, ok := cleanDisplayName(data["name"])
		if !ok {
			c.Fail(http.StatusBadRequest, c.M("Nom invalide (64 caractères au plus, sans caractère de contrôle).",
				"Invalid name (64 characters at most, no control character)."))
			return
		}
		uid := str(u, "id", ownerID)
		if len(tokenViews(apiTokensKind, uid)) >= tokensMax {
			c.Fail(http.StatusBadRequest, c.M(fmt.Sprintf("%d jetons d’API au plus par compte.", tokensMax),
				fmt.Sprintf("%d API tokens at most per account.", tokensMax)))
			return
		}
		id, secret, raw := newTokenFor(apiTokensKind)
		rec := map[string]any{"uid": uid, "name": name, "hash": tokenDigest(secret),
			"created": nowISO(), "last_used": float64(0)}
		if err := tokensUpdate(apiTokensKey, func(tokens map[string]any) { tokens[id] = rec }); err != nil {
			c.Fail(http.StatusInternalServerError, err.Error())
			return
		}
		c.JSON(J{"ok": true, "token": raw, "api_token": tokenView(apiTokensKind, id, rec),
			"msg": c.M("Jeton d’API créé", "API token created")})
	}))

	route("DELETE /api/me/api-tokens/{tid}", "api_me_api_tokens_delete", loginRequired(func(c *Ctx) {
		if !c.sessionOnly() {
			return
		}
		u := c.currentUser()
		id := c.Param("tid")
		rec, ok := mapv(cfg(), apiTokensKey)[id].(map[string]any)
		if !ok || str(rec, "uid", "") != str(u, "id", ownerID) {
			c.Fail(http.StatusNotFound, c.M("Jeton d’API inconnu.", "Unknown API token."))
			return
		}
		if err := tokensUpdate(apiTokensKey, func(tokens map[string]any) { delete(tokens, id) }); err != nil {
			c.Fail(http.StatusInternalServerError, err.Error())
			return
		}
		log.Printf("[INFO] %s", systemLang().M("Jeton d’API révoqué", "API token revoked"))
		c.JSON(J{"ok": true, "msg": c.M("Jeton d’API révoqué", "API token revoked")})
	}))
}

func init() {
	registerTokenRoutes()
}
