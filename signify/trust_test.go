package signify

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gosignify "github.com/PlakarKorp/go-signify"
)

func TestTrustStoreAddAndKeysAreIsolated(t *testing.T) {
	k1 := &TrustedKey{Name: "one"}
	k2 := &TrustedKey{Name: "two"}

	initial := []*TrustedKey{k1}
	store := NewTrustStore(initial...)
	initial[0] = k2 // must not alter the store

	store.Add(k2)

	keys := store.Keys()
	if len(keys) != 2 || keys[0] != k1 || keys[1] != k2 {
		t.Fatalf("Keys = %v, want [one two]", keys)
	}

	keys[0] = nil
	if store.Keys()[0] != k1 {
		t.Error("mutating the slice returned by Keys altered the store")
	}
}

func TestLoadTrustDir(t *testing.T) {
	dir := t.TempDir()

	pub := string(fixture(t, "other.pub"))
	writeFile(t, filepath.Join(dir, "scoped.pub"), pub)
	writeFile(t, filepath.Join(dir, "scoped.scope"),
		"# registry\n\n  https://example.com/dist/  \nlocal\n")
	writeFile(t, filepath.Join(dir, "README"), "not a key")
	if err := os.Mkdir(filepath.Join(dir, "subdir.pub"), 0o755); err != nil {
		t.Fatal(err)
	}

	keys, err := LoadTrustDir(dir)
	if err != nil {
		t.Fatalf("LoadTrustDir: %v", err)
	}
	if len(keys) != 1 {
		t.Fatalf("got %d keys, want 1", len(keys))
	}

	byName := map[string]*TrustedKey{}
	for _, k := range keys {
		byName[k.Name] = k
		if k.Builtin {
			t.Errorf("%s: user keys must not be marked builtin", k.Name)
		}
	}

	scoped := byName["scoped"]
	if scoped == nil {
		t.Fatal("missing key 'scoped'")
	}
	if len(scoped.Scopes) != 2 {
		t.Fatalf("scoped has %d scopes, want 2", len(scoped.Scopes))
	}
	if !scoped.Authorises("https://example.com/dist/pkg/") || !scoped.Authorises(LocalScope) {
		t.Error("scoped key should authorise its registry and local")
	}
	if scoped.Authorises("https://other.example/") {
		t.Error("scoped key authorises an origin outside its scope")
	}
}

func TestLoadTrustDirMissingIsEmpty(t *testing.T) {
	keys, err := LoadTrustDir(filepath.Join(t.TempDir(), "nope"))
	if err != nil || keys != nil {
		t.Errorf("got %v, %v; want nil, nil", keys, err)
	}
}

func TestLoadTrustDirErrors(t *testing.T) {
	t.Run("not a directory", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "file")
		writeFile(t, f, "")
		if _, err := LoadTrustDir(f); err == nil {
			t.Error("expected an error reading a file as a directory")
		}
	})

	t.Run("bad public key", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "bad.pub"), "garbage")
		_, err := LoadTrustDir(dir)
		if !errors.Is(err, gosignify.ErrInvalidFormat) {
			t.Errorf("got %v, want ErrInvalidFormat", err)
		}
		if err != nil && !strings.Contains(err.Error(), "bad.pub") {
			t.Errorf("error should name the file: %v", err)
		}
	})

	t.Run("bad scope line", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "k.pub"), string(fixture(t, "other.pub")))
		writeFile(t, filepath.Join(dir, "k.scope"), "# c\nhttps://ok.example/\nftp://bad.example/\n")
		_, err := LoadTrustDir(dir)
		if !errors.Is(err, ErrInvalidScope) {
			t.Errorf("got %v, want ErrInvalidScope", err)
		}
		if err != nil && !strings.Contains(err.Error(), "k.scope:3") {
			t.Errorf("error should give file:line, got %v", err)
		}
	})

	t.Run("missing scope", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "k.pub"), string(fixture(t, "other.pub")))
		if _, err := LoadTrustDir(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("got %v, want ErrNotExist", err)
		}
	})

	t.Run("unreadable scope", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "k.pub"), string(fixture(t, "other.pub")))
		if err := os.Mkdir(filepath.Join(dir, "k.scope"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadTrustDir(dir); err == nil {
			t.Error("expected an error when the scope sidecar cannot be read")
		}
	})
}

// Key numbers are random, not unique: a signature must verify if any trusted
// key with its key number holds the right ed25519 key.
func TestTrustStoreVerifyTriesEveryKeyWithTheKeyNum(t *testing.T) {
	pk, _, raw := signedArtifact(t, "pkg.ptar", []byte("x"))

	sig, err := gosignify.ParseSignature(raw)
	if err != nil {
		t.Fatal(err)
	}

	impostor := func(name string) *TrustedKey {
		k, _, err := gosignify.GenerateKey(name)
		if err != nil {
			t.Fatal(err)
		}
		k.KeyNum = pk.KeyNum
		return &TrustedKey{Name: name, Key: k, Scopes: []*Scope{mustScope(t, testOrigin)}}
	}
	genuine := &TrustedKey{Name: "genuine", Key: pk, Scopes: []*Scope{mustScope(t, testOrigin)}}

	cases := []struct {
		name string
		keys []*TrustedKey
		want *TrustedKey
	}{
		{"impostor first", []*TrustedKey{impostor("a"), genuine}, genuine},
		{"impostor last", []*TrustedKey{genuine, impostor("a")}, genuine},
		{"only impostors", []*TrustedKey{impostor("a"), impostor("b")}, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NewTrustStore(tc.keys...).Verify(testOrigin, sig.Message, sig)

			if tc.want == nil {
				if !errors.Is(err, gosignify.ErrBadSignature) {
					t.Errorf("got %v, want ErrBadSignature", err)
				}
				return
			}

			if err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if got != tc.want {
				t.Errorf("verified by %q, want %q", got.Name, tc.want.Name)
			}
		})
	}
}

// A trust dir file is read whole, so a huge one must be refused rather than
// read into memory, even when its content would otherwise parse.
func TestLoadTrustDirRejectsLargeFiles(t *testing.T) {
	padding := strings.Repeat("#"+strings.Repeat("x", 63)+"\n", 1<<14)

	cases := []struct {
		name    string
		padded  string
		wantErr bool
	}{
		{"small files", "", false},
		{"large key", "k.pub", true},
		{"large scope", "k.scope", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{
				"k.pub":   string(fixture(t, "other.pub")),
				"k.scope": "https://example.com/dist/\n",
			}
			if tc.padded != "" {
				files[tc.padded] += padding
			}

			dir := t.TempDir()
			for name, data := range files {
				writeFile(t, filepath.Join(dir, name), data)
			}

			_, err := LoadTrustDir(dir)
			if (err != nil) != tc.wantErr {
				t.Errorf("LoadTrustDir: %v, want error %v", err, tc.wantErr)
			}
		})
	}
}

// A user key must not pass for a builtin one by taking its name.
func TestLoadTrustDirRejectsBuiltinNames(t *testing.T) {
	builtin := BuiltinKeys()
	if len(builtin) == 0 {
		t.Skip("no builtin keys compiled in")
	}

	cases := []struct {
		name    string
		wantErr bool
	}{
		{builtin[0].Name, true},
		{"mine", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, tc.name+".pub"), string(fixture(t, "other.pub")))
			writeFile(t, filepath.Join(dir, tc.name+".scope"), "https://example.com/dist/\n")

			_, err := LoadTrustDir(dir)
			if (err != nil) != tc.wantErr {
				t.Errorf("LoadTrustDir: %v, want error %v", err, tc.wantErr)
			}
		})
	}
}
