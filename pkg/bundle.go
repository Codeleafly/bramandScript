package pkg

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// BundleMagic is the magic header identifying BramandScript standalone embedded bundles.
	BundleMagic = "BMD_BUNDLE_V2\n"
)

// BundleFile represents a single embedded file within the standalone executable bundle.
type BundleFile struct {
	VirtualPath string    `json:"virtual_path"`
	Content     string    `json:"content"`
	Manifest    *Manifest `json:"manifest,omitempty"`
	PackageName string    `json:"package_name,omitempty"`
}

// Bundle represents a self-contained execution package containing the main program
// and all resolved dependency modules.
type Bundle struct {
	Version    int                   `json:"version"`
	MainFile   string                `json:"main_file"`
	MainSource string                `json:"main_source"`
	Files      map[string]BundleFile `json:"files"`
}

var (
	activeBundle   *Bundle
	activeBundleMu sync.RWMutex
)

// RegisterActiveBundle sets the active embedded bundle for the current process.
func RegisterActiveBundle(b *Bundle) {
	activeBundleMu.Lock()
	defer activeBundleMu.Unlock()
	activeBundle = b
}

// GetActiveBundle retrieves the current active embedded bundle, if any.
func GetActiveBundle() *Bundle {
	activeBundleMu.RLock()
	defer activeBundleMu.RUnlock()
	return activeBundle
}

// ClearActiveBundle clears any active embedded bundle.
func ClearActiveBundle() {
	activeBundleMu.Lock()
	defer activeBundleMu.Unlock()
	activeBundle = nil
}

// HasActiveBundle returns true if an active standalone bundle is loaded in memory.
func HasActiveBundle() bool {
	activeBundleMu.RLock()
	defer activeBundleMu.RUnlock()
	return activeBundle != nil
}

// SerializeBundle serializes a Bundle into compressed bytes with the BundleMagic header.
func SerializeBundle(b *Bundle) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(BundleMagic)

	gw := gzip.NewWriter(&buf)
	enc := json.NewEncoder(gw)
	if err := enc.Encode(b); err != nil {
		_ = gw.Close()
		return nil, fmt.Errorf("failed to encode bundle: %w", err)
	}
	if err := gw.Close(); err != nil {
		return nil, fmt.Errorf("failed to finalize bundle compression: %w", err)
	}
	return buf.Bytes(), nil
}

// DeserializeBundle deserializes bundle bytes into a Bundle struct.
func DeserializeBundle(data []byte) (*Bundle, error) {
	if !bytes.HasPrefix(data, []byte(BundleMagic)) {
		return nil, fmt.Errorf("invalid bundle header: missing BMD_BUNDLE_V2 magic")
	}

	payload := data[len(BundleMagic):]
	gr, err := gzip.NewReader(bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("failed to decompress bundle: %w", err)
	}
	defer gr.Close()

	var b Bundle
	if err := json.NewDecoder(io.LimitReader(gr, MaxArchiveTotalSize)).Decode(&b); err != nil {
		return nil, fmt.Errorf("failed to decode bundle JSON: %w", err)
	}
	if b.Files == nil {
		b.Files = make(map[string]BundleFile)
	}
	return &b, nil
}

// IsBundleData checks if the provided byte slice begins with the BundleMagic header.
func IsBundleData(data []byte) bool {
	return bytes.HasPrefix(data, []byte(BundleMagic))
}

func normalizeBundleKey(rawPath string) (string, bool) {
	p := strings.ReplaceAll(rawPath, "\\", "/")
	switch {
	case strings.HasPrefix(p, "embed:/bundle/"):
		p = strings.TrimPrefix(p, "embed:/bundle/")
	case strings.HasPrefix(p, "embed:bundle/"):
		p = strings.TrimPrefix(p, "embed:bundle/")
	case p == "embed:bundle" || p == "embed:/bundle":
		return "", false
	}
	if strings.ContainsRune(p, 0) {
		return "", false
	}
	cleaned := path.Clean(p)
	cleaned = strings.TrimPrefix(cleaned, "./")
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	return cleaned, true
}

func resolveBundleReturn(matchedKey string, f BundleFile) (string, *BundleFile, bool) {
	if f.VirtualPath != "" && f.VirtualPath != matchedKey {
		if targetFile, ok := activeBundle.Files[f.VirtualPath]; ok {
			return "embed:bundle/" + f.VirtualPath, &targetFile, true
		}
	}
	return "embed:bundle/" + matchedKey, &f, true
}

// ResolveBundleModule searches the active bundle for an import path.
// It prioritizes relative resolution against currentBaseDir before direct/global matches
// to prevent relative imports like "./helper" in different subdirectories from colliding.
func ResolveBundleModule(importPath string, currentBaseDir string) (string, *BundleFile, bool) {
	activeBundleMu.RLock()
	defer activeBundleMu.RUnlock()

	if activeBundle == nil || len(activeBundle.Files) == 0 {
		return "", nil, false
	}

	normImport := path.Clean(strings.ReplaceAll(importPath, "\\", "/"))
	isExplicitRel := strings.HasPrefix(importPath, "./") || strings.HasPrefix(importPath, "../")
	normBase := strings.ReplaceAll(currentBaseDir, "\\", "/")

	// 1. Relative resolution first when currentBaseDir is inside embed:bundle
	isBundleBase := strings.HasPrefix(normBase, "embed:bundle") || strings.HasPrefix(normBase, "embed:/bundle")
	if isBundleBase {
		base := normBase
		base = strings.TrimPrefix(base, "embed:/bundle/")
		base = strings.TrimPrefix(base, "embed:bundle/")
		base = strings.TrimPrefix(base, "embed:/bundle")
		base = strings.TrimPrefix(base, "embed:bundle")
		base = strings.TrimPrefix(base, "/")

		rel := path.Clean(path.Join(base, normImport))
		rel = strings.TrimPrefix(rel, "./")

		if isExplicitRel && (rel == ".." || strings.HasPrefix(rel, "../")) {
			// Only allow explicit ../ that was directly bundled at root
			extCandidates := []string{
				rel,
				rel + ".bmd",
				path.Join(rel, "main.bmd"),
				path.Join(rel, "index.bmd"),
			}
			for _, cand := range extCandidates {
				if f, ok := activeBundle.Files[cand]; ok {
					return resolveBundleReturn(cand, f)
				}
			}
			return "", nil, false
		}

		candidates := []string{
			rel,
			"./" + rel,
			rel + ".bmd",
			"./" + rel + ".bmd",
			path.Join(rel, "main.bmd"),
			path.Join(rel, "index.bmd"),
		}
		for _, cand := range candidates {
			if f, ok := activeBundle.Files[cand]; ok {
				return resolveBundleReturn(cand, f)
			}
		}

		// Relative imports from within an embedded bundle directory must not
		// fall back to unrelated global files of the same basename.
		if isExplicitRel {
			return "", nil, false
		}
	}

	// 2. Direct match on import key
	if f, ok := activeBundle.Files[importPath]; ok {
		return resolveBundleReturn(importPath, f)
	}
	if f, ok := activeBundle.Files[normImport]; ok {
		return resolveBundleReturn(normImport, f)
	}

	// 3. Fallback: match by package/module suffix for non-relative imports
	if !isExplicitRel {
		for k, f := range activeBundle.Files {
			cleanK := path.Clean(strings.ReplaceAll(k, "\\", "/"))
			if cleanK == normImport ||
				cleanK == normImport+".bmd" ||
				strings.HasSuffix(cleanK, "/"+normImport) ||
				strings.HasSuffix(cleanK, "/"+normImport+".bmd") ||
				strings.HasSuffix(cleanK, "/"+normImport+"/main.bmd") ||
				strings.HasSuffix(cleanK, "/"+normImport+"/index.bmd") {
				return resolveBundleReturn(k, f)
			}
		}
	}

	return "", nil, false
}

// ReadActiveBundleFile returns the source code bytes for an embed:bundle/ file path.
func ReadActiveBundleFile(filePath string) ([]byte, error) {
	activeBundleMu.RLock()
	defer activeBundleMu.RUnlock()

	if activeBundle == nil {
		return nil, fmt.Errorf("no active bundle loaded")
	}

	key, ok := normalizeBundleKey(filePath)
	if !ok {
		return nil, fmt.Errorf("invalid bundled file path: %s", filePath)
	}

	if f, found := activeBundle.Files[key]; found {
		return []byte(f.Content), nil
	}
	if f, found := activeBundle.Files["./"+key]; found {
		return []byte(f.Content), nil
	}

	for k, f := range activeBundle.Files {
		if normK, okK := normalizeBundleKey(k); okK && normK == key {
			return []byte(f.Content), nil
		}
	}

	return nil, fmt.Errorf("bundled file not found: %s", filePath)
}

// GetBundleManifest returns the manifest associated with an embedded bundle file, if any.
func GetBundleManifest(filePath string) (*Manifest, bool) {
	activeBundleMu.RLock()
	defer activeBundleMu.RUnlock()

	if activeBundle == nil {
		return nil, false
	}

	key, ok := normalizeBundleKey(filePath)
	if !ok {
		return nil, false
	}

	if f, found := activeBundle.Files[key]; found && f.Manifest != nil {
		return f.Manifest, true
	}
	if f, found := activeBundle.Files["./"+key]; found && f.Manifest != nil {
		return f.Manifest, true
	}

	for k, f := range activeBundle.Files {
		if normK, okK := normalizeBundleKey(k); okK && normK == key && f.Manifest != nil {
			return f.Manifest, true
		}
	}

	return nil, false
}

// FindPackageManifest searches upwards from a file path on disk to find the nearest bmdpkg.json manifest.
func FindPackageManifest(filePath string) (*Manifest, string) {
	normPath := strings.ReplaceAll(filePath, "\\", "/")
	if strings.HasPrefix(normPath, "embed:bundle/") || strings.HasPrefix(normPath, "embed:/bundle/") {
		if m, ok := GetBundleManifest(filePath); ok {
			return m, ""
		}
		return nil, ""
	}
	if strings.HasPrefix(normPath, "embed:stdlib/") || strings.HasPrefix(normPath, "embed:/stdlib/") {
		return nil, ""
	}

	dir := filepath.Dir(filePath)
	for i := 0; i < 6; i++ {
		manifestPath := filepath.Join(dir, "bmdpkg.json")
		if fi, err := os.Stat(manifestPath); err == nil && !fi.IsDir() {
			if m, err := ReadManifest(manifestPath); err == nil {
				return m, dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir || parent == "" {
			break
		}
		dir = parent
	}
	return nil, ""
}

// BuildBundle constructs a self-contained execution Bundle containing the main program
// and all analyzed dependency modules (relative imports, packages from registry, etc.).
func BuildBundle(
	mainFile string,
	mainSource string,
	importedPaths map[string]string,
	importedSources map[string][]byte,
	importedManifests map[string]*Manifest,
) (*Bundle, []byte, error) {
	bundle := &Bundle{
		Version:    1,
		MainFile:   filepath.Base(mainFile),
		MainSource: mainSource,
		Files:      make(map[string]BundleFile),
	}

	mainDir := filepath.Dir(mainFile)
	if absMain, err := filepath.Abs(mainFile); err == nil {
		mainDir = filepath.Dir(absMain)
	}

	allEntries := make([]struct {
		importPath   string
		resolvedPath string
	}, 0, len(importedPaths)+len(importedSources))
	coveredResolved := make(map[string]bool)
	for importPath, resolvedPath := range importedPaths {
		allEntries = append(allEntries, struct {
			importPath   string
			resolvedPath string
		}{importPath, resolvedPath})
		coveredResolved[resolvedPath] = true
	}
	for resolvedPath := range importedSources {
		if !coveredResolved[resolvedPath] {
			allEntries = append(allEntries, struct {
				importPath   string
				resolvedPath string
			}{resolvedPath, resolvedPath})
		}
	}

	for _, entry := range allEntries {
		importPath := entry.importPath
		resolvedPath := entry.resolvedPath

		// Skip stdlib imports bundled via embed.FS
		if strings.HasPrefix(resolvedPath, "embed:stdlib/") {
			continue
		}

		var src string
		if data, ok := importedSources[resolvedPath]; ok && len(data) > 0 {
			src = string(data)
		} else {
			data, err := os.ReadFile(resolvedPath)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to read dependency module '%s' (%s): %w", importPath, resolvedPath, err)
			}
			src = string(data)
		}

		manifest := importedManifests[resolvedPath]
		pkgDir := ""
		if manifest == nil {
			manifest, pkgDir = FindPackageManifest(resolvedPath)
		} else {
			_, pkgDir = FindPackageManifest(resolvedPath)
		}

		pkgName := ""
		if manifest != nil {
			pkgName = manifest.Name
		}

		bf := BundleFile{
			VirtualPath: importPath,
			Content:     src,
			Manifest:    manifest,
			PackageName: pkgName,
		}

		normImport := filepath.ToSlash(filepath.Clean(importPath))
		isRelSpec := strings.HasPrefix(importPath, "./") || strings.HasPrefix(importPath, "../")

		// If resolved path is inside an external package directory (pkgDir != "" and pkgDir != mainDir),
		// preserve the entry's relative path inside the package so nested relative imports resolve accurately.
		entryVirtual := ""
		if pkgDir != "" && filepath.Clean(pkgDir) != filepath.Clean(mainDir) && !isRelSpec && importPath != resolvedPath {
			if relEntry, relErr := filepath.Rel(pkgDir, resolvedPath); relErr == nil && !strings.HasPrefix(relEntry, "..") {
				entryVirtual = filepath.ToSlash(path.Join(normImport, filepath.ToSlash(relEntry)))
				bf.VirtualPath = entryVirtual
			}
		}

		// Register clean relative path from mainDir so nested "./helper.bmd" in distinct subdirs stay isolated
		registeredRel := false
		if rel, err := filepath.Rel(mainDir, resolvedPath); err == nil && !strings.HasPrefix(rel, "..") {
			relSlash := filepath.ToSlash(rel)
			relBF := bf
			relBF.VirtualPath = relSlash
			bundle.Files[relSlash] = relBF
			bundle.Files["./"+relSlash] = relBF
			registeredRel = true
		}

		// Register non-relative package keys directly; only register explicit relative keys if outside mainDir
		if (!isRelSpec && importPath != resolvedPath) || !registeredRel {
			if _, exists := bundle.Files[importPath]; !exists {
				bundle.Files[importPath] = bf
			}
			if _, exists := bundle.Files[normImport]; !exists {
				bundle.Files[normImport] = bf
			}
			if entryVirtual != "" {
				if _, exists := bundle.Files[entryVirtual]; !exists {
					bundle.Files[entryVirtual] = bf
				}
			}
		}

		// If resolved path is inside an external package directory, walk and include all .bmd sibling files
		if pkgDir != "" && filepath.Clean(pkgDir) != filepath.Clean(mainDir) {
			_ = filepath.Walk(pkgDir, func(p string, info os.FileInfo, err error) error {
				if err != nil || info.IsDir() {
					return nil
				}
				if strings.HasSuffix(p, ".bmd") {
					relToPkg, err := filepath.Rel(pkgDir, p)
					if err == nil {
						relSlash := filepath.ToSlash(relToPkg)
						content, err := os.ReadFile(p)
						if err == nil {
							scopedKey := filepath.ToSlash(path.Join(normImport, relSlash))
							if _, exists := bundle.Files[scopedKey]; !exists {
								bundle.Files[scopedKey] = BundleFile{
									VirtualPath: scopedKey,
									Content:     string(content),
									Manifest:    manifest,
									PackageName: pkgName,
								}
							}
							if pkgName != "" && pkgName != normImport {
								pkgScopedKey := filepath.ToSlash(path.Join(pkgName, relSlash))
								if _, exists := bundle.Files[pkgScopedKey]; !exists {
									bundle.Files[pkgScopedKey] = BundleFile{
										VirtualPath: scopedKey,
										Content:     string(content),
										Manifest:    manifest,
										PackageName: pkgName,
									}
								}
							}
						}
					}
				}
				return nil
			})
		}
	}

	bundleBytes, err := SerializeBundle(bundle)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to serialize standalone bundle: %w", err)
	}

	return bundle, bundleBytes, nil
}
