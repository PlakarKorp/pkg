/*
 * Copyright (c) 2025, 2026 Gilles Chehade <gilles@poolp.org>
 * Copyright (c) 2025, 2026 Eric Faurot <eric.faurot@plakar.io>
 * Copyright (c) 2025, 2026 Omar Polo <op@omarpolo.com>
 *
 * Permission to use, copy, modify, and distribute this software for any
 * purpose with or without fee is hereby granted, provided that the above
 * copyright notice and this permission notice appear in all copies.
 *
 * THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
 * WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
 * MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
 * ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
 * WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
 * ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
 * OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.
 */

package pkg

import (
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"strings"

	"github.com/PlakarKorp/integration-sdk"
	fsexporter "github.com/PlakarKorp/integrations/fs/exporter"
	_ "github.com/PlakarKorp/integrations/ptar/storage"
	"github.com/PlakarKorp/kloset/connectors/storage"
	"github.com/PlakarKorp/kloset/kcontext"
	"github.com/PlakarKorp/kloset/locate"
	"github.com/PlakarKorp/kloset/repository"
	"github.com/PlakarKorp/kloset/snapshot"
)

var (
	ErrManifestMismatch = errors.New("manifest does not match the package")
)

// A backend that stores integrations in a single, flat, directory.
type FlatBackend struct {
	kcontext *kcontext.KContext
	pkgdir   string
	cachedir string

	preloadhook func(*Manifest) error
	installhook func(*Manifest) error
	loadhook    func(*Manifest, *Package, string)
	unloadhook  func(*Manifest, *Package)
}

type FlatBackendOptions struct {
	PreLoadHook func(*Manifest) error

	// InstallHook runs once per package at install time, after the manifest
	// passed validation and before the package is enabled, giving the
	// consumer a chance to fulfill external prerequisites (e.g. pull the
	// the image for a container package). An error aborts the install.
	InstallHook func(*Manifest) error

	LoadHook   func(*Manifest, *Package, string)
	UnloadHook func(*Manifest, *Package)
}

func NewFlatBackend(kctx *kcontext.KContext, pkgdir, cachedir string, opts *FlatBackendOptions) (*FlatBackend, error) {
	if err := os.MkdirAll(pkgdir, 0755); err != nil {
		return nil, err
	}

	if err := os.MkdirAll(cachedir, 0755); err != nil {
		return nil, err
	}

	return &FlatBackend{
		kcontext:    kctx,
		pkgdir:      pkgdir,
		cachedir:    cachedir,
		preloadhook: opts.PreLoadHook,
		installhook: opts.InstallHook,
		loadhook:    opts.LoadHook,
		unloadhook:  opts.UnloadHook,
	}, nil
}

func (f *FlatBackend) List(name string) iter.Seq2[*Package, error] {
	return func(yield func(*Package, error) bool) {
		dir, err := os.Open(f.pkgdir)
		if err != nil {
			yield(nil, err)
			return
		}
		defer dir.Close()

		for {
			dirents, err := dir.ReadDir(16)
			if err != nil {
				if !errors.Is(err, io.EOF) {
					yield(nil, err)
				}
				return
			}

			for i := range dirents {
				// skip hidden files
				if strings.HasPrefix(dirents[i].Name(), ".") {
					continue
				}

				var pkg Package
				if err := pkg.parseName(dirents[i].Name()); err != nil {
					if strings.HasPrefix(dirents[i].Name(), "fetch-plugin-") {
						os.Remove(filepath.Join(f.pkgdir, dirents[i].Name()))
					}
					continue
				}

				if name != "" && pkg.Name != name {
					continue
				}

				if !yield(&pkg, nil) {
					return
				}
			}
		}
	}
}

// installFile atomically writes data to dst, in the plugin directory.
func (f *FlatBackend) installFile(dst string, data []byte) error {
	tmp, err := os.CreateTemp(f.pkgdir, ".sidecar*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}

	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}

	if err := os.Rename(tmp.Name(), dst); err != nil {
		os.Remove(tmp.Name())
		return err
	}

	return nil
}

func (f *FlatBackend) extract(destDir, ptar string) error {
	store, serializedConfig, err := storage.Open(f.kcontext, map[string]string{
		"location": "ptar://" + ptar,
	})
	if err != nil {
		return err
	}
	// Close the store before returning so the underlying handle on the
	// .ptar file is released. On Windows an open handle prevents the
	// caller from linking or renaming the file ("Access is denied").
	defer store.Close(f.kcontext)

	repo, err := repository.New(f.kcontext, nil, store, serializedConfig)
	if err != nil {
		return err
	}
	defer repo.Close()

	locopts := locate.NewDefaultLocateOptions()
	snapids, err := locate.LocateSnapshotIDs(repo, locopts)
	if err != nil {
		return fmt.Errorf("failed to list snapshots: %w", err)
	}
	if len(snapids) != 1 {
		return fmt.Errorf("too many snapshot in ptar plugin: %d",
			len(snapids))
	}

	snapid := snapids[0]
	snap, err := snapshot.Load(repo, snapid)
	if err != nil {
		return err
	}

	tmpdir, err := os.MkdirTemp(filepath.Dir(destDir), ".extract-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpdir)

	content := "fs://" + tmpdir + "/content"

	fsexp, err := fsexporter.NewFSExporter(f.kcontext, &integration.Options{
		MaxConcurrency: 1,
	}, "fs", map[string]string{
		"location": content,
	})
	if err != nil {
		return err
	}

	base := snap.Header.GetSource(0).Importer.Directory
	err = snap.Export(fsexp, base, &snapshot.ExportOptions{
		Strip: base,
	})
	if err != nil {
		return errors.Join(err, fsexp.Close(f.kcontext))
	}
	if err := fsexp.Close(f.kcontext); err != nil {
		return fmt.Errorf("failed to close the fs exporter: %w", err)
	}

	if err := os.Rename(tmpdir+"/content", destDir); err != nil {
		// another process extracted it first
		if fi, serr := os.Stat(destDir); serr == nil && fi.IsDir() {
			return nil
		}
		return fmt.Errorf("failed to rename: %w", err)
	}

	return nil
}

func (f *FlatBackend) loadmanifest(mpath string, pkg *Package) (*Manifest, error) {
	m, err := NewManifestFromFile(mpath)
	if err != nil {
		return nil, err
	}

	if m.Name != pkg.Name {
		return nil, fmt.Errorf("%w: manifest %q, package %q", ErrManifestMismatch, m.Name, pkg.Name)
	}

	container := pkg.OperatingSystem == OSContainer
	for i, conn := range m.Connectors {
		if (conn.ImageID != "") != container {
			return nil, fmt.Errorf("%w: connector #%d does not fit OS %q",
				ErrManifestMismatch, i, pkg.OperatingSystem)
		}
	}

	return m, nil
}

func (f *FlatBackend) Load(pkg *Package, rd io.Reader, sig []byte) error {
	// A package is recorded as coming from a registry after it is
	// loaded, so any origin left for this filename is stale.
	if err := os.Remove(f.originpath(pkg)); err != nil && !os.IsNotExist(err) {
		return err
	}

	fp, err := os.CreateTemp(f.pkgdir, "."+pkg.Name+"-*")
	if err != nil {
		return err
	}

	_, err = io.Copy(fp, rd)
	fp.Close()
	if err != nil {
		os.Remove(fp.Name())
		return err
	}

	// extract and validate its manifest before enabling it.

	extracted := filepath.Join(f.cachedir, strings.TrimSuffix(pkg.Filename(), ".ptar"))
	if err := f.extract(extracted, fp.Name()); err != nil {
		f.unload(fp.Name(), extracted)
		return err
	}

	m, err := f.loadmanifest(filepath.Join(extracted, "manifest.yaml"), pkg)
	if err != nil {
		f.unload(fp.Name(), extracted)
		return err
	}

	if f.preloadhook != nil {
		if err := f.preloadhook(m); err != nil {
			f.unload(fp.Name(), extracted)
			return err
		}
	}

	if sig != nil {
		if err := f.installFile(f.sigpath(pkg), sig); err != nil {
			f.unload(fp.Name(), extracted)
			return err
		}
	}

	if f.installhook != nil {
		if err := f.installhook(m); err != nil {
			f.unload(fp.Name(), extracted)
			return err
		}
	}

	// Rename rather than hard-link the temp file into place: the temp
	// file already lives in f.pkgdir, so this is atomic, and os.Rename is
	// far more portable than os.Link, which fails on Windows on
	// filesystems or setups that don't support hard links.
	//
	// We might leak the signature on disk if this fails, but
	// since multiple instance of the pkg manager could be racing
	// against each other's to install the same package, leaking a
	// (small) signature file in a unlikely case it's safer than
	// removing it.
	pkgdir := filepath.Join(f.pkgdir, pkg.Filename())
	if err := os.Rename(fp.Name(), pkgdir); err != nil {
		f.unload(fp.Name(), extracted)
		return err
	}

	if f.loadhook != nil {
		f.loadhook(m, pkg, extracted)
	}

	return nil
}

func (f *FlatBackend) sigpath(pkg *Package) string {
	return filepath.Join(f.pkgdir, pkg.Filename()+SignatureSuffix)
}

func (f *FlatBackend) Signature(pkg *Package) ([]byte, error) {
	sig, err := os.ReadFile(f.sigpath(pkg))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	return sig, nil
}

func (f *FlatBackend) reload(pkg *Package) error {
	// extract if needed
	ptar := filepath.Join(f.pkgdir, pkg.Filename())
	extracted := filepath.Join(f.cachedir, strings.TrimSuffix(pkg.Filename(), ".ptar"))
	if _, err := os.Stat(extracted); err != nil {
		if err := f.extract(extracted, ptar); err != nil {
			f.unload(ptar, extracted)
			return err
		}
	}

	m, err := f.loadmanifest(filepath.Join(extracted, "manifest.yaml"), pkg)
	if err != nil {
		f.unload(ptar, extracted)
		return err
	}

	if f.loadhook != nil {
		f.loadhook(m, pkg, extracted)
	}

	return nil
}

// Manifest returns the manifest of an already-installed package and the
// directory it was extracted to. It is read-only: unlike reload, it never
// extracts the package's ptar archive, and returns an error if the package
// isn't extracted or its manifest can't be loaded.
func (f *FlatBackend) Manifest(pkg *Package) (*Manifest, string, error) {
	extracted := filepath.Join(f.cachedir, strings.TrimSuffix(pkg.Filename(), ".ptar"))

	m, err := f.loadmanifest(filepath.Join(extracted, "manifest.yaml"), pkg)
	if err != nil {
		return nil, "", err
	}

	return m, extracted, nil
}

var _ ManifestReader = (*FlatBackend)(nil)

// originSuffix names the sidecar recording the registry a package was
// fetched from.
const originSuffix = ".origin"

func (f *FlatBackend) originpath(pkg *Package) string {
	return filepath.Join(f.pkgdir, pkg.Filename()+originSuffix)
}

// SetOrigin records the registry pkg was fetched from.
func (f *FlatBackend) SetOrigin(pkg *Package, origin string) error {
	return f.installFile(f.originpath(pkg), []byte(origin+"\n"))
}

// Origin returns the registry pkg was fetched from, or "" if none was
// recorded.
func (f *FlatBackend) Origin(pkg *Package) (string, error) {
	b, err := os.ReadFile(f.originpath(pkg))
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

var _ OriginStore = (*FlatBackend)(nil)

func (f *FlatBackend) LoadAll() error {
	for pkg, err := range f.List("") {
		if err != nil {
			return err
		}
		if err := f.reload(pkg); err != nil {
			return err
		}
	}
	return nil
}

func (f *FlatBackend) unload(pkgfile, extracted string) error {
	err := os.Remove(pkgfile)

	// Removed too, so a later install of the same version cannot inherit
	// the previous one's signature.
	if rmerr := os.Remove(pkgfile + SignatureSuffix); rmerr != nil && !os.IsNotExist(rmerr) {
		err = errors.Join(err, rmerr)
	}

	if rmerr := os.Remove(pkgfile + originSuffix); rmerr != nil && !os.IsNotExist(rmerr) {
		err = errors.Join(err, rmerr)
	}

	if extracted != "" {
		if rmerr := os.RemoveAll(extracted); rmerr != nil {
			err = errors.Join(err, rmerr)
		}
	}
	return err
}

func (f *FlatBackend) Unload(pkg *Package) error {
	var (
		pkgfile   = filepath.Join(f.pkgdir, pkg.Filename())
		extf      = strings.TrimSuffix(pkg.Filename(), ".ptar")
		extracted = filepath.Join(f.cachedir, extf)
	)

	if f.unloadhook != nil {
		manifest, err := NewManifestFromFile(filepath.Join(extracted, "manifest.yaml"))
		if err != nil {
			return err
		}
		f.unloadhook(manifest, pkg)
	}

	return f.unload(pkgfile, extracted)
}
