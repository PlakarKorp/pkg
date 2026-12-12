package signify

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	gosignify "github.com/PlakarKorp/go-signify"
)

// Fixtures were produced by the real toolchain — keys from gosignify -G,
// signatures from sumsign — so these tests fail if plakar ever stops agreeing
// with the tools that actually sign releases.
func fixture(t *testing.T, name string) []byte {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("reading fixture %s: %v", name, err)
	}

	return data
}

// signedArtifact generates a fresh keypair and an embedded signature over a
// SHA256 checksum line for name/content, mirroring what sumsign produces.
func signedArtifact(t *testing.T, name string, content []byte) (*gosignify.PublicKey, *gosignify.SecretKey, []byte) {
	t.Helper()

	pk, sk, err := gosignify.GenerateKey("test key")
	if err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(content)
	msg := []byte(fmt.Sprintf("SHA256 (%s) = %s\n", name, hex.EncodeToString(sum[:])))

	sig, err := sk.SignEmbedded(msg, "verify with test.pub").Marshal()
	if err != nil {
		t.Fatal(err)
	}

	return pk, sk, sig
}

func storeFor(t *testing.T, pk *gosignify.PublicKey, scopes ...string) *TrustStore {
	t.Helper()

	parsed := make([]*Scope, 0, len(scopes))
	for _, s := range scopes {
		parsed = append(parsed, mustScope(t, s))
	}

	return NewTrustStore(&TrustedKey{Name: "test", Key: pk, Scopes: parsed})
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}
