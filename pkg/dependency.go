package pkg

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DependencyItem describes the resolution and installation state of a dependency.
type DependencyItem struct {
	Name            string   `json:"name"`
	Version         string   `json:"version"`
	ResolvedVersion string   `json:"resolved_version,omitempty"`
	Status          string   `json:"status"` // "CACHED", "FETCHED", "ERROR"
	RegistryDir     string   `json:"registry_dir,omitempty"`
	SecurityNotice  string   `json:"security_notice,omitempty"`
	Error           error    `json:"error,omitempty"`
	DiamondResolved bool     `json:"diamond_resolved,omitempty"`
	RequestedFrom   []string `json:"requested_from,omitempty"`
}

// GetResult details the overall outcome of `bmd get`.
type GetResult struct {
	ManifestPath       string              `json:"manifest_path"`
	Dependencies       []DependencyItem    `json:"dependencies"`
	DiamondResolutions []DiamondResolution `json:"diamond_resolutions,omitempty"`
	CachedCount        int                 `json:"cached_count"`
	FetchedCount       int                 `json:"fetched_count"`
	FailedCount        int                 `json:"failed_count"`
}

type depRequestInfo struct {
	name          string
	version       string
	requestedFrom string
	fromDir       string
}

func validateDepNameAndVer(depName, depVer string) error {
	if strings.TrimSpace(depName) == "" {
		return fmt.Errorf("dependency name cannot be empty")
	}
	if strings.ContainsRune(depName, 0) || strings.ContainsRune(depVer, 0) {
		return fmt.Errorf("invalid NUL byte in dependency specification")
	}
	isRel := strings.HasPrefix(depName, "./") || strings.HasPrefix(depName, "../")
	if !isRel {
		if strings.HasPrefix(depName, "/") || strings.HasPrefix(depName, "\\") || strings.Contains(depName, "\\") {
			return fmt.Errorf("invalid dependency name '%s': unexpected path separator", depName)
		}
		if strings.Contains("/"+filepath.ToSlash(depName)+"/", "/../") {
			return fmt.Errorf("invalid dependency name '%s': path traversal not allowed", depName)
		}
	}
	if strings.Contains(depVer, "..") || strings.Contains(depVer, "/") || strings.Contains(depVer, "\\") {
		return fmt.Errorf("invalid dependency version '%s' for '%s'", depVer, depName)
	}
	return nil
}

// Get inspects the bmdpkg.json file in projectDir, verifies if each dependency
// (including transitive dependencies and diamond dependencies) is already present
// in the centralized registry, and only downloads missing dependencies.
func Get(projectDir string, baseDir ...string) (*GetResult, error) {
	base := resolveBaseDir(baseDir)
	if err := EnsureDirectoryStructure(base); err != nil {
		return nil, err
	}

	manifestPath := filepath.Join(projectDir, "bmdpkg.json")
	if !fileExists(manifestPath) {
		// Fallback check for package.json
		legacyPkg := filepath.Join(projectDir, "package.json")
		if !fileExists(legacyPkg) {
			return nil, fmt.Errorf("no 'bmdpkg.json' manifest found in '%s'", projectDir)
		}
		manifestPath = legacyPkg
	}

	manifest, err := ReadManifest(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read '%s': %w", manifestPath, err)
	}

	res := &GetResult{
		ManifestPath: manifestPath,
	}

	if len(manifest.Dependencies) == 0 {
		return res, nil
	}

	inst := NewInstaller(base)
	if os.Getenv("BMD_OFFLINE") == "1" || os.Getenv("BMD_OFFLINE") == "true" {
		inst.Offline = true
	}

	// 1. Iteratively discover, resolve, and install all direct & transitive dependencies
	allRequests := make(map[string][]depRequestInfo)
	seenReq := make(map[string]bool)
	installedMap := make(map[string]DependencyItem)
	inspectedDirs := make(map[string]bool)
	visitedEdges := make(map[string]bool)
	diamondResMap := make(map[string]DiamondResolution)
	finalTargets := make(map[string]struct {
		versions        []string
		callers         []string
		diamondResolved bool
	})

	pendingQueue := make([]depRequestInfo, 0, len(manifest.Dependencies))
	directNames := make([]string, 0, len(manifest.Dependencies))
	for depName := range manifest.Dependencies {
		directNames = append(directNames, depName)
	}
	sort.Strings(directNames)
	for _, depName := range directNames {
		pendingQueue = append(pendingQueue, depRequestInfo{
			name:          depName,
			version:       manifest.Dependencies[depName],
			requestedFrom: "root",
			fromDir:       projectDir,
		})
	}

	enqueueTransitive := func(parentName, parentVer, regDir string) {
		if regDir == "" || inspectedDirs[regDir] {
			return
		}
		inspectedDirs[regDir] = true
		subManifestPath := filepath.Join(regDir, "bmdpkg.json")
		subM, err := ReadManifest(subManifestPath)
		if err != nil || len(subM.Dependencies) == 0 {
			return
		}
		subNames := make([]string, 0, len(subM.Dependencies))
		for subName := range subM.Dependencies {
			subNames = append(subNames, subName)
		}
		sort.Strings(subNames)
		for _, subName := range subNames {
			subVer := subM.Dependencies[subName]
			// Break direct self-cycles
			if subName == parentName {
				continue
			}
			edgeKey := parentName + "@" + parentVer + "->" + subName + "@" + subVer
			if visitedEdges[edgeKey] {
				continue
			}
			visitedEdges[edgeKey] = true
			pendingQueue = append(pendingQueue, depRequestInfo{
				name:          subName,
				version:       subVer,
				requestedFrom: parentName,
				fromDir:       regDir,
			})
		}
	}

	for len(pendingQueue) > 0 {
		// Drain current wave of pending dependency requests (and pre-inspect cached packages)
		for len(pendingQueue) > 0 {
			current := pendingQueue[0]
			pendingQueue = pendingQueue[1:]

			reqKey := current.name + "\x00" + current.version + "\x00" + current.requestedFrom
			if !seenReq[reqKey] {
				seenReq[reqKey] = true
				allRequests[current.name] = append(allRequests[current.name], current)
			}

			if regDir, ok := locateDependencyRegistryDir(current.name, current.version, current.fromDir, base); ok && regDir != "" {
				enqueueTransitive(current.name, current.version, regDir)
			}
		}

		// Resolve and install all known packages for this wave
		pkgNames := make([]string, 0, len(allRequests))
		for k := range allRequests {
			pkgNames = append(pkgNames, k)
		}
		sort.Strings(pkgNames)

		for _, pkgName := range pkgNames {
			requests := allRequests[pkgName]
			var versionsRequested []string
			var callers []string
			verFromDir := make(map[string]string)
			for _, r := range requests {
				versionsRequested = append(versionsRequested, r.version)
				callers = append(callers, r.requestedFrom)
				if _, exists := verFromDir[r.version]; !exists {
					verFromDir[r.version] = r.fromDir
				}
			}
			versionsRequested = uniqueStrings(versionsRequested)
			callers = uniqueStrings(callers)

			var targetVers []string
			diamondResolved := false

			if len(versionsRequested) > 1 {
				diamond, err := ResolveDiamondConflict(pkgName, versionsRequested)
				if err == nil {
					diamondResMap[pkgName] = *diamond
					diamondResolved = true
					if diamond.IsCompatible {
						targetVers = []string{diamond.ResolvedVersion}
					} else {
						targetVers = diamond.SideBySide
					}
				} else {
					targetVers = versionsRequested
				}
			} else {
				delete(diamondResMap, pkgName)
				targetVers = []string{versionsRequested[0]}
			}

			finalTargets[pkgName] = struct {
				versions        []string
				callers         []string
				diamondResolved bool
			}{
				versions:        targetVers,
				callers:         callers,
				diamondResolved: diamondResolved,
			}

			for _, ver := range targetVers {
				installKey := pkgName + "\x00" + ver
				item, alreadyProcessed := installedMap[installKey]
				if !alreadyProcessed {
					reqDir := verFromDir[ver]
					if reqDir == "" {
						reqDir = requests[0].fromDir
					}
					item = inst.installOrCheckDependency(pkgName, ver, reqDir, base)
				}
				item.RequestedFrom = callers
				item.DiamondResolved = diamondResolved
				if diamondResolved {
					item.ResolvedVersion = ver
				}
				installedMap[installKey] = item

				if item.RegistryDir != "" {
					enqueueTransitive(pkgName, ver, item.RegistryDir)
				}
			}
		}
	}

	// 2. Assemble deterministic GetResult from converged resolution state
	pkgNames := make([]string, 0, len(finalTargets))
	for k := range finalTargets {
		pkgNames = append(pkgNames, k)
	}
	sort.Strings(pkgNames)

	for _, pkgName := range pkgNames {
		if dr, ok := diamondResMap[pkgName]; ok {
			res.DiamondResolutions = append(res.DiamondResolutions, dr)
		}
		ft := finalTargets[pkgName]
		for _, ver := range ft.versions {
			installKey := pkgName + "\x00" + ver
			item := installedMap[installKey]
			if item.Status == "CACHED" {
				res.CachedCount++
			} else if item.Status == "FETCHED" {
				res.FetchedCount++
			} else {
				res.FailedCount++
			}
			res.Dependencies = append(res.Dependencies, item)
		}
	}

	return res, nil
}

func (inst *Installer) installOrCheckDependency(depName, depVer, projectDir, base string) DependencyItem {
	item := DependencyItem{
		Name:    depName,
		Version: depVer,
	}

	if err := validateDepNameAndVer(depName, depVer); err != nil {
		item.Status = "ERROR"
		item.Error = err
		return item
	}

	isCached, regDir, secNotice := checkRegistryDependency(depName, depVer, projectDir, base)
	if isCached {
		item.Status = "CACHED"
		item.RegistryDir = regDir
		item.SecurityNotice = secNotice
		return item
	}

	target := depName
	if strings.HasPrefix(depName, "./") || strings.HasPrefix(depName, "../") {
		joined := filepath.Clean(filepath.Join(projectDir, depName))
		// Prevent transitive packages inside the registry from escaping the registry via ../
		regRoot := filepath.Clean(GetRegistryDir(base))
		if relReg, err := filepath.Rel(regRoot, filepath.Clean(projectDir)); err == nil && !strings.HasPrefix(relReg, "..") {
			if relTarget, err := filepath.Rel(regRoot, joined); err != nil || strings.HasPrefix(relTarget, "..") {
				item.Status = "ERROR"
				item.Error = fmt.Errorf("relative dependency '%s' escapes registry boundary", depName)
				return item
			}
		}
		target = joined
	} else if strings.HasPrefix(depName, "github.com/") && !strings.Contains(depName, "@") {
		target = depName + "@" + depVer
	} else if strings.HasPrefix(depName, "local/") && !strings.Contains(depName, "@") {
		target = depName + "@" + depVer
	}

	installRes, err := inst.Install(target, depVer)
	if err != nil {
		item.Status = "ERROR"
		item.Error = err
	} else {
		item.Status = "FETCHED"
		item.RegistryDir = installRes.RegistryDir
		item.SecurityNotice = installRes.SecurityNotice
	}

	return item
}

func locateDependencyRegistryDir(depName, depVer, projectDir, base string) (string, bool) {
	isCached, regDir, _ := checkRegistryDependency(depName, depVer, projectDir, base)
	if isCached {
		return regDir, true
	}
	return "", false
}

func checkRegistryDependency(depName, depVer, projectDir, base string) (bool, string, string) {
	registryDir := GetRegistryDir(base)

	// A. Local relative path: ./something or ../something
	if strings.HasPrefix(depName, "./") || strings.HasPrefix(depName, "../") {
		absPath := filepath.Join(projectDir, depName)
		if m, err := ReadManifest(filepath.Join(absPath, "bmdpkg.json")); err == nil {
			candDir := RegistryLocalPath(m.Name, base)
			if isDirWithEntrypoint(candDir) {
				return true, candDir, inspectSecurityNotice(candDir)
			}
		} else {
			baseName := filepath.Base(absPath)
			candDir := RegistryLocalPath(baseName, base)
			if isDirWithEntrypoint(candDir) {
				return true, candDir, inspectSecurityNotice(candDir)
			}
		}
	}

	// B. GitHub package: github.com/<user>/<repo>
	if strings.HasPrefix(depName, "github.com/") {
		clean := strings.TrimPrefix(depName, "github.com/")
		parts := strings.Split(clean, "/")
		if len(parts) >= 2 {
			user := parts[0]
			repo := parts[1]
			candDir := RegistryGithubPath(user, repo, depVer, base)
			if isDirWithEntrypoint(candDir) {
				return true, candDir, inspectSecurityNotice(candDir)
			}
		}
	}

	// C. Local package: local/<name>
	if strings.HasPrefix(depName, "local/") {
		pkgName := strings.TrimPrefix(depName, "local/")
		candDir := RegistryLocalPath(pkgName, base)
		if isDirWithEntrypoint(candDir) {
			return true, candDir, inspectSecurityNotice(candDir)
		}
		candVer := filepath.Join(registryDir, "local", pkgName, depVer)
		if isDirWithEntrypoint(candVer) {
			return true, candVer, inspectSecurityNotice(candVer)
		}
	}

	// D. CDN package: cdn/<domainHash>/<ver>
	if strings.HasPrefix(depName, "cdn/") {
		parts := strings.Split(strings.TrimPrefix(depName, "cdn/"), "/")
		if len(parts) >= 2 {
			domainHash := parts[0]
			candDir := RegistryCdnPath(domainHash, depVer, base)
			if isDirWithEntrypoint(candDir) {
				return true, candDir, inspectSecurityNotice(candDir)
			}
		}
	}

	// E. Attempt resolution through standard resolver
	candidateQueries := []string{
		depName + "@" + depVer,
		depName + "/" + depVer,
		depName,
	}

	for _, query := range candidateQueries {
		if entrypoint, err := ResolveRegistryPackage(query, base); err == nil && entrypoint != "" {
			pkgDir := filepath.Dir(entrypoint)
			return true, pkgDir, inspectSecurityNotice(pkgDir)
		}
	}

	return false, "", ""
}

func inspectSecurityNotice(dir string) string {
	mfPath := filepath.Join(dir, "bmdpkg.json")
	if m, err := ReadManifest(mfPath); err == nil {
		return m.Permissions.SecurityNotice()
	}
	return ""
}
