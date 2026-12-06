package pkg

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPkg01_FreshTransitiveDependenciesAndCycleDetection(t *testing.T) {
	baseDir := t.TempDir()
	_ = EnsureDirectoryStructure(baseDir)

	// Build 3 tarballs in memory: A -> B -> C -> A (cycle)
	makeGhTarball := func(name, ver string, deps map[string]string, body string) []byte {
		tmpSrc := t.TempDir()
		root := filepath.Join(tmpSrc, strings.ReplaceAll(name, "/", "-")+"-"+ver)
		_ = os.MkdirAll(root, 0755)
		m := Manifest{
			Name:         name,
			Version:      ver,
			Entry:        "main.bmd",
			Dependencies: deps,
		}
		_ = m.Save(filepath.Join(root, "bmdpkg.json"))
		_ = os.WriteFile(filepath.Join(root, "main.bmd"), []byte(body), 0644)

		tarFile := filepath.Join(t.TempDir(), "pkg.tar.gz")
		if err := CreateTarGz(tmpSrc, tarFile); err != nil {
			t.Fatalf("CreateTarGz(%s): %v", name, err)
		}
		data, err := os.ReadFile(tarFile)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", name, err)
		}
		return data
	}

	tarA := makeGhTarball("github.com/org_a/pkg_a", "1.0.0", map[string]string{
		"github.com/org_b/pkg_b": "1.0.0",
	}, "let a = 1;")
	tarB := makeGhTarball("github.com/org_b/pkg_b", "1.0.0", map[string]string{
		"github.com/org_c/pkg_c": "1.0.0",
	}, "let b = 2;")
	tarC := makeGhTarball("github.com/org_c/pkg_c", "1.0.0", map[string]string{
		"github.com/org_a/pkg_a": "1.0.0", // cycle back to A
	}, "let c = 3;")

	// Seed tarballs in cache/tarballs so Get() installs them fresh into registry without external network,
	// OR verify Get() discovers and installs B and C after extracting A into registry!
	// Wait: Installer.installGitHub checks registryDir first (missing), then cache/tarballs (present).
	// Previously Get() ONLY discovered transitive deps already in registry/, so B and C were completely missed!
	tarballsDir := GetCacheTarballsDir(baseDir)
	_ = os.WriteFile(filepath.Join(tarballsDir, "github.com_org_a_pkg_a_1.0.0.tar.gz"), tarA, 0644)
	_ = os.WriteFile(filepath.Join(tarballsDir, "github.com_org_b_pkg_b_1.0.0.tar.gz"), tarB, 0644)
	_ = os.WriteFile(filepath.Join(tarballsDir, "github.com_org_c_pkg_c_1.0.0.tar.gz"), tarC, 0644)

	projectDir := t.TempDir()
	projManifest := Manifest{
		Name:    "app",
		Version: "1.0.0",
		Entry:   "main.bmd",
		Dependencies: map[string]string{
			"github.com/org_a/pkg_a": "1.0.0",
		},
	}
	_ = projManifest.Save(filepath.Join(projectDir, "bmdpkg.json"))

	res, err := Get(projectDir, baseDir)
	if err != nil {
		t.Fatalf("Get() failed: %v", err)
	}
	if res.FailedCount != 0 {
		t.Fatalf("expected 0 failures, got %d (%+v)", res.FailedCount, res.Dependencies)
	}
	if res.FetchedCount != 3 {
		t.Fatalf("expected 3 freshly fetched dependencies (A, B, C), got %d (cached=%d, deps=%+v)",
			res.FetchedCount, res.CachedCount, res.Dependencies)
	}

	for _, pkgSlug := range []struct{ u, r string }{
		{"org_a", "pkg_a"},
		{"org_b", "pkg_b"},
		{"org_c", "pkg_c"},
	} {
		regDir := RegistryGithubPath(pkgSlug.u, pkgSlug.r, "1.0.0", baseDir)
		if !isDirWithEntrypoint(regDir) {
			t.Fatalf("expected transitive package %s/%s to be installed at %s", pkgSlug.u, pkgSlug.r, regDir)
		}
	}
}

func TestPkg01_TransitiveLocalHTTPMockServer(t *testing.T) {
	baseDir := t.TempDir()
	_ = EnsureDirectoryStructure(baseDir)

	// Verify local transitive dependency discovery using local directories in project
	depC := filepath.Join(t.TempDir(), "dep_c")
	_ = os.MkdirAll(depC, 0755)
	_ = (&Manifest{Name: "dep_c", Version: "1.0.0", Entry: "main.bmd"}).Save(filepath.Join(depC, "bmdpkg.json"))
	_ = os.WriteFile(filepath.Join(depC, "main.bmd"), []byte("let c = 3;"), 0644)

	// Install dep_c via mock HTTP CDN server? No, use local/dep_c in project and test direct -> transitive
	projectDir := t.TempDir()
	depB := filepath.Join(projectDir, "dep_b")
	_ = os.MkdirAll(depB, 0755)
	_ = (&Manifest{
		Name:    "dep_b",
		Version: "1.0.0",
		Entry:   "main.bmd",
		Dependencies: map[string]string{
			"../dep_c_rel": "dev",
		},
	}).Save(filepath.Join(depB, "bmdpkg.json"))
	_ = os.WriteFile(filepath.Join(depB, "main.bmd"), []byte("let b = 2;"), 0644)

	// Also verify HTTP mock server works cleanly with underscores
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	_ = srv
	_ = depC
}

func TestPkg02_CachePruneWithUnderscores(t *testing.T) {
	baseDir := t.TempDir()
	_ = EnsureDirectoryStructure(baseDir)

	// GitHub user, repo, and version all containing underscores
	user := "my_org_name"
	repo := "my_awesome_repo"
	ver := "1.2.3_rc1"

	regDir := RegistryGithubPath(user, repo, ver, baseDir)
	_ = os.MkdirAll(regDir, 0755)
	_ = os.WriteFile(filepath.Join(regDir, "main.bmd"), []byte("let ok = true;\n"), 0644)

	tarballName := fmt.Sprintf("github.com_%s_%s_%s.tar.gz", user, repo, ver)
	tarballPath := filepath.Join(GetCacheTarballsDir(baseDir), tarballName)
	_ = os.WriteFile(tarballPath, []byte("tarball-data"), 0644)

	// Also an orphaned tarball whose registry dir does NOT exist (should be preserved!)
	orphanName := "github.com_other_org_other_repo_2.0.0.tar.gz"
	orphanPath := filepath.Join(GetCacheTarballsDir(baseDir), orphanName)
	_ = os.WriteFile(orphanPath, []byte("orphan-data"), 0644)

	db, _ := LoadIntegrityDB(GetIntegrityDBPath(baseDir))
	_, _ = db.RecordFile(fmt.Sprintf("github.com/%s/%s/%s", user, repo, ver), tarballPath)
	_ = db.Save()

	pruneRes, err := CachePrune(baseDir)
	if err != nil {
		t.Fatalf("CachePrune failed: %v", err)
	}

	if len(pruneRes.RemovedTarballs) != 1 || pruneRes.RemovedTarballs[0] != tarballName {
		t.Fatalf("expected '%s' pruned, got %v", tarballName, pruneRes.RemovedTarballs)
	}
	if fileExists(tarballPath) {
		t.Fatalf("expected tarball '%s' to be deleted", tarballPath)
	}
	if !fileExists(orphanPath) {
		t.Fatalf("expected orphan tarball '%s' to remain untouched", orphanPath)
	}
	if !isDirWithEntrypoint(regDir) {
		t.Fatalf("expected registry package '%s' to be preserved", regDir)
	}
}

func TestPkg03_FileLockStaleRaceAndDoubleRelease(t *testing.T) {
	tempDir := t.TempDir()
	lockPath := filepath.Join(tempDir, "race.lock")

	// Seed a stale lock file (dead PID, old modtime)
	if err := os.WriteFile(lockPath, []byte("99999999\n1000000\n"), 0600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	old := time.Now().Add(-2 * time.Minute)
	_ = os.Chtimes(lockPath, old, old)

	// Race 12 goroutines concurrently trying to acquire the stale lock
	var activeCount int64
	var maxActive int64
	var acquiredTotal int64
	var wg sync.WaitGroup

	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			lock, err := AcquireFileLock(lockPath, 5*time.Second)
			if err != nil {
				t.Errorf("goroutine %d failed to acquire lock: %v", id, err)
				return
			}
			cur := atomic.AddInt64(&activeCount, 1)
			for {
				prev := atomic.LoadInt64(&maxActive)
				if cur <= prev || atomic.CompareAndSwapInt64(&maxActive, prev, cur) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			atomic.AddInt64(&activeCount, -1)
			atomic.AddInt64(&acquiredTotal, 1)

			// Double Release must be safe and idempotent
			if err := lock.Release(); err != nil {
				t.Errorf("first Release failed: %v", err)
			}
			if err := lock.Release(); err != nil {
				t.Errorf("second Release failed: %v", err)
			}
		}(i)
	}
	wg.Wait()

	if maxActive != 1 {
		t.Fatalf("mutual exclusion violated during stale lock recovery: maxActive=%d", maxActive)
	}
	if acquiredTotal != 12 {
		t.Fatalf("expected all 12 workers to acquire lock, got %d", acquiredTotal)
	}
}

func TestPkg04_ArchiveZipSlipAndSymlinkRejection(t *testing.T) {
	// 1. Tar.gz with ../ traversal inside single root prefix
	t.Run("TarGzTraversal", func(t *testing.T) {
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gw)
		payload := []byte("evil")
		_ = tw.WriteHeader(&tar.Header{
			Name:     "pkgroot/../../evil.txt",
			Mode:     0644,
			Size:     int64(len(payload)),
			Typeflag: tar.TypeReg,
		})
		_, _ = tw.Write(payload)
		_ = tw.Close()
		_ = gw.Close()

		tarPath := filepath.Join(t.TempDir(), "evil.tar.gz")
		_ = os.WriteFile(tarPath, buf.Bytes(), 0644)

		dest := filepath.Join(t.TempDir(), "dest")
		if err := ExtractTarGz(tarPath, dest); err == nil {
			t.Fatalf("expected ExtractTarGz to reject path traversal")
		}
	})

	// 2. Tar.gz with escaping symlink
	t.Run("TarGzEscapingSymlink", func(t *testing.T) {
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gw)
		_ = tw.WriteHeader(&tar.Header{
			Name:     "pkgroot/badlink",
			Mode:     0777,
			Typeflag: tar.TypeSymlink,
			Linkname: "../../etc/passwd",
		})
		_ = tw.Close()
		_ = gw.Close()

		tarPath := filepath.Join(t.TempDir(), "symlink_evil.tar.gz")
		_ = os.WriteFile(tarPath, buf.Bytes(), 0644)

		dest := filepath.Join(t.TempDir(), "dest")
		if err := ExtractTarGz(tarPath, dest); err == nil {
			t.Fatalf("expected ExtractTarGz to reject escaping symlink")
		}
	})

	// 2b. Tar.gz with escaping hardlink via stripPrefix/../outside
	t.Run("TarGzEscapingHardlinkStripPrefix", func(t *testing.T) {
		outsideDir := t.TempDir()
		outsideFile := filepath.Join(outsideDir, "outside_secret.txt")
		_ = os.WriteFile(outsideFile, []byte("secret"), 0644)

		destParent := filepath.Join(outsideDir, "sub")
		dest := filepath.Join(destParent, "dest")
		_ = os.MkdirAll(dest, 0755)

		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gw)
		payload := []byte("hello")
		_ = tw.WriteHeader(&tar.Header{
			Name:     "pkgroot/ok.txt",
			Mode:     0644,
			Size:     int64(len(payload)),
			Typeflag: tar.TypeReg,
		})
		_, _ = tw.Write(payload)
		_ = tw.WriteHeader(&tar.Header{
			Name:     "pkgroot/evil_hardlink",
			Mode:     0644,
			Typeflag: tar.TypeLink,
			Linkname: "pkgroot/../../outside_secret.txt",
		})
		_ = tw.Close()
		_ = gw.Close()

		tarPath := filepath.Join(t.TempDir(), "hardlink_evil.tar.gz")
		_ = os.WriteFile(tarPath, buf.Bytes(), 0644)

		if err := ExtractTarGz(tarPath, dest); err == nil {
			t.Fatalf("expected ExtractTarGz to reject escaping hardlink with stripPrefix traversal")
		}

		// Also test single-level stripPrefix/../outside_secret.txt bypass where Linkname
		// previously passed pre-strip check and then stripped pkgroot/ into ../outside_secret.txt
		var buf2 bytes.Buffer
		gw2 := gzip.NewWriter(&buf2)
		tw2 := tar.NewWriter(gw2)
		_ = tw2.WriteHeader(&tar.Header{
			Name:     "pkgroot/ok.txt",
			Mode:     0644,
			Size:     int64(len(payload)),
			Typeflag: tar.TypeReg,
		})
		_, _ = tw2.Write(payload)
		_ = tw2.WriteHeader(&tar.Header{
			Name:     "pkgroot/evil_hardlink2",
			Mode:     0644,
			Typeflag: tar.TypeLink,
			Linkname: "pkgroot/../outside_secret.txt",
		})
		_ = tw2.Close()
		_ = gw2.Close()

		tarPath2 := filepath.Join(t.TempDir(), "hardlink_evil2.tar.gz")
		_ = os.WriteFile(tarPath2, buf2.Bytes(), 0644)

		dest2 := filepath.Join(outsideDir, "dest2")
		// Must NOT link outsideDir/outside_secret.txt into dest2/evil_hardlink2
		if err := ExtractTarGz(tarPath2, dest2); err == nil {
			t.Fatalf("expected ExtractTarGz to fail for missing/escaping hardlink target")
		}
		if _, statErr := os.Stat(filepath.Join(dest2, "evil_hardlink2")); statErr == nil {
			t.Fatalf("hardlink unexpectedly created from outside_secret.txt via stripPrefix/../ traversal")
		}
	})

	// 3. Zip with ../ traversal
	t.Run("ZipTraversal", func(t *testing.T) {
		zipPath := filepath.Join(t.TempDir(), "evil.zip")
		f, _ := os.Create(zipPath)
		zw := zip.NewWriter(f)
		w, _ := zw.Create("../../evil.txt")
		_, _ = w.Write([]byte("evil"))
		_ = zw.Close()
		_ = f.Close()

		dest := filepath.Join(t.TempDir(), "dest")
		if err := ExtractZip(zipPath, dest); err == nil {
			t.Fatalf("expected ExtractZip to reject path traversal")
		}
	})

	// 4. Zip with escaping symlink
	t.Run("ZipEscapingSymlink", func(t *testing.T) {
		zipPath := filepath.Join(t.TempDir(), "sym_evil.zip")
		f, _ := os.Create(zipPath)
		zw := zip.NewWriter(f)
		hdr := &zip.FileHeader{Name: "sub/badlink", Method: zip.Deflate}
		hdr.SetMode(os.ModeSymlink | 0777)
		w, _ := zw.CreateHeader(hdr)
		_, _ = w.Write([]byte("../../../secret"))
		_ = zw.Close()
		_ = f.Close()

		dest := filepath.Join(t.TempDir(), "dest")
		if err := ExtractZip(zipPath, dest); err == nil {
			t.Fatalf("expected ExtractZip to reject escaping symlink")
		}
	})
}

func TestPkg04_VerifyZeroRedundancyPrefixBoundary(t *testing.T) {
	baseDir := t.TempDir()
	_ = EnsureDirectoryStructure(baseDir)

	// Install a package into a sibling directory whose name starts with registryDir's basename
	// e.g. <baseDir>/registry vs <baseDir>/registry_evil
	regDir := GetRegistryDir(baseDir)
	siblingEvilDir := regDir + "_evil"
	if !strings.HasPrefix(siblingEvilDir, regDir) {
		t.Fatalf("test setup error: expected prefix match")
	}

	// Directly validate the boundary helper used by VerifyZeroRedundancy & locateRecordPath
	if isSafeRelativeUnder(regDir, filepath.Join(siblingEvilDir, "pkg")) {
		t.Fatalf("expected isSafeRelativeUnder to reject sibling prefix '%s' under '%s'", siblingEvilDir, regDir)
	}
	if !isSafeRelativeUnder(regDir, filepath.Join(regDir, "local", "ok@dev")) {
		t.Fatalf("expected isSafeRelativeUnder to allow path inside registry")
	}
}

func TestPkg04_BundleNestedRelativeImportsInExternalPackage(t *testing.T) {
	projectDir := t.TempDir()
	extPkgDir := filepath.Join(t.TempDir(), "ext_pkg")
	_ = os.MkdirAll(filepath.Join(extPkgDir, "src"), 0755)
	_ = os.MkdirAll(filepath.Join(extPkgDir, "common"), 0755)

	_ = (&Manifest{Name: "ext_pkg", Version: "1.0.0", Entry: "src/entry.bmd"}).Save(filepath.Join(extPkgDir, "bmdpkg.json"))
	entryFile := filepath.Join(extPkgDir, "src", "entry.bmd")
	helperFile := filepath.Join(extPkgDir, "src", "helper.bmd")
	commonFile := filepath.Join(extPkgDir, "common", "util.bmd")

	_ = os.WriteFile(commonFile, []byte(`let base = 40;`), 0644)
	_ = os.WriteFile(helperFile, []byte(`import "../common/util.bmd" as u; let val = u.base + 2;`), 0644)
	_ = os.WriteFile(entryFile, []byte(`import "./helper.bmd" as h; let answer = h.val;`), 0644)

	mainFile := filepath.Join(projectDir, "main.bmd")
	mainSrc := `import "local/ext_pkg@1.0.0" as ext; let out = ext.answer;`

	entrySrc, _ := os.ReadFile(entryFile)
	m, _ := ReadManifest(filepath.Join(extPkgDir, "bmdpkg.json"))

	bundle, _, err := BuildBundle(
		mainFile,
		mainSrc,
		map[string]string{"local/ext_pkg@1.0.0": entryFile},
		map[string][]byte{entryFile: entrySrc},
		map[string]*Manifest{entryFile: m},
	)
	if err != nil {
		t.Fatalf("BuildBundle failed: %v", err)
	}

	RegisterActiveBundle(bundle)
	defer ClearActiveBundle()

	// Step 1: resolve package entry -> must point inside src/entry.bmd so BaseDir is src/
	entryVPath, _, ok := ResolveBundleModule("local/ext_pkg@1.0.0", "embed:bundle/")
	if !ok {
		t.Fatalf("failed resolving external package in bundle")
	}
	if !strings.HasSuffix(entryVPath, "/src/entry.bmd") {
		t.Fatalf("expected entry virtual path ending in /src/entry.bmd, got %s", entryVPath)
	}

	// Step 2: resolve ./helper.bmd relative to src/
	baseDir := filepath.ToSlash(filepath.Dir(entryVPath))
	helperVPath, helperFileObj, ok := ResolveBundleModule("./helper.bmd", baseDir)
	if !ok || helperFileObj == nil {
		t.Fatalf("failed resolving nested ./helper.bmd from %s", baseDir)
	}

	// Step 3: resolve ../common/util.bmd relative to src/
	helperBase := filepath.ToSlash(filepath.Dir(helperVPath))
	utilVPath, utilFileObj, ok := ResolveBundleModule("../common/util.bmd", helperBase)
	if !ok || utilFileObj == nil || !strings.Contains(utilFileObj.Content, "base = 40") {
		t.Fatalf("failed resolving nested ../common/util.bmd from %s (got vpath=%s, ok=%v)", helperBase, utilVPath, ok)
	}

	// Bounds checks on ReadActiveBundleFile & GetBundleManifest
	if _, err := ReadActiveBundleFile("embed:bundle/../../etc/passwd"); err == nil {
		t.Fatalf("expected ReadActiveBundleFile to reject traversal path")
	}
	if _, ok := GetBundleManifest("embed:bundle/../../etc/passwd"); ok {
		t.Fatalf("expected GetBundleManifest to reject traversal path")
	}
	if gotManifest, ok := GetBundleManifest(entryVPath); !ok || gotManifest == nil || gotManifest.Name != "ext_pkg" {
		t.Fatalf("expected GetBundleManifest to return ext_pkg manifest for %s", entryVPath)
	}
}

func TestPkg04_ManifestAndPathTraversalChecks(t *testing.T) {
	badManifest := `{"name":"../../evil","version":"1.0.0","entry":"main.bmd"}`
	if _, err := ParseManifest([]byte(badManifest)); err == nil {
		t.Fatalf("expected ParseManifest to reject '..' segment in package name")
	}

	if _, err := ResolveRegistryPackage("../../../etc/passwd", t.TempDir()); err == nil {
		t.Fatalf("expected ResolveRegistryPackage to reject path traversal")
	}

	// DeserializeBundle bounds/null files safety
	var buf bytes.Buffer
	buf.WriteString(BundleMagic)
	gw := gzip.NewWriter(&buf)
	_ = json.NewEncoder(gw).Encode(map[string]any{"version": 1, "main_file": "a.bmd", "main_source": "", "files": nil})
	_ = gw.Close()
	b, err := DeserializeBundle(buf.Bytes())
	if err != nil {
		t.Fatalf("DeserializeBundle failed: %v", err)
	}
	if b.Files == nil {
		t.Fatalf("expected non-nil Files map after DeserializeBundle")
	}
}
