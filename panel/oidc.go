// OpenID Connect (connexion unique).
//
// Flux « authorization code » avec PKCE (S256), state et nonce. L'état du flux
// tient dans un cookie signé SameSite=Lax, à part : il faut que le navigateur
// le renvoie au retour du fournisseur (navigation venue d'un autre site), et il
// ne contient rien de la session.
// Le jeton d'identité est reçu directement du point d'accès /token en HTTPS ; sa
// signature est en plus vérifiée avec les clés JWKS du fournisseur (algorithmes
// asymétriques uniquement, jamais « none » ni HS*). On contrôle ensuite émetteur,
// audience, expiration et nonce.

package main

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	oidcFlowCookie = "frpm_oidc"
	oidcFlowMaxAge = 600
)

var oidcErrors = map[string]bool{"disabled": true, "state": true, "denied": true, "provider": true, "token": true,
	"claims": true, "no_account": true, "disabled_user": true, "domain": true}

func oidcDefaults() map[string]any {
	return map[string]any{
		"enabled": false, "issuer": "", "client_id": "", "client_secret": "",
		"scopes": "openid profile email", "label": "", "redirect_uri": "",
		"username_claim": "preferred_username",
		"auto_create":    false, "default_role": "viewer", "allowed_domains": []any{},
		"groups_claim": "groups", "group_roles": map[string]any{},
	}
}

var (
	oidcClaimRe  = regexp.MustCompile(`^[A-Za-z0-9_.:\-/]{1,128}$`)
	oidcScopesRe = regexp.MustCompile(`^[A-Za-z0-9_.:\-/]+(?: [A-Za-z0-9_.:\-/]+)*$`)
	domainRe     = regexp.MustCompile(`^(?:[a-z0-9-]{1,63}\.)+[a-z]{2,63}$`)
	controlRe    = regexp.MustCompile(`[\x00-\x1f\x7f]`)

	oidcMetaMu sync.Mutex
	oidcMeta   = map[string]oidcMetaEntry{} // émetteur → document de découverte
	oidcJWKSMu sync.Mutex
	oidcJWKS   = map[string]oidcJWKSEntry{} // jwks_uri → clés de signature
)

type oidcMetaEntry struct {
	expires time.Time
	meta    map[string]any
}

type oidcJWKSEntry struct {
	expires time.Time
	keys    []oidcKey
}

type oidcKey struct {
	kid string
	alg string
	pub any
}

// OidcError : code (une des oidcErrors, affichée sur la page de connexion) ; le
// détail ne va que dans le journal.
// Le détail est rédigé dans les deux langues : Error() suit la langue du système
// (journal), In(l) celle de la requête (test du fournisseur dans les Réglages).
// The detail is written in both languages: Error() follows the system language
// (log), In(l) the request's (provider test in Settings).
type OidcError struct{ Code, fr, en string }

func (e *OidcError) Error() string    { return e.In(systemLang()) }
func (e *OidcError) In(l Lang) string { return l.M(e.fr, e.en) }

func oidcErr(code, fr, en string) *OidcError {
	if fr == "" {
		fr = code
	}
	if en == "" {
		en = code
	}
	return &OidcError{code, fr, en}
}

// oidcHTTPClient : client HTTP qui refuse les redirections : chaque point
// d'accès OIDC est appelé à l'adresse annoncée par la découverte, et suivre
// une redirection pourrait envoyer le secret client, le code ou le jeton
// d'accès vers un autre hôte.
// oidcHTTPClient: HTTP client that refuses redirects: each OIDC endpoint is
// called at the address announced by discovery, and following a redirect could
// send the client secret, code or access token to another host.
func oidcHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func oidcConfig() map[string]any {
	c := oidcDefaults()
	for k, v := range mapv(cfg(), "oidc") {
		c[k] = v
	}
	return c
}

func oidcEnabled() bool {
	c := oidcConfig()
	return truthy(c["enabled"]) && truthy(c["issuer"]) && truthy(c["client_id"])
}

// oidcURLOK : HTTPS, ou HTTP vers la machine locale (essais avec un fournisseur sur le poste).
func oidcURLOK(raw any) bool {
	s, ok := raw.(string)
	if !ok {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return u.Scheme == "https" || (u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1"))
}

func short(s string, n int) string { return truncRunes(s, n) }

func oidcDiscover(issuer string, fresh bool) (map[string]any, error) {
	issuer = strings.TrimRight(issuer, "/")
	oidcMetaMu.Lock()
	hit, ok := oidcMeta[issuer]
	oidcMetaMu.Unlock()
	if ok && hit.expires.After(time.Now()) && !fresh {
		return hit.meta, nil
	}
	req, _ := http.NewRequest(http.MethodGet, issuer+"/.well-known/openid-configuration", nil)
	req.Header.Set("Accept", "application/json")
	resp, err := oidcHTTPClient(8 * time.Second).Do(req)
	if err != nil {
		return nil, oidcErr("provider", "découverte impossible : "+short(err.Error(), 160), "discovery failed: "+short(err.Error(), 160))
	}
	defer resp.Body.Close()
	var meta map[string]any
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return nil, oidcErr("provider", fmt.Sprintf("découverte impossible : HTTP %d", resp.StatusCode), fmt.Sprintf("discovery failed: HTTP %d", resp.StatusCode))
	}
	if err := json.Unmarshal(body, &meta); err != nil || meta == nil {
		return nil, oidcErr("provider", "découverte impossible : réponse illisible", "discovery failed: unreadable response")
	}
	if strings.TrimRight(str(meta, "issuer", ""), "/") != issuer {
		return nil, oidcErr("provider", "l'émetteur annoncé ne correspond pas à l'adresse configurée", "the announced issuer does not match the configured address")
	}
	for _, key := range []string{"authorization_endpoint", "token_endpoint", "jwks_uri"} {
		if !oidcURLOK(meta[key]) {
			return nil, oidcErr("provider", key+" absent ou non sécurisé", key+" missing or not secure")
		}
	}
	if !oidcURLOK(meta["userinfo_endpoint"]) {
		delete(meta, "userinfo_endpoint")
	}
	oidcMetaMu.Lock()
	oidcMeta[issuer] = oidcMetaEntry{time.Now().Add(time.Hour), meta}
	oidcMetaMu.Unlock()
	return meta, nil
}

func (c *Ctx) oidcRedirectURI(oc map[string]any) string {
	if ru := str(oc, "redirect_uri", ""); ru != "" {
		return ru
	}
	return c.externalURL("/auth/oidc/callback")
}

func (c *Ctx) oidcClearCookie() {
	http.SetCookie(c.W, &http.Cookie{Name: oidcFlowCookie, Value: "", Path: "/auth/oidc", MaxAge: -1, Expires: time.Unix(0, 0)})
	c.W.Header().Set("Cache-Control", "no-store")
}

func (c *Ctx) oidcFail(code string) {
	c.oidcClearCookie()
	c.Redirect("/login?error=" + url.QueryEscape(code))
}

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

type oidcFlow struct {
	S  string `json:"s"`
	N  string `json:"n"`
	CV string `json:"cv"`
	RU string `json:"ru"`
	T  int64  `json:"t"`
}

// jwtParts : en-tête, revendications, signature et entrée signée d'un JWT compact.
// jwtParts: header, claims, signature and signed input of a compact JWT.
func jwtParts(token string) (map[string]any, map[string]any, []byte, string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, nil, nil, "", oidcErr("claims", "jeton d'identité illisible", "unreadable ID token")
	}
	decode := func(s string) ([]byte, error) {
		return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	}
	hb, err := decode(parts[0])
	if err != nil {
		return nil, nil, nil, "", oidcErr("claims", "jeton d'identité illisible", "unreadable ID token")
	}
	var header map[string]any
	if json.Unmarshal(hb, &header) != nil || header == nil {
		return nil, nil, nil, "", oidcErr("claims", "jeton d'identité illisible", "unreadable ID token")
	}
	pb, err := decode(parts[1])
	if err != nil {
		return nil, nil, nil, "", oidcErr("claims", "jeton d'identité illisible", "unreadable ID token")
	}
	var claims map[string]any
	if json.Unmarshal(pb, &claims) != nil || claims == nil {
		return nil, nil, nil, "", oidcErr("claims", "jeton d'identité illisible", "unreadable ID token")
	}
	sig, err := decode(parts[2])
	if err != nil {
		return nil, nil, nil, "", oidcErr("claims", "jeton d'identité illisible", "unreadable ID token")
	}
	return header, claims, sig, parts[0] + "." + parts[1], nil
}

func jwtAlgAllowed(alg string) bool {
	switch alg {
	case "RS256", "RS384", "RS512", "PS256", "PS384", "PS512", "ES256", "ES384", "ES512", "EdDSA":
		return true
	}
	return false
}

func jwtHash(alg string, input []byte) (crypto.Hash, []byte, bool) {
	var h crypto.Hash
	var newHash func() hash.Hash
	switch alg {
	case "RS256", "PS256", "ES256":
		h, newHash = crypto.SHA256, sha256.New
	case "RS384", "PS384", "ES384":
		h, newHash = crypto.SHA384, sha512.New384
	case "RS512", "PS512", "ES512":
		h, newHash = crypto.SHA512, sha512.New
	default:
		return 0, nil, false
	}
	d := newHash()
	d.Write(input)
	return h, d.Sum(nil), true
}

func b64Int(raw any) *big.Int {
	s, ok := raw.(string)
	if !ok || s == "" {
		return nil
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil || len(b) == 0 || len(b) > 1024 {
		return nil
	}
	return new(big.Int).SetBytes(b)
}

func oidcCurve(crv string) elliptic.Curve {
	switch crv {
	case "P-256":
		return elliptic.P256()
	case "P-384":
		return elliptic.P384()
	case "P-521":
		return elliptic.P521()
	}
	return nil
}

// parseOIDCKey : clé JWK asymétrique utilisable pour vérifier un jeton.
// parseOIDCKey: asymmetric JWK usable to verify a token.
func parseOIDCKey(raw any) (oidcKey, bool) {
	m, _ := raw.(map[string]any)
	if m == nil || (str(m, "use", "") != "" && str(m, "use", "") != "sig") {
		return oidcKey{}, false
	}
	k := oidcKey{kid: str(m, "kid", ""), alg: str(m, "alg", "")}
	switch str(m, "kty", "") {
	case "RSA":
		n, e := b64Int(m["n"]), b64Int(m["e"])
		if n == nil || e == nil || n.BitLen() < 2048 || n.BitLen() > 8192 || !e.IsInt64() {
			return oidcKey{}, false
		}
		ei := e.Int64()
		if ei < 3 || ei > 1<<31-1 || ei%2 == 0 {
			return oidcKey{}, false
		}
		k.pub = &rsa.PublicKey{N: n, E: int(ei)}
	case "EC":
		curve := oidcCurve(str(m, "crv", ""))
		x, y := b64Int(m["x"]), b64Int(m["y"])
		if curve == nil || x == nil || y == nil || !curve.IsOnCurve(x, y) {
			return oidcKey{}, false
		}
		k.pub = &ecdsa.PublicKey{Curve: curve, X: x, Y: y}
	case "OKP":
		if str(m, "crv", "") != "Ed25519" {
			return oidcKey{}, false
		}
		x, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(str(m, "x", ""), "="))
		if err != nil || len(x) != ed25519.PublicKeySize {
			return oidcKey{}, false
		}
		k.pub = ed25519.PublicKey(append([]byte(nil), x...))
	default:
		return oidcKey{}, false
	}
	return k, true
}

// oidcKeys : clés JWKS du fournisseur, gardées une heure ; fresh force la
// relecture (rotation de clé).
// oidcKeys: provider JWKS keys, cached for one hour; fresh forces a refetch
// (key rotation).
func oidcKeys(url string, fresh bool) ([]oidcKey, error) {
	oidcJWKSMu.Lock()
	hit, ok := oidcJWKS[url]
	oidcJWKSMu.Unlock()
	if ok && !fresh && hit.expires.After(time.Now()) {
		return hit.keys, nil
	}
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Accept", "application/json")
	resp, err := oidcHTTPClient(8 * time.Second).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var doc map[string]any
	if json.Unmarshal(body, &doc) != nil || doc == nil {
		return nil, errors.New("unreadable JWKS")
	}
	var keys []oidcKey
	for _, raw := range listv(doc, "keys") {
		if len(keys) >= 64 {
			break
		}
		if k, ok := parseOIDCKey(raw); ok {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, errors.New("no usable signing key")
	}
	oidcJWKSMu.Lock()
	oidcJWKS[url] = oidcJWKSEntry{time.Now().Add(time.Hour), keys}
	oidcJWKSMu.Unlock()
	return keys, nil
}

func verifyJWTSignature(k oidcKey, alg string, input, sig []byte) bool {
	if k.alg != "" && k.alg != alg {
		return false
	}
	switch pub := k.pub.(type) {
	case *rsa.PublicKey:
		h, digest, ok := jwtHash(alg, input)
		if !ok {
			return false
		}
		switch {
		case strings.HasPrefix(alg, "RS"):
			return rsa.VerifyPKCS1v15(pub, h, digest, sig) == nil
		case strings.HasPrefix(alg, "PS"):
			return rsa.VerifyPSS(pub, h, digest, sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: h}) == nil
		}
	case *ecdsa.PublicKey:
		if !strings.HasPrefix(alg, "ES") {
			return false
		}
		want := map[string]int{"ES256": 256, "ES384": 384, "ES512": 521}[alg]
		if want == 0 || pub.Curve.Params().BitSize != want {
			return false
		}
		_, digest, ok := jwtHash(alg, input)
		if !ok {
			return false
		}
		size := (pub.Curve.Params().BitSize + 7) / 8
		if len(sig) != 2*size {
			return false
		}
		r := new(big.Int).SetBytes(sig[:size])
		s := new(big.Int).SetBytes(sig[size:])
		return ecdsa.Verify(pub, digest, r, s)
	case ed25519.PublicKey:
		return alg == "EdDSA" && len(sig) == ed25519.SignatureSize && ed25519.Verify(pub, input, sig)
	}
	return false
}

func verifyJWT(keys []oidcKey, kid, alg string, input string, sig []byte) bool {
	if len(sig) == 0 {
		return false
	}
	for _, k := range keys {
		if kid != "" && k.kid != kid {
			continue
		}
		if verifyJWTSignature(k, alg, []byte(input), sig) {
			return true
		}
	}
	return false
}

// verifyIDToken : signature vérifiée avec les clés JWKS, puis contenu renvoyé.
// verifyIDToken: signature checked against JWKS keys, then claims returned.
func verifyIDToken(token string, meta map[string]any) (map[string]any, error) {
	header, claims, sig, input, err := jwtParts(token)
	if err != nil {
		return nil, err
	}
	alg := str(header, "alg", "")
	if !jwtAlgAllowed(alg) {
		return nil, oidcErr("claims", "algorithme de signature refusé", "signature algorithm rejected")
	}
	jwks := str(meta, "jwks_uri", "")
	if !oidcURLOK(jwks) {
		return nil, oidcErr("claims", "clés de signature du fournisseur absentes", "provider signing keys missing")
	}
	keys, err := oidcKeys(jwks, false)
	if err != nil {
		return nil, oidcErr("claims", "clés de signature illisibles : "+short(err.Error(), 160), "unreadable signing keys: "+short(err.Error(), 160))
	}
	kid := str(header, "kid", "")
	if verifyJWT(keys, kid, alg, input, sig) {
		return claims, nil
	}
	// Rotation : une seule relecture des clés avant de refuser.
	// Rotation: one key refetch before rejecting.
	if keys, err = oidcKeys(jwks, true); err == nil && verifyJWT(keys, kid, alg, input, sig) {
		return claims, nil
	}
	return nil, oidcErr("claims", "signature du jeton d'identité invalide", "invalid ID token signature")
}

// oidcExchange échange le code contre les jetons et renvoie les revendications.
func oidcExchange(oc, meta map[string]any, code string, flow oidcFlow) (map[string]any, error) {
	clientID := str(oc, "client_id", "")
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {flow.RU},
		"code_verifier": {flow.CV}, "client_id": {clientID}}
	secret := str(oc, "client_secret", "")
	basic := false
	if secret != "" {
		methods := stringList(meta["token_endpoint_auth_methods_supported"])
		if len(methods) == 0 {
			methods = []string{"client_secret_basic"}
		}
		has := func(m string) bool {
			for _, x := range methods {
				if x == m {
					return true
				}
			}
			return false
		}
		if has("client_secret_basic") || !has("client_secret_post") {
			basic = true
		} else {
			form.Set("client_secret", secret)
		}
	}
	req, _ := http.NewRequest(http.MethodPost, str(meta, "token_endpoint", ""), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(secret)) // RFC 6749 §2.3.1
	}
	resp, err := oidcHTTPClient(10 * time.Second).Do(req)
	if err != nil {
		return nil, oidcErr("token", "échange du code impossible : "+short(err.Error(), 160), "code exchange failed: "+short(err.Error(), 160))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var tok map[string]any
	if err := json.Unmarshal(body, &tok); err != nil {
		return nil, oidcErr("token", "échange du code impossible : réponse illisible", "code exchange failed: unreadable response")
	}
	idToken, isStr := tok["id_token"].(string)
	if resp.StatusCode != http.StatusOK || tok == nil || !isStr {
		e := ""
		if tok != nil && tok["error"] != nil {
			e = short(pyStr(tok["error"]), 80)
		}
		return nil, oidcErr("token", fmt.Sprintf("HTTP %d %s", resp.StatusCode, e), fmt.Sprintf("HTTP %d %s", resp.StatusCode, e))
	}
	claims, err := verifyIDToken(idToken, meta)
	if err != nil {
		return nil, err
	}
	if strings.TrimRight(str(claims, "iss", ""), "/") != strings.TrimRight(str(oc, "issuer", ""), "/") {
		return nil, oidcErr("claims", "émetteur du jeton inattendu", "unexpected token issuer")
	}
	var auds []any
	if list, ok := claims["aud"].([]any); ok {
		auds = list
	} else {
		auds = []any{claims["aud"]}
	}
	found := false
	for _, a := range auds {
		if a == clientID {
			found = true
		}
	}
	if !found || (len(auds) > 1 && claims["azp"] != clientID) {
		return nil, oidcErr("claims", "audience du jeton inattendue", "unexpected token audience")
	}
	exp, ok := claims["exp"].(float64)
	if !ok || exp < float64(time.Now().Unix())-60 {
		return nil, oidcErr("claims", "jeton expiré", "token expired")
	}
	if subtle.ConstantTimeCompare([]byte(str(claims, "nonce", "")), []byte(flow.N)) != 1 {
		return nil, oidcErr("claims", "nonce différent", "nonce mismatch")
	}
	sub, ok := claims["sub"].(string)
	if !ok || len(sub) == 0 || len([]rune(sub)) > 255 {
		return nil, oidcErr("claims", "sujet absent", "subject missing")
	}
	// E-mail, groupes… : parfois seulement dans userinfo
	if ui, ok := meta["userinfo_endpoint"].(string); ok {
		if at, ok := tok["access_token"].(string); ok {
			req, _ := http.NewRequest(http.MethodGet, ui, nil)
			req.Header.Set("Authorization", "Bearer "+at)
			req.Header.Set("Accept", "application/json")
			if r2, err := oidcHTTPClient(8 * time.Second).Do(req); err == nil {
				b, _ := io.ReadAll(io.LimitReader(r2.Body, 1<<20))
				r2.Body.Close()
				var info map[string]any
				if r2.StatusCode == http.StatusOK && json.Unmarshal(b, &info) == nil && info != nil && info["sub"] == sub {
					merged := map[string]any{}
					for k, v := range info {
						merged[k] = v
					}
					for k, v := range claims {
						merged[k] = v
					}
					claims = merged
				}
			}
		}
	}
	return claims, nil
}

func oidcGroups(oc, claims map[string]any) []string {
	switch raw := claims[str(oc, "groups_claim", "groups")].(type) {
	case string:
		return []string{raw}
	case []any:
		return stringList(raw)
	}
	return nil
}

// oidcResolveUser : compte local correspondant à l'identité : déjà lié, préparé à
// l'avance (e-mail vérifié identique), ou créé si auto_create.
func oidcResolveUser(oc, claims map[string]any) (User, error) {
	iss, sub := strings.TrimRight(str(oc, "issuer", ""), "/"), claims["sub"].(string)
	email := strings.ToLower(strings.TrimSpace(str(claims, "email", "")))
	if claims["email"] == nil {
		email = ""
	}
	if !(cleanEmail(email) != "" && (claims["email_verified"] == true || claims["email_verified"] == "true")) {
		email = ""
	}
	defaultRole := str(oc, "default_role", "viewer")
	mapping, _ := oc["group_roles"].(map[string]any)
	roleByGroup := ""
	if len(mapping) > 0 {
		hits := map[string]bool{}
		for _, g := range oidcGroups(oc, claims) {
			if r, ok := mapping[g].(string); ok {
				hits[r] = true
			}
		}
		roleByGroup = defaultRole
		for _, r := range roleOrder {
			if hits[r] {
				roleByGroup = r
				break
			}
		}
	}
	cfgMu.Lock()
	defer cfgMu.Unlock()
	users, _ := deepCopy(mapv(cfg(), "users")).(map[string]any)
	uid := ""
	for _, k := range sortedKeys(users) {
		u, _ := users[k].(map[string]any)
		o := mapv(u, "oidc")
		if str(u, "source", "local") == "oidc" && o["sub"] == sub && o["iss"] == iss {
			uid = k
			break
		}
	}
	if uid == "" && email != "" {
		var pending []string
		for _, k := range sortedKeys(users) {
			u, _ := users[k].(map[string]any)
			if str(u, "source", "local") == "oidc" && !truthy(mapv(u, "oidc")["sub"]) && str(u, "email", "") == email {
				pending = append(pending, k)
			}
		}
		if len(pending) == 1 {
			uid = pending[0]
		}
	}
	// shown : l'e-mail, ou sa mention d'absence dans la langue l du message.
	// shown: the e-mail, or a note of its absence in the message's language l.
	shown := func(l Lang) string {
		if email != "" {
			return email
		}
		return l.M("e-mail non vérifié", "e-mail not verified")
	}
	if uid == "" {
		if !boolv(oc, "auto_create", false) {
			return nil, oidcErr("no_account", fmt.Sprintf("aucun compte pour %s (%s)", sub, shown(FR)), fmt.Sprintf("no account for %s (%s)", sub, shown(EN)))
		}
		var domains []string
		for _, d := range stringList(oc["allowed_domains"]) {
			domains = append(domains, strings.ToLower(d))
		}
		if len(domains) > 0 {
			at := strings.LastIndex(email, "@")
			ok := false
			for _, d := range domains {
				if email[at+1:] == d {
					ok = true
				}
			}
			if !ok {
				return nil, oidcErr("domain", fmt.Sprintf("domaine refusé (%s)", shown(FR)), fmt.Sprintf("domain rejected (%s)", shown(EN)))
			}
		}
		if len(users) >= usersMax {
			return nil, oidcErr("no_account", "trop de comptes", "too many accounts")
		}
		baseRaw := claims[str(oc, "username_claim", "preferred_username")]
		base := ""
		if truthy(baseRaw) {
			base = pyStr(baseRaw)
		} else if email != "" {
			base = email
		} else {
			base = sub
		}
		base = truncRunes(strings.TrimSpace(controlRe.ReplaceAllString(base, "")), 60)
		if base == "" {
			base = "user"
		}
		name, n := base, 2
		for nameTaken(name, "") {
			name = fmt.Sprintf("%s-%d", base, n)
			n++
		}
		uid = tokenHex(6)
		role := roleByGroup
		if role == "" {
			role = defaultRole
		}
		users[uid] = map[string]any{"username": name, "source": "oidc", "enabled": true, "created": nowISO(),
			"role": role, "permissions": []any{}, "instances": "*"}
	}
	u := users[uid].(map[string]any)
	if !boolv(u, "enabled", true) {
		return nil, oidcErr("disabled_user", fmt.Sprintf("compte %s désactivé", str(u, "username", "")), fmt.Sprintf("account %s disabled", str(u, "username", "")))
	}
	u["oidc"] = map[string]any{"iss": iss, "sub": sub}
	if email != "" {
		u["email"] = email
	}
	if name, ok := claims["name"].(string); ok {
		u["display_name"] = truncRunes(name, 128)
	}
	if roleByGroup != "" && str(u, "role", "") != roleByGroup {
		u["role"] = roleByGroup
		u["permissions"] = []any{}
		if roleByGroup == "admin" {
			u["instances"] = "*"
		} else if _, ok := u["instances"]; !ok {
			u["instances"] = "*"
		}
	}
	u["last_login"] = nowISO()
	if _, err := cfgUpdateLocked(Cfg{"users": users}); err != nil {
		return nil, oidcErr("no_account", errIn(err, FR), errIn(err, EN))
	}
	return allUsers()[uid], nil
}

// oidcPublic : réglages renvoyés à l'interface, jamais le secret client.
func oidcPublic(oc map[string]any) J {
	out := J{}
	for k, v := range oc {
		if k != "client_secret" {
			out[k] = v
		}
	}
	out["has_secret"] = truthy(oc["client_secret"])
	return out
}

// oidcClean → (réglages, message d'erreur).
func (c *Ctx) oidcClean(raw, old map[string]any) (map[string]any, string) {
	oc := copyCfg(old)
	if v, ok := raw["enabled"]; ok {
		oc["enabled"] = truthy(v)
	} else {
		oc["enabled"] = truthy(old["enabled"])
	}
	if v, ok := raw["issuer"]; ok {
		iss := strings.TrimRight(strings.TrimSpace(pyStr(v)), "/")
		oc["issuer"] = iss
		if iss != "" && (!oidcURLOK(iss) || len([]rune(iss)) > 512) {
			return nil, c.M("Adresse de l'émetteur invalide (https:// attendu).", "Invalid issuer address (https:// expected).")
		}
	}
	if v, ok := raw["client_id"]; ok {
		oc["client_id"] = truncRunes(strings.TrimSpace(pyStr(v)), 256)
	}
	if truthy(raw["client_secret"]) {
		oc["client_secret"] = truncRunes(strings.TrimSpace(pyStr(raw["client_secret"])), 1024)
	} else if truthy(raw["clear_secret"]) {
		oc["client_secret"] = ""
	}
	if v, ok := raw["scopes"]; ok {
		s := strings.Join(strings.Fields(pyStr(v)), " ")
		if s == "" {
			s = "openid profile email"
		}
		oc["scopes"] = s
		if !oidcScopesRe.MatchString(s) {
			return nil, c.M("Portées invalides.", "Invalid scopes.")
		}
	}
	if v, ok := raw["label"]; ok {
		oc["label"] = truncRunes(strings.TrimSpace(controlRe.ReplaceAllString(pyStr(v), "")), 40)
	}
	if v, ok := raw["redirect_uri"]; ok {
		ru := strings.TrimSpace(pyStr(v))
		oc["redirect_uri"] = ru
		if ru != "" && !oidcURLOK(ru) {
			return nil, c.M("Adresse de retour invalide (https:// attendu).", "Invalid redirect address (https:// expected).")
		}
	}
	for _, key := range []string{"username_claim", "groups_claim"} {
		if v, ok := raw[key]; ok {
			s := strings.TrimSpace(pyStr(v))
			oc[key] = s
			if !oidcClaimRe.MatchString(s) {
				return nil, c.M("Nom de revendication invalide.", "Invalid claim name.")
			}
		}
	}
	if v, ok := raw["auto_create"]; ok {
		oc["auto_create"] = truthy(v)
	}
	if v, ok := raw["default_role"]; ok {
		// Jamais admin par défaut : tout compte du fournisseur le deviendrait
		if v != "operator" && v != "viewer" {
			return nil, c.M("Rôle par défaut : opérateur ou lecteur.", "Default role: operator or viewer.")
		}
		oc["default_role"] = v
	}
	if v, ok := raw["allowed_domains"]; ok {
		var doms []any
		switch x := v.(type) {
		case string:
			for _, d := range strings.Fields(strings.ReplaceAll(x, ",", " ")) {
				doms = append(doms, strings.ToLower(strings.TrimSpace(d)))
			}
		case []any:
			doms = x
		default:
			return nil, c.M("Domaines autorisés invalides.", "Invalid allowed domains.")
		}
		if len(doms) > 20 {
			return nil, c.M("Domaines autorisés invalides.", "Invalid allowed domains.")
		}
		set := map[string]bool{}
		for _, d := range doms {
			s, ok := d.(string)
			if !ok || !domainRe.MatchString(s) {
				return nil, c.M("Domaines autorisés invalides.", "Invalid allowed domains.")
			}
			set[s] = true
		}
		oc["allowed_domains"] = toAnyList(sortedKeys(set))
	}
	if v, ok := raw["group_roles"]; ok {
		gr, isMap := v.(map[string]any)
		valid := isMap && len(gr) <= 50
		if valid {
			for k, r := range gr {
				rs, _ := r.(string)
				if _, known := roles[rs]; len(k) == 0 || len([]rune(k)) > 256 || !known {
					valid = false
				}
			}
		}
		if !valid {
			return nil, c.M("Correspondance groupes → rôles invalide.", "Invalid group → role mapping.")
		}
		oc["group_roles"] = gr
	}
	if truthy(oc["enabled"]) && !(truthy(oc["issuer"]) && truthy(oc["client_id"])) {
		return nil, c.M("L'émetteur et l'identifiant client sont requis pour activer la connexion.",
			"The issuer and client ID are required to enable sign-in.")
	}
	return oc, ""
}

func init() {
	route("GET /auth/oidc/login", "oidc_login", func(c *Ctx) {
		if !oidcEnabled() {
			c.oidcFail("disabled")
			return
		}
		oc := oidcConfig()
		meta, err := oidcDiscover(str(oc, "issuer", ""), false)
		if err != nil {
			log.Printf("[WARN] %s", systemLang().M(fmt.Sprintf("Connexion OIDC : %v", err), fmt.Sprintf("OIDC sign-in: %v", err)))
			c.oidcFail("provider")
			return
		}
		flow := oidcFlow{S: tokenURLSafe(24), N: tokenURLSafe(24), CV: tokenURLSafe(48), RU: c.oidcRedirectURI(oc), T: time.Now().Unix()}
		scopes := str(oc, "scopes", "")
		if !oidcScopesRe.MatchString(scopes) {
			scopes = "openid profile email"
		}
		hasOpenID := false
		for _, s := range strings.Fields(scopes) {
			if s == "openid" {
				hasOpenID = true
			}
		}
		if !hasOpenID {
			scopes = "openid " + scopes
		}
		challenge := sha256.Sum256([]byte(flow.CV))
		params := url.Values{"response_type": {"code"}, "client_id": {str(oc, "client_id", "")}, "redirect_uri": {flow.RU},
			"scope": {scopes}, "state": {flow.S}, "nonce": {flow.N},
			"code_challenge": {b64url(challenge[:])}, "code_challenge_method": {"S256"}}
		base := str(meta, "authorization_endpoint", "")
		sep := "?"
		if strings.Contains(base, "?") {
			sep = "&"
		}
		payload, _ := json.Marshal(flow)
		http.SetCookie(c.W, &http.Cookie{Name: oidcFlowCookie, Value: signValue("frpm-oidc-flow", payload), MaxAge: oidcFlowMaxAge,
			HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: c.cookieSecure(), Path: "/auth/oidc"})
		c.W.Header().Set("Cache-Control", "no-store")
		c.Redirect(base + sep + params.Encode())
	})

	route("GET /auth/oidc/callback", "oidc_callback", func(c *Ctx) {
		var flow oidcFlow
		ck, err := c.R.Cookie(oidcFlowCookie)
		ok := err == nil
		if ok {
			payload, valid := unsignValue("frpm-oidc-flow", ck.Value)
			ok = valid && json.Unmarshal(payload, &flow) == nil && flow.S != "" && flow.N != "" && flow.CV != "" && flow.RU != "" &&
				time.Now().Unix()-flow.T <= oidcFlowMaxAge
		}
		if !ok {
			c.oidcFail("state")
			return
		}
		if !oidcEnabled() {
			c.oidcFail("disabled")
			return
		}
		if e := c.Query("error"); e != "" {
			log.Printf("[WARN] %s", systemLang().M(fmt.Sprintf("Connexion OIDC refusée par le fournisseur : %s", short(e, 80)), fmt.Sprintf("OIDC sign-in rejected by the provider: %s", short(e, 80))))
			c.oidcFail("denied")
			return
		}
		if subtle.ConstantTimeCompare([]byte(c.Query("state")), []byte(flow.S)) != 1 {
			c.oidcFail("state")
			return
		}
		code := c.Query("code")
		if code == "" || len(code) > 4096 {
			c.oidcFail("denied")
			return
		}
		oc := oidcConfig()
		var user User
		meta, err := oidcDiscover(str(oc, "issuer", ""), false)
		if err == nil {
			var claims map[string]any
			if claims, err = oidcExchange(oc, meta, code, flow); err == nil {
				user, err = oidcResolveUser(oc, claims)
			}
		}
		if err != nil {
			log.Printf("[WARN] %s", systemLang().M(fmt.Sprintf("Connexion OIDC refusée : %v", err), fmt.Sprintf("OIDC sign-in rejected: %v", err)))
			codeErr := "provider"
			if oe, isOE := err.(*OidcError); isOE {
				codeErr = oe.Code
			}
			c.oidcFail(codeErr)
			return
		}
		c.startSession(str(user, "id", ""))
		ip := c.RemoteIP()
		name := str(user, "username", "")
		webhookEmit("login.success", [2]string{"Connexion de " + name, name + " signed in"},
			[2]string{"Connexion au panel (OpenID Connect) depuis " + ip + ".", "Panel sign-in (OpenID Connect) from " + ip + "."},
			ip, J{"ip": ip, "user": name, "method": "oidc"})
		// Page intermédiaire : la session est posée et le navigateur ouvre
		// l'accueil sans dépendre de la navigation venue du fournisseur.
		c.oidcClearCookie()
		c.HTML(http.StatusOK, `<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="0;url=/">`+
			`<title>FRP Manager</title><a href="/">FRP Manager</a>`)
	})

	fullAdmin := func(h func(*Ctx)) func(*Ctx) {
		return perm(P("users.manage"), func(c *Ctx) {
			if !isFullAdmin(c.currentUser()) {
				c.forbidden("")
				return
			}
			h(c)
		})
	}

	route("GET /api/oidc", "api_oidc_get", fullAdmin(func(c *Ctx) {
		c.JSON(J{"ok": true, "oidc": oidcPublic(oidcConfig()), "redirect_uri": c.externalURL("/auth/oidc/callback")})
	}))

	route("POST /api/oidc", "api_oidc_save", fullAdmin(func(c *Ctx) {
		oc, msg := c.oidcClean(c.Body(), oidcConfig())
		if msg != "" {
			c.Fail(http.StatusBadRequest, msg)
			return
		}
		if _, err := cfgUpdate(Cfg{"oidc": oc}); err != nil {
			c.Fail(http.StatusInternalServerError, err.Error())
			return
		}
		oidcMetaMu.Lock()
		oidcMeta = map[string]oidcMetaEntry{}
		oidcMetaMu.Unlock()
		c.JSON(J{"ok": true, "oidc": oidcPublic(oc), "msg": c.M("Connexion unique enregistrée.", "Single sign-on saved.")})
	}))

	// Interroge le document de découverte de l'émetteur saisi (sans rien enregistrer).
	route("POST /api/oidc/test", "api_oidc_test", fullAdmin(func(c *Ctx) {
		issuer := ""
		if v := c.Body()["issuer"]; truthy(v) {
			issuer = pyStr(v)
		} else {
			issuer = str(oidcConfig(), "issuer", "")
		}
		issuer = strings.TrimSpace(issuer)
		if !oidcURLOK(issuer) {
			c.Fail(http.StatusBadRequest, c.M("Adresse de l'émetteur invalide (https:// attendu).", "Invalid issuer address (https:// expected)."))
			return
		}
		meta, err := oidcDiscover(issuer, true)
		if err != nil {
			detail := errIn(err, c.Lang)
			c.JSON(J{"ok": false, "msg": c.M("Échec : "+detail, "Failed: "+detail)})
			return
		}
		eps := J{}
		for _, k := range []string{"authorization_endpoint", "token_endpoint", "userinfo_endpoint"} {
			eps[k] = meta[k]
		}
		c.JSON(J{"ok": true, "msg": c.M("Fournisseur joignable.", "Provider reachable."), "endpoints": eps})
	}))
}
