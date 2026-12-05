// Signature détachée des sommes de mise à jour du panel.

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPanelUpdateSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sums := filepath.Join(t.TempDir(), "SHA256SUMS")
	data := []byte("sommes de mise à jour")
	if err := os.WriteFile(sums, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(priv, data)
	if !verifyPanelSignature(pub, sums, sig) {
		t.Fatal("signature valide refusée")
	}
	bad := append([]byte(nil), sig...)
	bad[0] ^= 0xff
	for _, s := range [][]byte{bad, sig[:len(sig)-1], nil} {
		if verifyPanelSignature(pub, sums, s) {
			t.Fatalf("signature invalide acceptée (%d octets)", len(s))
		}
	}
	if err := os.WriteFile(sums, append(data, '!'), 0o600); err != nil {
		t.Fatal(err)
	}
	if verifyPanelSignature(pub, sums, sig) {
		t.Fatal("sommes modifiées acceptées")
	}

	saved := panelUpdatePublicKeyB64
	t.Cleanup(func() { panelUpdatePublicKeyB64 = saved })
	panelUpdatePublicKeyB64 = base64.StdEncoding.EncodeToString(pub)
	if !bytes.Equal(panelUpdateKey(), pub) {
		t.Fatal("clé publique mal décodée")
	}
	panelUpdatePublicKeyB64 = "pas-une-cle"
	if panelUpdateKey() != nil {
		t.Fatal("clé invalide acceptée")
	}
}

func TestInstallPanelBinary(t *testing.T) {
	saved := execCmd
	t.Cleanup(func() { execCmd = saved })
	execCmd = func(args []string, _ time.Duration, _ *string) (bool, string, string) {
		if len(args) != 2 || args[1] != "--version" {
			t.Fatalf("commande inattendue : %v", args)
		}
		return true, "test", ""
	}

	dir := t.TempDir()
	src := filepath.Join(dir, "telecharge")
	exe := filepath.Join(dir, "frp-manager")
	if err := os.WriteFile(src, []byte("nouveau"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("ancien"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := installPanelBinary(FR, src, exe); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil || string(data) != "nouveau" {
		t.Fatalf("binaire non remplacé : %q, %v", data, err)
	}
	if _, err := os.Stat(exe + ".new"); !os.IsNotExist(err) {
		t.Fatalf("fichier temporaire restant : %v", err)
	}

	// Un binaire qui ne démarre pas ne remplace pas l'exécutable en place.
	execCmd = func([]string, time.Duration, *string) (bool, string, string) {
		return false, "", "boom"
	}
	if err := installPanelBinary(FR, src, exe); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("erreur inattendue : %v", err)
	}
	if data, err := os.ReadFile(exe); err != nil || string(data) != "nouveau" {
		t.Fatalf("binaire remplacé malgré l'échec : %q, %v", data, err)
	}
	if _, err := os.Stat(exe + ".new"); !os.IsNotExist(err) {
		t.Fatalf("fichier temporaire restant après échec : %v", err)
	}
}
