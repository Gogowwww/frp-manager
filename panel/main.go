// FRP Manager : panel web de gestion de frps et frpc.

package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

var serverOnce sync.Once

// initServer : fichiers du site, pages, et la route de repli (une seule fois).
func initServer() {
	serverOnce.Do(func() {
		loadAssets()
		loadPages()
		// Toute autre adresse : mêmes contrôles (configuration initiale, CSRF), puis 404
		route("/", "", notFound)
	})
}

// generateSelfSignedCert : certificat auto-signé (10 ans) pour le HTTPS du panel.
func generateSelfSignedCert() error {
	if err := os.MkdirAll(sslCertDir, 0o700); err != nil {
		return err
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	tpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "frp-manager", Organization: []string{"FRP Manager"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(sslKeyFile, keyPEM, 0o600); err != nil {
		return err
	}
	return os.WriteFile(sslCertFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
}

// panelBindHost : adresse d'écoute effective du panel. FRP_MANAGER_HOST
// (docker-compose.yml) passe avant bind_host : c'est cette valeur que les
// réglages du panel doivent montrer.
// panelBindHost: effective panel listening address. FRP_MANAGER_HOST
// (docker-compose.yml) takes precedence over bind_host: this is the value the
// panel settings must show.
func panelBindHost() string {
	if h := strings.TrimSpace(os.Getenv("FRP_MANAGER_HOST")); h != "" {
		return h
	}
	return str(cfg(), "bind_host", "0.0.0.0")
}

// tlsConfig : certificat du panel, ou nil (HTTP) si ssl_enabled est faux ou
// si le certificat ne peut être ni lu ni créé.
func tlsConfig() *tls.Config {
	if !boolv(cfg(), "ssl_enabled", true) {
		return nil
	}
	l := systemLang()
	if !fileExists(sslCertFile) || !fileExists(sslKeyFile) {
		if err := generateSelfSignedCert(); err != nil {
			log.Printf("[WARN] %s", l.M(fmt.Sprintf("Impossible de générer le certificat SSL — démarrage en HTTP (%v)", err),
				fmt.Sprintf("Cannot generate the SSL certificate — starting over HTTP (%v)", err)))
			return nil
		}
	}
	cert, err := tls.LoadX509KeyPair(sslCertFile, sslKeyFile)
	if err != nil {
		log.Printf("[WARN] %s", l.M(fmt.Sprintf("Certificat SSL invalide (%v) — démarrage en HTTP", err),
			fmt.Sprintf("Invalid SSL certificate (%v) — starting over HTTP", err)))
		return nil
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
}

func main() {
	log.SetFlags(0)
	setCfg(loadManagerConfig())
	for _, arg := range os.Args[1:] {
		switch arg {
		case "--reset-password":
			os.Exit(resetPasswordCLI())
		case "--install-frp":
			os.Exit(installFrpCLI())
		case "--version":
			fmt.Println(panelVersion)
			return
		}
	}
	ensureManagerConfig()
	ensureSetupToken()
	// Le mode autonome vérifie ses configs dans ensureStandaloneConfigs.
	// Standalone mode checks its configs in ensureStandaloneConfigs.
	if !standalone {
		warnDefaultFrpTokens()
	}
	initServer()

	host := panelBindHost()
	port := intv(cfg(), "bind_port", 8765)
	if port <= 0 {
		port = 8765
	}
	tc := tlsConfig()
	sessionCookieSecure = tc != nil || boolv(cfg(), "cookie_secure", false)
	proto := "http"
	if tc != nil {
		proto = "https"
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	// Journal de démarrage dans une seule langue : celle du système (LANG),
	// anglais par défaut, comme les messages des tâches de fond
	// Startup log in a single language: the system's (LANG), English by
	// default, like the background task messages
	l := systemLang()
	log.Printf("[INFO] %s", l.M(fmt.Sprintf("FRP Manager %s démarré sur %s://%s", panelVersion, proto, addr),
		fmt.Sprintf("FRP Manager %s started on %s://%s", panelVersion, proto, addr)))
	if needsSetup() {
		log.Printf("[INFO] %s", l.M("Aucun mot de passe : ouvrez le panel pour créer l'identifiant administrateur.",
			"No password: open the panel to create the administrator login."))
		if tok := setupToken(); tok != "" {
			log.Printf("[INFO] %s", l.M("Jeton d'installation : "+tok, "Setup token: "+tok))
		}
		if host != "127.0.0.1" && host != "::1" && host != "localhost" {
			log.Printf("[WARN] %s", l.M("Le panel écoute sur "+host+" sans mot de passe : configurez-le sans attendre. Le jeton d'installation est exigé.",
				"The panel listens on "+host+" without a password: set it up right away. The setup token is required."))
		}
	}
	if !mirrorsAllowed() {
		log.Printf("[INFO] %s", l.M("Miroirs de téléchargement tiers désactivés", "Third-party download mirrors disabled"))
	}
	if standalone {
		// Conteneur autonome : le panel lance frps et frpc, et les arrête avec lui
		// Standalone container: the panel runs frps and frpc, and stops them with it
		log.Printf("[INFO] %s", l.M("Mode autonome : frps et frpc lancés par le panel", "Standalone mode: frps and frpc run by the panel"))
		go handleShutdown()
		go standaloneBoot()
	}
	go fwSyncLoop()
	go siteCertRenewLoop()
	go webhookWorker()
	go webhookMonitorLoop()
	go tunnelHealthLoop()
	go statsLoop()
	go netStatsLoop()
	webhookEmit("panel.started", [2]string{"Panel démarré", "Panel started"},
		[2]string{fmt.Sprintf("FRP Manager %s écoute sur %s.", panelVersion, addr), fmt.Sprintf("FRP Manager %s is listening on %s.", panelVersion, addr)},
		"", nil)

	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		TLSConfig:         tc,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          log.New(discardTLSNoise{}, "", 0),
	}
	ln, err := panelListener(addr)
	if err != nil {
		log.Fatalf("[ERROR] %v", err)
	}
	if tc != nil {
		err = srv.ServeTLS(ln, "", "")
	} else {
		err = srv.Serve(ln)
	}
	log.Fatalf("[ERROR] %v", err)
}

// panelListener : écoute du panel avec MPTCP désactivé. Depuis Go 1.24, les
// listeners Go activent MPTCP par défaut sous Linux ; l'exploit RCE démontré de
// CVE-2026-98432 (use-after-free du noyau IPv4/TCP) vise justement un listener
// MPTCP. Le patch noyau reste la vraie correction ; ceci retire le vecteur
// démontré, comme GODEBUG=multipathtcp=0 pour frps et frpc.
func panelListener(addr string) (net.Listener, error) {
	lc := net.ListenConfig{}
	lc.SetMultipathTCP(false)
	return lc.Listen(context.Background(), "tcp", addr)
}

// discardTLSNoise : les poignées de main TLS refusées (certificat auto-signé
// pas encore accepté par le navigateur) ne remplissent pas le journal.
type discardTLSNoise struct{}

func (discardTLSNoise) Write(p []byte) (int, error) {
	s := string(p)
	if len(s) > 0 && !contains(s, "TLS handshake error") {
		os.Stderr.Write(p)
	}
	return len(p), nil
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
