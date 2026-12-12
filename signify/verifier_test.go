package signify

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	gosignify "github.com/PlakarKorp/go-signify"
	"github.com/PlakarKorp/pkg"
)

const testOrigin = "https://plakar.io/dist/plugins/kloset/"

// plakarStore builds a trust store holding the real fixture key, scoped to the
// test origin and to local installs.
func plakarStore(t *testing.T, scopes ...string) *TrustStore {
	t.Helper()

	if len(scopes) == 0 {
		scopes = []string{testOrigin, LocalScope}
	}

	pk, err := gosignify.ParsePublicKey(fixture(t, "plakar-20260815.pub"))
	if err != nil {
		t.Fatal(err)
	}

	parsed := make([]*Scope, 0, len(scopes))
	for _, s := range scopes {
		parsed = append(parsed, mustScope(t, s))
	}

	return NewTrustStore(&TrustedKey{
		Name:    "plakar-20260815",
		Key:     pk,
		Scopes:  parsed,
		Builtin: true,
	})
}

const artifactName = "s3_v1.1.2_linux_amd64.ptar"

// The happy path, end to end, against artifacts signed by the real toolchain.
func TestVerifyArtifact(t *testing.T) {
	v := NewVerifier(plakarStore(t))

	res, err := v.VerifyArtifact(
		testOrigin,
		artifactName,
		fixture(t, "art.sum.sig"),
		bytes.NewReader(fixture(t, artifactName)),
	)
	if err != nil {
		t.Fatalf("VerifyArtifact on a genuine artifact: %v", err)
	}

	if res.Key.Name != "plakar-20260815" {
		t.Errorf("verified by %q, want plakar-20260815", res.Key.Name)
	}

	if res.Filename != artifactName {
		t.Errorf("filename = %q, want %q", res.Filename, artifactName)
	}
}

// Tampering with the artifact must be caught by the digest comparison, even
// though the signature itself is untouched and still valid.
func TestVerifyRejectsTamperedArtifact(t *testing.T) {
	v := NewVerifier(plakarStore(t))

	_, err := v.VerifyArtifact(
		testOrigin,
		artifactName,
		fixture(t, "art.sum.sig"),
		strings.NewReader("this is NOT the artifact content\n"),
	)

	if !errors.Is(err, ErrDigestMismatch) {
		t.Errorf("got %v, want ErrDigestMismatch", err)
	}
}

// The attack the filename binding exists to stop: a genuine, validly signed
// artifact served under a different package's name.
func TestVerifyRejectsSubstitutedPackage(t *testing.T) {
	v := NewVerifier(plakarStore(t))

	_, err := v.VerifyArtifact(
		testOrigin,
		"postgresql_v1.0.0_linux_amd64.ptar", // asked for postgresql...
		fixture(t, "art.sum.sig"),            // ...served s3's signature
		bytes.NewReader(fixture(t, artifactName)),
	)

	if !errors.Is(err, ErrNameMismatch) || !errors.Is(err, ErrNoChecksum) {
		t.Errorf("got %v, want ErrNameMismatch wrapping ErrNoChecksum", err)
	}
}

// A key trusted for one registry must not vouch for another.
func TestVerifyRejectsOutOfScopeOrigin(t *testing.T) {
	v := NewVerifier(plakarStore(t, testOrigin))

	_, err := v.VerifyArtifact(
		"https://evil.example.com/plugins/",
		artifactName,
		fixture(t, "art.sum.sig"),
		bytes.NewReader(fixture(t, artifactName)),
	)

	if !errors.Is(err, ErrNoTrustedKey) {
		t.Errorf("got %v, want ErrNoTrustedKey", err)
	}
}

// A key scoped to a registry must not validate a file handed over locally.
func TestVerifyRejectsLocalWhenNotScopedForIt(t *testing.T) {
	v := NewVerifier(plakarStore(t, testOrigin))

	_, err := v.VerifyArtifact(
		LocalScope,
		artifactName,
		fixture(t, "art.sum.sig"),
		bytes.NewReader(fixture(t, artifactName)),
	)

	if !errors.Is(err, ErrNoTrustedKey) {
		t.Errorf("got %v, want ErrNoTrustedKey", err)
	}
}

func TestVerifyAcceptsLocalWhenScopedForIt(t *testing.T) {
	v := NewVerifier(plakarStore(t, LocalScope))

	if _, err := v.VerifyArtifact(
		LocalScope,
		artifactName,
		fixture(t, "art.sum.sig"),
		bytes.NewReader(fixture(t, artifactName)),
	); err != nil {
		t.Errorf("VerifyArtifact: %v", err)
	}
}

// An artifact signed by a key we do not trust at all.
func TestVerifyRejectsUnknownKey(t *testing.T) {
	other, err := gosignify.ParsePublicKey(fixture(t, "other.pub"))
	if err != nil {
		t.Fatal(err)
	}

	store := NewTrustStore(&TrustedKey{
		Name:   "other",
		Key:    other,
		Scopes: []*Scope{mustScope(t, testOrigin)},
	})

	_, err = NewVerifier(store).VerifyArtifact(
		testOrigin,
		artifactName,
		fixture(t, "art.sum.sig"),
		bytes.NewReader(fixture(t, artifactName)),
	)

	if !errors.Is(err, ErrUntrusted) {
		t.Errorf("got %v, want ErrUntrusted", err)
	}
}

func TestVerifyRejectsUnsigned(t *testing.T) {
	v := NewVerifier(plakarStore(t))

	_, err := v.VerifyArtifact(testOrigin, artifactName, nil,
		bytes.NewReader(fixture(t, artifactName)))

	if !errors.Is(err, ErrUnsigned) {
		t.Errorf("got %v, want ErrUnsigned", err)
	}
}

// A package that ships a signature is always verified, and a bad one is
// always fatal, whatever leniency the caller applies to unsigned artifacts.
func TestSignedArtifactsAreAlwaysVerified(t *testing.T) {
	v := NewVerifier(plakarStore(t))

	// Genuine artifact under the wrong name: still rejected.
	_, err := v.VerifyArtifact(testOrigin, "postgresql_v1.0.0_linux_amd64.ptar",
		fixture(t, "art.sum.sig"), bytes.NewReader(fixture(t, artifactName)))
	if !errors.Is(err, ErrNameMismatch) {
		t.Errorf("got %v, want ErrNameMismatch", err)
	}

	// Tampered content with a valid signature: still rejected.
	_, err = v.VerifyArtifact(testOrigin, artifactName,
		fixture(t, "art.sum.sig"), strings.NewReader("tampered"))
	if !errors.Is(err, gosignify.ErrDigestMismatch) {
		t.Errorf("got %v, want ErrDigestMismatch", err)
	}

	// Signed by a key we do not trust: still rejected.
	other, err := gosignify.ParsePublicKey(fixture(t, "other.pub"))
	if err != nil {
		t.Fatal(err)
	}

	store := NewTrustStore(&TrustedKey{
		Name: "other", Key: other, Scopes: []*Scope{mustScope(t, testOrigin)},
	})

	v2 := NewVerifier(store)

	if _, err := v2.VerifyArtifact(testOrigin, artifactName,
		fixture(t, "art.sum.sig"), bytes.NewReader(fixture(t, artifactName))); !errors.Is(err, ErrUntrusted) {
		t.Errorf("got %v, want ErrUntrusted", err)
	}
}

// A detached signature carries no checksum, so there is nothing to bind the
// artifact to and it must be refused rather than accepted on the strength of
// the signature alone.
func TestVerifyRejectsDetachedSignature(t *testing.T) {
	lines := strings.SplitN(string(fixture(t, "art.sum.sig")), "\n", 3)
	detached := []byte(lines[0] + "\n" + lines[1] + "\n")

	_, err := NewVerifier(plakarStore(t)).VerifyArtifact(
		testOrigin, artifactName, detached,
		bytes.NewReader(fixture(t, artifactName)),
	)

	if !errors.Is(err, ErrNoChecksum) {
		t.Errorf("got %v, want ErrNoChecksum", err)
	}
}

func TestVerifyRejectsNonSHA256Checksum(t *testing.T) {
	_, sk, err := gosignify.GenerateKey("test")
	if err != nil {
		t.Fatal(err)
	}

	sums := "MD5 (" + artifactName + ") = " + strings.Repeat("a", 32) + "\n"

	sig, err := sk.SignEmbedded([]byte(sums), "c").Marshal()
	if err != nil {
		t.Fatal(err)
	}

	store := NewTrustStore(&TrustedKey{
		Name: "t", Key: sk.Public(), Scopes: []*Scope{mustScope(t, testOrigin)},
	})

	_, err = NewVerifier(store).VerifyArtifact(testOrigin, artifactName, sig,
		bytes.NewReader(fixture(t, artifactName)))

	if !errors.Is(err, ErrBadChecksum) {
		t.Errorf("got %v, want ErrBadChecksum", err)
	}
}

func TestTrustStoreFor(t *testing.T) {
	store := plakarStore(t, testOrigin)

	if got := store.For(testOrigin + "community/v1.1.0/s3/"); len(got) != 1 {
		t.Errorf("expected the key to cover a path below its scope, got %d keys", len(got))
	}

	if got := store.For("https://elsewhere.example/"); len(got) != 0 {
		t.Errorf("expected no keys for an unrelated origin, got %d", len(got))
	}
}

func TestVerifyGeneratedSignature(t *testing.T) {
	content := []byte("hello package\n")
	pk, _, sig := signedArtifact(t, "pkg.ptar", content)

	res, err := NewVerifier(storeFor(t, pk, testOrigin)).
		VerifyArtifact(testOrigin, "pkg.ptar", sig, bytes.NewReader(content))
	if err != nil {
		t.Fatalf("VerifyArtifact: %v", err)
	}

	sum := sha256.Sum256(content)
	if !strings.EqualFold(res.Digest, hex.EncodeToString(sum[:])) {
		t.Errorf("digest = %s, want %x", res.Digest, sum)
	}
	if res.Key.Name != "test" || res.Filename != "pkg.ptar" {
		t.Errorf("unexpected result %+v", res)
	}
}

// Changing the signed checksum list after signing must break the signature:
// otherwise an attacker could point a valid signature at a different digest.
func TestVerifyRejectsTamperedMessage(t *testing.T) {
	content := []byte("hello package\n")
	pk, _, sig := signedArtifact(t, "pkg.ptar", content)

	evil := []byte("evil package\n")
	evilSum := sha256.Sum256(evil)

	parsed, err := gosignify.ParseSignature(sig)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Message = []byte(fmt.Sprintf("SHA256 (pkg.ptar) = %x\n", evilSum))
	tampered, err := parsed.Marshal()
	if err != nil {
		t.Fatal(err)
	}

	_, err = NewVerifier(storeFor(t, pk, testOrigin)).
		VerifyArtifact(testOrigin, "pkg.ptar", tampered, bytes.NewReader(evil))
	if !errors.Is(err, gosignify.ErrBadSignature) {
		t.Errorf("got %v, want ErrBadSignature", err)
	}
}

func TestVerifyRejectsTamperedSignatureBytes(t *testing.T) {
	content := []byte("hello package\n")
	pk, _, sig := signedArtifact(t, "pkg.ptar", content)

	parsed, err := gosignify.ParseSignature(sig)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Sig[0] ^= 0xff
	tampered, err := parsed.Marshal()
	if err != nil {
		t.Fatal(err)
	}

	_, err = NewVerifier(storeFor(t, pk, testOrigin)).
		VerifyArtifact(testOrigin, "pkg.ptar", tampered, bytes.NewReader(content))
	if !errors.Is(err, gosignify.ErrBadSignature) {
		t.Errorf("got %v, want ErrBadSignature", err)
	}
}

// A trusted key that claims the signature's key number but holds a different
// ed25519 key must not verify it: the key number is a selector, not proof.
func TestVerifyRejectsWrongKeyWithSameKeyNum(t *testing.T) {
	content := []byte("hello package\n")
	pk, _, sig := signedArtifact(t, "pkg.ptar", content)

	impostor, _, err := gosignify.GenerateKey("impostor")
	if err != nil {
		t.Fatal(err)
	}
	impostor.KeyNum = pk.KeyNum

	_, err = NewVerifier(storeFor(t, impostor, testOrigin)).
		VerifyArtifact(testOrigin, "pkg.ptar", sig, bytes.NewReader(content))
	if !errors.Is(err, gosignify.ErrBadSignature) {
		t.Errorf("got %v, want ErrBadSignature", err)
	}
	if err != nil && !strings.Contains(err.Error(), "test") {
		t.Errorf("error should name the key that failed, got %v", err)
	}
}

func TestVerifyRejectsMalformedSignature(t *testing.T) {
	pk, _, _ := signedArtifact(t, "pkg.ptar", []byte("x"))
	v := NewVerifier(storeFor(t, pk, testOrigin))

	for name, sig := range map[string][]byte{
		"garbage":       []byte("not a signature at all"),
		"bad base64":    []byte("untrusted comment: x\n!!!!\n"),
		"short payload": []byte("untrusted comment: x\nRWRkZWFk\n"),
	} {
		t.Run(name, func(t *testing.T) {
			res, err := v.VerifyArtifact(testOrigin, "pkg.ptar", sig, strings.NewReader("x"))
			if err == nil {
				t.Fatalf("malformed signature accepted: %+v", res)
			}
			if res != nil {
				t.Errorf("result should be nil on error, got %+v", res)
			}
		})
	}
}

// A genuinely signed message that is not a checksum list cannot bind any file.
func TestVerifyRejectsMalformedSignedChecksum(t *testing.T) {
	pk, sk, err := gosignify.GenerateKey("k")
	if err != nil {
		t.Fatal(err)
	}
	sig, err := sk.SignEmbedded([]byte("this is not a checksum line\n"), "c").Marshal()
	if err != nil {
		t.Fatal(err)
	}

	_, err = NewVerifier(storeFor(t, pk, testOrigin)).
		VerifyArtifact(testOrigin, "pkg.ptar", sig, strings.NewReader("x"))
	if !errors.Is(err, gosignify.ErrMalformedChecksum) {
		t.Errorf("got %v, want ErrMalformedChecksum", err)
	}
}

// Verify is the pkg.Verifier entry point: rejections must wrap
// pkg.ErrUnverified and still expose the specific cause.
func TestVerifierImplementsPkgVerifier(t *testing.T) {
	content := []byte("hello package\n")
	pk, _, sig := signedArtifact(t, "pkg.ptar", content)

	var v pkg.Verifier = NewVerifier(storeFor(t, pk, testOrigin))

	art := &pkg.Artifact{Filename: "pkg.ptar", Origin: testOrigin, Signature: sig}
	if err := v.Verify(art, bytes.NewReader(content)); err != nil {
		t.Fatalf("Verify genuine: %v", err)
	}

	err := v.Verify(art, strings.NewReader("tampered"))
	if !errors.Is(err, pkg.ErrUnverified) {
		t.Errorf("got %v, want pkg.ErrUnverified", err)
	}
	if !errors.Is(err, gosignify.ErrDigestMismatch) {
		t.Errorf("got %v, want it to wrap ErrDigestMismatch", err)
	}
	if !strings.Contains(err.Error(), "pkg.ptar") {
		t.Errorf("error should name the artifact: %v", err)
	}

	unsigned := &pkg.Artifact{Filename: "pkg.ptar", Origin: testOrigin}
	err = v.Verify(unsigned, bytes.NewReader(content))
	if !errors.Is(err, pkg.ErrUnverified) || !errors.Is(err, ErrUnsigned) {
		t.Errorf("unsigned: got %v, want ErrUnverified wrapping ErrUnsigned", err)
	}

	other := &pkg.Artifact{Filename: "pkg.ptar", Origin: "https://evil.example/", Signature: sig}
	err = v.Verify(other, bytes.NewReader(content))
	if !errors.Is(err, pkg.ErrUnverified) || !errors.Is(err, ErrNoTrustedKey) {
		t.Errorf("out of scope: got %v, want ErrUnverified wrapping ErrNoTrustedKey", err)
	}
}

func TestSigner(t *testing.T) {
	pk, _, sig := signedArtifact(t, "pkg.ptar", []byte("x"))

	// A key with no scopes is authorised for nothing, but Signer must
	// still name it: it reports who signed, not whether it is trusted.
	store := NewTrustStore(&TrustedKey{Name: "rotated-out", Key: pk})
	v := NewVerifier(store)

	if got := v.Signer(nil); got != "" {
		t.Errorf("Signer(nil) = %q, want empty", got)
	}
	if got := v.Signer([]byte("garbage")); got != "unreadable signature" {
		t.Errorf("Signer(garbage) = %q", got)
	}
	if got := v.Signer(sig); got != "rotated-out" {
		t.Errorf("Signer = %q, want rotated-out", got)
	}

	other, _, otherSig := signedArtifact(t, "pkg.ptar", []byte("x"))
	want := "unknown key " + other.KeyNum.String()
	if got := v.Signer(otherSig); got != want {
		t.Errorf("Signer(unknown) = %q, want %q", got, want)
	}
}

func TestAllowUnsigned(t *testing.T) {
	errRejected := errors.New("rejected")

	cases := []struct {
		name     string
		sig      []byte
		allow    bool
		wantCall bool
	}{
		{"unsigned and allowed", nil, true, false},
		{"unsigned and not allowed", nil, false, true},
		{"signed and allowed", []byte("sig"), true, true},
		{"signed and not allowed", []byte("sig"), false, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			art := &pkg.Artifact{Filename: "pkg.ptar", Origin: LocalScope, Signature: tc.sig}

			called := false
			inner := pkg.VerifierFunc(func(a *pkg.Artifact, rd io.Reader) error {
				called = true
				if a != art {
					t.Errorf("inner verifier got %+v, want the artifact", a)
				}
				return errRejected
			})

			var asked *pkg.Artifact
			v := AllowUnsigned(inner, func(a *pkg.Artifact) bool {
				asked = a
				return tc.allow
			})

			err := v.Verify(art, strings.NewReader("content"))

			if called != tc.wantCall {
				t.Errorf("inner verifier called = %v, want %v", called, tc.wantCall)
			}
			if tc.wantCall && !errors.Is(err, errRejected) {
				t.Errorf("got %v, want the inner verifier's error", err)
			}
			if !tc.wantCall && err != nil {
				t.Errorf("got %v, want nil", err)
			}
			if tc.sig == nil && asked != art {
				t.Errorf("allow was asked about %+v, want the artifact", asked)
			}
		})
	}
}
