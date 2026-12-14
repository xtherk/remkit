package agent

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"remkit/internal/protocol"
)

type vswhereRawInstance struct {
	DisplayName         string `json:"displayName"`
	InstallationVersion string `json:"installationVersion"`
	InstallationPath    string `json:"installationPath"`
	IsPrerelease        bool   `json:"isPrerelease"`
	Catalog             struct {
		ProductDisplayVersion string `json:"productDisplayVersion"`
		ProductLineVersion    string `json:"productLineVersion"`
	} `json:"catalog"`
}

// parseAndInspectVSWhere parses the JSON array from `vswhere -all -format json`,
// inspects actual on-disk MSBuild/C++ capabilities for each existing installation,
// and returns the installations sorted newest-first.
func parseAndInspectVSWhere(raw []byte) []protocol.VSInstance {
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	if len(raw) == 0 {
		return nil
	}
	var items []vswhereRawInstance
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}

	seen := make(map[string]bool, len(items))
	instances := make([]protocol.VSInstance, 0, len(items))
	for _, item := range items {
		installPath := strings.TrimSpace(item.InstallationPath)
		if installPath == "" {
			continue
		}
		key := strings.ToLower(filepath.Clean(installPath))
		if seen[key] {
			continue
		}
		if info, err := os.Stat(installPath); err != nil || !info.IsDir() {
			continue
		}
		seen[key] = true

		name := strings.TrimSpace(item.DisplayName)
		if name == "" {
			if line := strings.TrimSpace(item.Catalog.ProductLineVersion); line != "" {
				name = "Visual Studio " + line
			} else {
				name = filepath.Base(installPath)
			}
		}
		version := strings.TrimSpace(item.InstallationVersion)
		if version == "" {
			version = strings.TrimSpace(item.Catalog.ProductDisplayVersion)
		}

		inst := protocol.VSInstance{
			Name:         name,
			Version:      version,
			InstallPath:  installPath,
			IsPrerelease: item.IsPrerelease,
		}
		inspectVSInstance(&inst)
		instances = append(instances, inst)
	}

	sortVSInstances(instances)
	return instances
}

// inspectVSInstance probes actual on-disk binaries and MSBuild C++ props inside a VS install.
func inspectVSInstance(inst *protocol.VSInstance) {
	inst.MSBuild = findVSMSBuild(inst.InstallPath)
	inst.VCToolsets = findVCToolsets(inst.InstallPath)
	inst.MSVCCL = findMSVCCompiler(inst.InstallPath)
	inst.VCVars64 = findVCVars64(inst.InstallPath)

	var caps []string
	if inst.MSBuild != "" {
		caps = append(caps, "msbuild")
	}
	if len(inst.VCToolsets) > 0 || inst.MSVCCL != "" {
		caps = append(caps, "cpp")
	}
	inst.Capabilities = caps
}

// applyVSToolchains projects capability-aware default entries from sorted VS instances
// into the flat toolchains map.
func applyVSToolchains(toolchains map[string]string, instances []protocol.VSInstance, pathMSBuild string) {
	if pathMSBuild != "" {
		toolchains["msbuild"] = pathMSBuild
	}
	if len(instances) == 0 {
		return
	}

	toolchains["vs_install"] = instances[0].InstallPath

	// Latest general MSBuild (unless already explicitly on PATH).
	if _, ok := toolchains["msbuild"]; !ok {
		for _, inst := range instances {
			if inst.MSBuild != "" {
				toolchains["msbuild"] = inst.MSBuild
				break
			}
		}
	}

	// Latest C++-capable MSBuild (verified Microsoft.Cpp.Default.props on disk).
	for _, inst := range instances {
		if inst.MSBuild != "" && len(inst.VCToolsets) > 0 {
			toolchains["msbuild_cpp"] = inst.MSBuild
			break
		}
	}
	if _, ok := toolchains["msbuild_cpp"]; !ok {
		for _, inst := range instances {
			if inst.MSBuild != "" && inst.MSVCCL != "" {
				toolchains["msbuild_cpp"] = inst.MSBuild
				break
			}
		}
	}

	// Latest MSVC cl.exe across all installed VS instances.
	for _, inst := range instances {
		if inst.MSVCCL != "" {
			toolchains["msvc_cl"] = inst.MSVCCL
			break
		}
	}

	// Latest vcvars64.bat, preferring an instance that actually has MSVC/C++ installed.
	for _, inst := range instances {
		if inst.VCVars64 != "" && (inst.MSVCCL != "" || len(inst.VCToolsets) > 0) {
			toolchains["vcvars64"] = inst.VCVars64
			break
		}
	}
	if _, ok := toolchains["vcvars64"]; !ok {
		for _, inst := range instances {
			if inst.VCVars64 != "" {
				toolchains["vcvars64"] = inst.VCVars64
				break
			}
		}
	}
}

func findVSMSBuild(vsInstallDir string) string {
	candidates := []string{
		filepath.Join(vsInstallDir, "MSBuild", "Current", "Bin", "amd64", "MSBuild.exe"),
		filepath.Join(vsInstallDir, "MSBuild", "Current", "Bin", "MSBuild.exe"),
		filepath.Join(vsInstallDir, "MSBuild", "15.0", "Bin", "amd64", "MSBuild.exe"),
		filepath.Join(vsInstallDir, "MSBuild", "15.0", "Bin", "MSBuild.exe"),
	}
	for _, cand := range candidates {
		if isRegularFile(cand) {
			return cand
		}
	}
	return ""
}

// findVCToolsets checks whether C++ MSBuild props (Microsoft.Cpp.Default.props)
// are installed and returns the discovered PlatformToolset names (e.g. v143, v142)
// or VC props version directories (e.g. v170) sorted newest-first.
func findVCToolsets(vsInstallDir string) []string {
	vcRoot := filepath.Join(vsInstallDir, "MSBuild", "Microsoft", "VC")
	entries, err := os.ReadDir(vcRoot)
	var toolsets []string
	seen := make(map[string]bool)
	addToolset := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		toolsets = append(toolsets, name)
	}

	if err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			verDir := filepath.Join(vcRoot, e.Name())
			if !isRegularFile(filepath.Join(verDir, "Microsoft.Cpp.Default.props")) {
				continue
			}
			foundPlatformToolset := false
			for _, plat := range []string{"x64", "Win32", "ARM64"} {
				tsRoot := filepath.Join(verDir, "Platforms", plat, "PlatformToolsets")
				tsEntries, terr := os.ReadDir(tsRoot)
				if terr != nil {
					continue
				}
				for _, ts := range tsEntries {
					if !ts.IsDir() {
						continue
					}
					if isRegularFile(filepath.Join(tsRoot, ts.Name(), "Toolset.props")) {
						addToolset(ts.Name())
						foundPlatformToolset = true
					}
				}
			}
			if !foundPlatformToolset {
				addToolset(e.Name())
			}
		}
	}

	// Legacy VS 2017 layout fallback.
	if len(toolsets) == 0 {
		legacyDir := filepath.Join(vsInstallDir, "Common7", "IDE", "VC", "VCTargets")
		if isRegularFile(filepath.Join(legacyDir, "Microsoft.Cpp.Default.props")) {
			tsRoot := filepath.Join(legacyDir, "Platforms", "x64", "PlatformToolsets")
			if tsEntries, terr := os.ReadDir(tsRoot); terr == nil {
				for _, ts := range tsEntries {
					if ts.IsDir() && isRegularFile(filepath.Join(tsRoot, ts.Name(), "Toolset.props")) {
						addToolset(ts.Name())
					}
				}
			}
			if len(toolsets) == 0 {
				addToolset("v141")
			}
		}
	}

	sort.Slice(toolsets, func(i, j int) bool {
		return compareToolsetDesc(toolsets[i], toolsets[j])
	})
	return toolsets
}

func findMSVCCompiler(vsInstallDir string) string {
	msvcRoot := filepath.Join(vsInstallDir, "VC", "Tools", "MSVC")
	entries, err := os.ReadDir(msvcRoot)
	if err != nil || len(entries) == 0 {
		return ""
	}
	var versions []string
	for _, e := range entries {
		if e.IsDir() {
			versions = append(versions, e.Name())
		}
	}
	sort.Slice(versions, func(i, j int) bool {
		return compareVersionStrings(versions[i], versions[j]) > 0
	})
	for _, ver := range versions {
		for _, hostTarget := range []string{
			filepath.Join("bin", "Hostx64", "x64", "cl.exe"),
			filepath.Join("bin", "Hostx86", "x86", "cl.exe"),
			filepath.Join("bin", "Hostx64", "arm64", "cl.exe"),
			filepath.Join("bin", "Hostarm64", "arm64", "cl.exe"),
		} {
			cand := filepath.Join(msvcRoot, ver, hostTarget)
			if isRegularFile(cand) {
				return cand
			}
		}
	}
	return ""
}

func findVCVars64(vsInstallDir string) string {
	candidates := []string{
		filepath.Join(vsInstallDir, "VC", "Auxiliary", "Build", "vcvars64.bat"),
		filepath.Join(vsInstallDir, "VC", "Auxiliary", "Build", "vcvarsall.bat"),
	}
	for _, cand := range candidates {
		if isRegularFile(cand) {
			return cand
		}
	}
	return ""
}

func isRegularFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func sortVSInstances(instances []protocol.VSInstance) {
	sort.SliceStable(instances, func(i, j int) bool {
		if cmp := compareVersionStrings(instances[i].Version, instances[j].Version); cmp != 0 {
			return cmp > 0
		}
		if instances[i].IsPrerelease != instances[j].IsPrerelease {
			return !instances[i].IsPrerelease
		}
		if instances[i].Name != instances[j].Name {
			return instances[i].Name < instances[j].Name
		}
		return instances[i].InstallPath < instances[j].InstallPath
	})
}

func compareVersionStrings(a, b string) int {
	pa := parseVersionParts(a)
	pb := parseVersionParts(b)
	maxLen := len(pa)
	if len(pb) > maxLen {
		maxLen = len(pb)
	}
	for i := 0; i < maxLen; i++ {
		var va, vb int
		if i < len(pa) {
			va = pa[i]
		}
		if i < len(pb) {
			vb = pb[i]
		}
		if va != vb {
			if va > vb {
				return 1
			}
			return -1
		}
	}
	return 0
}

func parseVersionParts(v string) []int {
	v = strings.TrimSpace(strings.TrimPrefix(strings.ToLower(v), "v"))
	if v == "" {
		return nil
	}
	segs := strings.Split(v, ".")
	parts := make([]int, 0, len(segs))
	for _, s := range segs {
		// Stop at any non-digit suffix like "-preview"
		end := 0
		for end < len(s) && s[end] >= '0' && s[end] <= '9' {
			end++
		}
		if end == 0 {
			parts = append(parts, 0)
			continue
		}
		n, _ := strconv.Atoi(s[:end])
		parts = append(parts, n)
	}
	return parts
}

func compareToolsetDesc(a, b string) bool {
	na, oka := parseVToolsetNum(a)
	nb, okb := parseVToolsetNum(b)
	if oka && okb && na != nb {
		return na > nb
	}
	if oka != okb {
		return oka
	}
	return a < b
}

func parseVToolsetNum(s string) (int, bool) {
	if len(s) < 2 || (s[0] != 'v' && s[0] != 'V') {
		return 0, false
	}
	n, err := strconv.Atoi(s[1:])
	if err != nil {
		return 0, false
	}
	return n, true
}
