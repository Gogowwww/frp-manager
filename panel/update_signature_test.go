// Signature détachée des archives de mise à jour du panel.

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func TestPanelUpdateSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "frp-manager.zip")
	data := []byte("archive de mise à jour")
	if err := os.WriteFile(archive, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(priv, data)
	if !verifyPanelSignature(pub, archive, sig) {
		t.Fatal("signature valide refusée")
	}
	bad := append([]byte(nil), sig...)
	bad[0] ^= 0xff
	for _, s := range [][]byte{bad, sig[:len(sig)-1], nil} {
		if verifyPanelSignature(pub, archive, s) {
			t.Fatalf("signature invalide acceptée (%d octets)", len(s))
		}
	}
	if err := os.WriteFile(archive, append(data, '!'), 0o600); err != nil {
		t.Fatal(err)
	}
	if verifyPanelSignature(pub, archive, sig) {
		t.Fatal("archive modifiée acceptée")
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
