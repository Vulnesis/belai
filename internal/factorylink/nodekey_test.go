package factorylink

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"sync"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/credentials"
)

// memKeychain is an in-memory keychain shared by every home in a test, as the
// OS keychain is shared by every belai home of one user.
type memKeychain struct {
	mu sync.Mutex
	m  map[string]string
}

func (k *memKeychain) Name() string    { return "mem" }
func (k *memKeychain) Available() bool { return true }
func (k *memKeychain) Get(a string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if s, ok := k.m[a]; ok {
		return s, nil
	}
	return "", errors.New("not found")
}
func (k *memKeychain) Set(a, s string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.m[a] = s
	return nil
}
func (k *memKeychain) Delete(a string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.m, a)
	return nil
}

func useMemKeychain(t *testing.T) *memKeychain {
	t.Helper()
	kc := &memKeychain{m: map[string]string{}}
	old := keychain
	keychain = func() credentials.Keychain { return kc }
	t.Cleanup(func() { keychain = old })
	return kc
}

func nodeCert(t *testing.T, cn string) (ed25519.PrivateKey, []byte) {
	t.Helper()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return key, der
}

// Two belai homes of one user joined to the same server each keep their own
// node key: the second join does not overwrite the first, and removing one
// leaves the other working.
func TestTwoHomesOfOneServerKeepTheirOwnNodeKeys(t *testing.T) {
	useMemKeychain(t)
	homeA, homeB := t.TempDir(), t.TempDir()
	keyA, certA := nodeCert(t, "a")
	keyB, certB := nodeCert(t, "b")
	pa := &Profile{ServerID: "srv-1", NodeID: "node-a"}
	pb := &Profile{ServerID: "srv-1", NodeID: "node-b"}
	if err := save(homeA, pa, keyA, certA, certA); err != nil {
		t.Fatal(err)
	}
	if err := save(homeB, pb, keyB, certB, certB); err != nil {
		t.Fatal(err)
	}
	if pa.KeyInFile || pb.KeyInFile {
		t.Fatal("keys should be in the keychain")
	}
	if _, err := pa.certificate(); err != nil {
		t.Fatalf("home A after home B joined: %v", err)
	}
	if _, err := pb.certificate(); err != nil {
		t.Fatalf("home B: %v", err)
	}
	if err := Remove(homeB, pb); err != nil {
		t.Fatal(err)
	}
	if _, err := pa.certificate(); err != nil {
		t.Fatalf("home A after home B left: %v", err)
	}
}

// A key saved under the server-only account is read once and moved to the
// node's account; a legacy key that is another node's is not taken.
func TestALegacyNodeKeyIsMovedOnlyWhenItMatches(t *testing.T) {
	kc := useMemKeychain(t)
	home := t.TempDir()
	key, cert := nodeCert(t, "a")
	p := &Profile{ServerID: "srv-2", NodeID: "node-a"}
	if err := save(home, p, key, cert, cert); err != nil {
		t.Fatal(err)
	}
	pemKey, _ := kc.Get(keyAccount("srv-2", "node-a"))
	_ = kc.Delete(keyAccount("srv-2", "node-a"))
	_ = kc.Set(legacyKeyAccount("srv-2"), pemKey)
	if _, err := p.certificate(); err != nil {
		t.Fatalf("legacy key: %v", err)
	}
	if _, err := kc.Get(keyAccount("srv-2", "node-a")); err != nil {
		t.Fatal("the legacy key was not moved to the node's account")
	}
	if _, err := kc.Get(legacyKeyAccount("srv-2")); err == nil {
		t.Fatal("the legacy account was kept after the move")
	}

	// Another node's key in the legacy account is left alone.
	other, _ := nodeCert(t, "other")
	der, _ := x509.MarshalPKCS8PrivateKey(other)
	_ = kc.Delete(keyAccount("srv-2", "node-a"))
	_ = kc.Set(legacyKeyAccount("srv-2"), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
	if _, err := p.certificate(); err == nil {
		t.Fatal("took another node's key")
	}
	if _, err := kc.Get(legacyKeyAccount("srv-2")); err != nil {
		t.Fatal("deleted another node's legacy key")
	}
}
