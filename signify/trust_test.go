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
	writeFile(t, filepath.Join(dir, "unscoped.pub"), string(fixture(t, "plakar-20260815.pub")))
	writeFile(t, filepath.Join(dir, "README"), "not a key")
	if err := os.Mkdir(filepath.Join(dir, "subdir.pub"), 0o755); err != nil {
		t.Fatal(err)
	}

	keys, err := LoadTrustDir(dir)
	if err != nil {
		t.Fatalf("LoadTrustDir: %v", err)
	}
	if len(keys) != 2 {
		t.Fatalf("got %d keys, want 2", len(keys))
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

	unscoped := byName["unscoped"]
	if unscoped == nil {
		t.Fatal("missing key 'unscoped'")
	}
	if len(unscoped.Scopes) != 0 || unscoped.Authorises(LocalScope) {
		t.Error("a key without a .scope sidecar must be authorised for nothing")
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
