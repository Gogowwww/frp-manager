package main

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

var linkFieldRe = regexp.MustCompile(`name="(token|nonce)" value="([^"]+)"`)

// loginLinkToken : jeton d'un lien à partir de l'adresse renvoyée par l'API.
// loginLinkToken: a link's token, from the address returned by the API.
func loginLinkToken(t *testing.T, rawURL string) string {
	t.Helper()
	i := strings.Index(rawURL, loginLinkPath)
	if i < 0 {
		t.Fatalf("adresse de lien inattendue : %s", rawURL)
	}
	return rawURL[i+len(loginLinkPath):]
}

// linkFields : champs cachés du formulaire de confirmation.
// linkFields: hidden fields of the confirmation form.
func linkFields(t *testing.T, page string) url.Values {
	t.Helper()
	vals := url.Values{}
	for _, m := range linkFieldRe.FindAllStringSubmatch(page, -1) {
		vals.Set(m[1], m[2])
	}
	if vals.Get("token") == "" || vals.Get("nonce") == "" {
		t.Fatalf("formulaire de confirmation absent : %s", page)
	}
	return vals
}

// postForm : POST de formulaire, cookies du client compris.
// postForm: form POST, including the client's cookies.
func postForm(c *client, path string, form url.Values) response {
	c.e.t.Helper()
	req, err := http.NewRequest(http.MethodPost, c.e.srv.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		c.e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return response{resp.StatusCode, resp.Header, data}
}

func TestAPITokenBearerAuth(t *testing.T) {
	e := setup(t)
	owner := e.owner()

	// Le mot de passe est redemandé : une session volée ne fabrique pas de jeton.
	expectCode(t, owner.post("/api/me/api-tokens", J{"name": "CI", "current_password": "mauvais"}), http.StatusForbidden)

	r := owner.post("/api/me/api-tokens", J{"name": "CI", "current_password": testPassword})
	expectCode(t, r, http.StatusOK)
	tok, _ := r.json()["token"].(string)
	if !strings.HasPrefix(tok, apiTokenPrefix) {
		t.Fatalf("jeton %q", tok)
	}
	parts := strings.SplitN(tok, "_", 3)
	if len(parts) != 3 {
		t.Fatalf("forme du jeton %q", tok)
	}

	// La configuration ne garde que l'empreinte du secret.
	raw, _ := os.ReadFile(mgrConfFile)
	if strings.Contains(string(raw), tok) || strings.Contains(string(raw), parts[2]) {
		t.Fatal("secret d'API en clair dans la configuration")
	}
	if !strings.Contains(string(raw), tokenDigest(parts[2])) {
		t.Fatal("empreinte du secret absente de la configuration")
	}

	anon := e.client()
	r = anon.do("GET", "/api/me", nil, map[string]string{"Authorization": "Bearer " + tok})
	expectCode(t, r, http.StatusOK)
	if !strings.Contains(r.text(), `"username":"admin"`) {
		t.Fatalf("compte inattendu : %s", r.text())
	}

	// Ni CSRF ni cookie : mais la gestion des identifiants reste réservée à une
	// session de navigateur.
	r = anon.do("POST", "/api/me/api-tokens", J{"name": "autre"}, map[string]string{"Authorization": "Bearer " + tok})
	expectCode(t, r, http.StatusForbidden)

	// Jeton inconnu ou mal formé.
	expectCode(t, anon.do("GET", "/api/me", nil,
		map[string]string{"Authorization": "Bearer " + apiTokenPrefix + "000000000000_tropcourt"}), http.StatusUnauthorized)
	expectCode(t, anon.do("GET", "/api/me", nil, map[string]string{"Authorization": "Basic abc"}), http.StatusUnauthorized)

	// Révocation : le porteur est refusé dès la requête suivante.
	list := owner.get("/api/me/api-tokens").json()["tokens"].([]any)
	if len(list) != 1 {
		t.Fatalf("%d jetons", len(list))
	}
	if last, _ := list[0].(map[string]any)["last_used"].(float64); last <= 0 {
		t.Fatal("dernière utilisation du jeton non notée")
	}
	id := list[0].(map[string]any)["id"].(string)
	expectCode(t, owner.del("/api/me/api-tokens/"+id), http.StatusOK)
	expectCode(t, anon.do("GET", "/api/me", nil, map[string]string{"Authorization": "Bearer " + tok}), http.StatusUnauthorized)
}

func TestLoginLinkSignIn(t *testing.T) {
	e := setup(t)
	owner := e.owner()

	r := owner.post("/api/me/login-links", J{"name": "Marque-page", "days": 7, "current_password": testPassword})
	expectCode(t, r, http.StatusOK)
	link, _ := r.json()["url"].(string)
	tok := loginLinkToken(t, link)
	parts := strings.SplitN(tok, "_", 3)

	raw, _ := os.ReadFile(mgrConfFile)
	if strings.Contains(string(raw), tok) || strings.Contains(string(raw), parts[2]) {
		t.Fatal("secret de lien en clair dans la configuration")
	}
	if !strings.Contains(string(raw), tokenDigest(parts[2])) {
		t.Fatal("empreinte du lien absente de la configuration")
	}

	// La page de confirmation ne connecte pas à elle seule.
	page := e.client().get("/login/link/" + tok)
	expectCode(t, page, http.StatusOK)
	if !strings.Contains(page.text(), "admin") || strings.Contains(page.text(), "{{") {
		t.Fatalf("page inattendue : %s", page.text())
	}
	form := linkFields(t, page.text())

	// Sans le cookie posé par la page, le POST est refusé (CSRF de connexion).
	direct := e.client()
	expectCode(t, postForm(direct, "/login/link", form), http.StatusNotFound)
	expectCode(t, direct.get("/api/me"), http.StatusUnauthorized)

	// Avec la page ouverte dans le même navigateur : session ouverte.
	visitor := e.client()
	page = visitor.get("/login/link/" + tok)
	expectCode(t, page, http.StatusOK)
	r = postForm(visitor, "/login/link", linkFields(t, page.text()))
	expectCode(t, r, http.StatusFound)
	if loc := r.header.Get("Location"); loc != "/" {
		t.Fatalf("redirection %q", loc)
	}
	r = visitor.get("/api/me")
	expectCode(t, r, http.StatusOK)
	if !strings.Contains(r.text(), `"username":"admin"`) {
		t.Fatalf("compte inattendu : %s", r.text())
	}

	// Un lien reste utilisable (une adresse de marque-page), puis se révoque.
	second := e.client()
	page = second.get("/login/link/" + tok)
	expectCode(t, page, http.StatusOK)
	expectCode(t, postForm(second, "/login/link", linkFields(t, page.text())), http.StatusFound)

	links := owner.get("/api/me/login-links").json()["links"].([]any)
	if len(links) != 1 {
		t.Fatalf("%d liens", len(links))
	}
	id := links[0].(map[string]any)["id"].(string)
	expectCode(t, owner.del("/api/me/login-links/"+id), http.StatusOK)
	r = e.client().get("/login/link/" + tok)
	expectCode(t, r, http.StatusNotFound)
	if !strings.Contains(r.text(), "invalide") || strings.Contains(r.text(), "{{") {
		t.Fatalf("page de lien révoqué : %s", r.text())
	}
}

func TestTokenLogin(t *testing.T) {
	e := setup(t)
	owner := e.owner()

	// Jeton d'API : connexion par le formulaire, sans en-tête Authorization.
	r := owner.post("/api/me/api-tokens", J{"name": "interface", "current_password": testPassword})
	expectCode(t, r, http.StatusOK)
	apiTok := r.json()["token"].(string)

	byAPI := e.client()
	expectCode(t, byAPI.post("/api/login/token", J{"token": apiTok}), http.StatusOK)
	expectCode(t, byAPI.get("/api/me"), http.StatusOK)

	// Lien de connexion collé en entier : l'adresse affichée est acceptée.
	r = owner.post("/api/me/login-links", J{"days": 7, "current_password": testPassword})
	expectCode(t, r, http.StatusOK)
	linkURL := r.json()["url"].(string)
	byLink := e.client()
	expectCode(t, byLink.post("/api/login/token", J{"token": linkURL}), http.StatusOK)
	expectCode(t, byLink.get("/api/me"), http.StatusOK)

	// Jeton inconnu : refusé, aucune session.
	bad := e.client()
	expectCode(t, bad.post("/api/login/token", J{"token": "fml_000000000000_invalide"}), http.StatusUnauthorized)
	expectCode(t, bad.get("/api/me"), http.StatusUnauthorized)

	// Jeton révoqué : refusé.
	list := owner.get("/api/me/api-tokens").json()["tokens"].([]any)
	id := list[0].(map[string]any)["id"].(string)
	expectCode(t, owner.del("/api/me/api-tokens/"+id), http.StatusOK)
	expectCode(t, e.client().post("/api/login/token", J{"token": apiTok}), http.StatusUnauthorized)
}

func TestLoginLinkNoExpiry(t *testing.T) {
	e := setup(t)
	owner := e.owner()

	// 0 sans confirmation explicite : refusé (pas de lien permanent par accident).
	expectCode(t, owner.post("/api/me/login-links", J{"name": "Permanent", "days": 0, "current_password": testPassword}), http.StatusBadRequest)

	// 0 avec never_expires : accepté et affiché comme tel.
	r := owner.post("/api/me/login-links", J{"name": "Permanent", "days": 0, "never_expires": true, "current_password": testPassword})
	expectCode(t, r, http.StatusOK)
	if exp := r.json()["link"].(map[string]any)["expires"].(float64); exp != 0 {
		t.Fatalf("expiration inattendue : %v", exp)
	}
	firstID := r.json()["link"].(map[string]any)["id"].(string)
	tok := loginLinkToken(t, r.json()["url"].(string))

	page := e.client().get("/login/link/" + tok)
	expectCode(t, page, http.StatusOK)
	if !strings.Contains(page.text(), "Jamais") {
		t.Fatalf("page inattendue : %s", page.text())
	}

	// Le lien reste utilisable et reste listé.
	visitor := e.client()
	page = visitor.get("/login/link/" + tok)
	expectCode(t, page, http.StatusOK)
	expectCode(t, postForm(visitor, "/login/link", linkFields(t, page.text())), http.StatusFound)
	expectCode(t, visitor.get("/api/me"), http.StatusOK)
	if links := owner.get("/api/me/login-links").json()["links"].([]any); len(links) != 1 {
		t.Fatalf("%d liens", len(links))
	}

	// Un seul lien sans expiration par compte, à la création comme à la modification.
	expectCode(t, owner.post("/api/me/login-links", J{"days": 0, "never_expires": true, "current_password": testPassword}), http.StatusBadRequest)
	r = owner.post("/api/me/login-links", J{"name": "Portable", "days": 7, "current_password": testPassword})
	expectCode(t, r, http.StatusOK)
	secondID := r.json()["link"].(map[string]any)["id"].(string)
	expectCode(t, owner.send("PATCH", "/api/me/login-links/"+secondID, J{"days": 0, "never_expires": true, "current_password": testPassword}), http.StatusBadRequest)

	// Le lien permanent révoqué libère la place.
	expectCode(t, owner.del("/api/me/login-links/"+firstID), http.StatusOK)
	expectCode(t, owner.send("PATCH", "/api/me/login-links/"+secondID, J{"days": 0, "never_expires": true, "current_password": testPassword}), http.StatusOK)
	if links := owner.get("/api/me/login-links").json()["links"].([]any); len(links) != 1 || links[0].(map[string]any)["expires"].(float64) != 0 {
		t.Fatalf("liens après modification : %v", links)
	}
}

func TestLoginLinkValidity(t *testing.T) {
	e := setup(t)
	owner := e.owner()

	// Durée finie : 1 à 365 jours ; 0 exige une confirmation explicite.
	for _, days := range []int{-1, 0, 366, 9999} {
		expectCode(t, owner.post("/api/me/login-links", J{"days": days, "current_password": testPassword}), http.StatusBadRequest)
	}
	r := owner.post("/api/me/login-links", J{"days": 365, "current_password": testPassword})
	expectCode(t, r, http.StatusOK)
	if exp := r.json()["link"].(map[string]any)["expires"].(float64); exp < float64(time.Now().AddDate(0, 0, 364).Unix()) {
		t.Fatalf("expiration trop proche : %v", exp)
	}
	expectCode(t, owner.post("/api/me/login-links", J{"days": 1, "current_password": testPassword}), http.StatusOK)
}

func TestLoginLinkExpiryUpdate(t *testing.T) {
	e := setup(t)
	owner := e.owner()
	expectCode(t, createUser(owner, J{"username": "alice"}), http.StatusOK)
	alice := e.loginAs("alice", otherPassword)

	r := owner.post("/api/me/login-links", J{"name": "Portable", "days": 7, "current_password": testPassword})
	expectCode(t, r, http.StatusOK)
	tok := loginLinkToken(t, r.json()["url"].(string))
	id := r.json()["link"].(map[string]any)["id"].(string)

	// Un autre compte ne modifie pas le lien ; le mot de passe est redemandé.
	expectCode(t, alice.send("PATCH", "/api/me/login-links/"+id, J{"days": 30, "current_password": otherPassword}), http.StatusNotFound)
	expectCode(t, owner.send("PATCH", "/api/me/login-links/"+id, J{"days": 30, "current_password": "mauvais"}), http.StatusForbidden)

	// Même plafond et même confirmation qu'à la création.
	expectCode(t, owner.send("PATCH", "/api/me/login-links/"+id, J{"days": 9999, "current_password": testPassword}), http.StatusBadRequest)
	expectCode(t, owner.send("PATCH", "/api/me/login-links/"+id, J{"days": 366, "current_password": testPassword}), http.StatusBadRequest)
	r = owner.send("PATCH", "/api/me/login-links/"+id, J{"days": 365, "current_password": testPassword})
	expectCode(t, r, http.StatusOK)
	if exp := r.json()["link"].(map[string]any)["expires"].(float64); exp < float64(time.Now().AddDate(0, 0, 364).Unix()) {
		t.Fatalf("expiration trop proche : %v", exp)
	}
	expectCode(t, owner.send("PATCH", "/api/me/login-links/"+id, J{"days": 0, "current_password": testPassword}), http.StatusBadRequest)
	expectCode(t, owner.send("PATCH", "/api/me/login-links/"+id, J{"days": 0, "never_expires": true, "current_password": testPassword}), http.StatusOK)
	links := owner.get("/api/me/login-links").json()["links"].([]any)
	if len(links) != 1 || links[0].(map[string]any)["expires"].(float64) != 0 {
		t.Fatalf("liens après modification : %v", links)
	}
	expectCode(t, owner.send("PATCH", "/api/me/login-links/"+id, J{"days": -1, "current_password": testPassword}), http.StatusBadRequest)

	// Le lien modifié reste utilisable.
	visitor := e.client()
	page := visitor.get("/login/link/" + tok)
	expectCode(t, page, http.StatusOK)
	expectCode(t, postForm(visitor, "/login/link", linkFields(t, page.text())), http.StatusFound)
}

func TestLoginLinkExpired(t *testing.T) {
	e := setup(t)
	owner := e.owner()
	r := owner.post("/api/me/login-links", J{"days": 1, "current_password": testPassword})
	expectCode(t, r, http.StatusOK)
	tok := loginLinkToken(t, r.json()["url"].(string))

	if err := tokensUpdate(loginLinksKey, func(list map[string]any) {
		for _, v := range list {
			v.(map[string]any)["expires"] = float64(time.Now().Add(-time.Hour).Unix())
		}
	}); err != nil {
		t.Fatal(err)
	}
	expectCode(t, e.client().get("/login/link/"+tok), http.StatusNotFound)
	if links := owner.get("/api/me/login-links").json()["links"].([]any); len(links) != 0 {
		t.Fatalf("lien expiré encore listé : %v", links)
	}
}

func TestLoginLinkOwnership(t *testing.T) {
	e := setup(t)
	owner := e.owner()
	expectCode(t, createUser(owner, J{"username": "alice"}), http.StatusOK)
	alice := e.loginAs("alice", otherPassword)

	r := owner.post("/api/me/login-links", J{"days": 7, "current_password": testPassword})
	expectCode(t, r, http.StatusOK)
	id := r.json()["link"].(map[string]any)["id"].(string)

	// Un autre compte ne voit pas les liens du propriétaire et ne peut pas les
	// révoquer.
	if links := alice.get("/api/me/login-links").json()["links"].([]any); len(links) != 0 {
		t.Fatalf("liens visibles depuis un autre compte : %v", links)
	}
	expectCode(t, alice.del("/api/me/login-links/"+id), http.StatusNotFound)
}
