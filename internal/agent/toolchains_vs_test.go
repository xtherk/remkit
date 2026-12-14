package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func touchTestFile(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", p, err)
	}
	if err := os.WriteFile(p, []byte("stub"), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}

func TestParseAndApplyMultiVersionVS_DotNetNewerAndCppOlder(t *testing.T) {
	root := t.TempDir()

	// VS 2026: MSBuild only (no C++ workload / no Microsoft.Cpp.Default.props)
	vs2026 := filepath.Join(root, "VS2026", "Community")
	vs2026MSBuild := filepath.Join(vs2026, "MSBuild", "Current", "Bin", "amd64", "MSBuild.exe")
	touchTestFile(t, vs2026MSBuild)

	// VS 2022: MSBuild + C++ v143 & v142 + MSVC cl.exe (multiple versions) + vcvars64.bat
	vs2022 := filepath.Join(root, "VS2022", "Community")
	vs2022MSBuild := filepath.Join(vs2022, "MSBuild", "Current", "Bin", "amd64", "MSBuild.exe")
	touchTestFile(t, vs2022MSBuild)
	touchTestFile(t, filepath.Join(vs2022, "MSBuild", "Microsoft", "VC", "v170", "Microsoft.Cpp.Default.props"))
	touchTestFile(t, filepath.Join(vs2022, "MSBuild", "Microsoft", "VC", "v170", "Platforms", "x64", "PlatformToolsets", "v142", "Toolset.props"))
	touchTestFile(t, filepath.Join(vs2022, "MSBuild", "Microsoft", "VC", "v170", "Platforms", "x64", "PlatformToolsets", "v143", "Toolset.props"))
	touchTestFile(t, filepath.Join(vs2022, "VC", "Tools", "MSVC", "14.42.34433", "bin", "Hostx64", "x64", "cl.exe"))
	vs2022NewestCL := filepath.Join(vs2022, "VC", "Tools", "MSVC", "14.100.1", "bin", "Hostx64", "x64", "cl.exe")
	touchTestFile(t, vs2022NewestCL)
	vs2022VCVars := filepath.Join(vs2022, "VC", "Auxiliary", "Build", "vcvars64.bat")
	touchTestFile(t, vs2022VCVars)

	// Uninstalled ghost entry should be filtered out.
	ghostVS := filepath.Join(root, "VS2019", "Gone")

	rawPayload := []map[string]any{
		{
			"displayName":         "Visual Studio Community 2022",
			"installationVersion": "17.12.35527.113",
			"installationPath":    vs2022,
			"isPrerelease":        false,
		},
		{
			"displayName":         "Visual Studio Community 2026",
			"installationVersion": "18.0.100.5",
			"installationPath":    vs2026,
			"isPrerelease":        false,
		},
		{
			"displayName":         "Ghost VS 2019",
			"installationVersion": "16.11.40",
			"installationPath":    ghostVS,
			"isPrerelease":        false,
		},
	}
	jsonBytes, err := json.Marshal(rawPayload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	// Prepend UTF-8 BOM to ensure BOM stripping works.
	bomJSON := append([]byte{0xEF, 0xBB, 0xBF}, jsonBytes...)

	instances := parseAndInspectVSWhere(bomJSON)
	if len(instances) != 2 {
		t.Fatalf("expected 2 existing VS instances, got %d: %+v", len(instances), instances)
	}

	// Order: VS 2026 (18.x) first, then VS 2022 (17.x)
	if instances[0].Name != "Visual Studio Community 2026" {
		t.Fatalf("expected VS 2026 first, got %q", instances[0].Name)
	}
	if !reflect.DeepEqual(instances[0].Capabilities, []string{"msbuild"}) {
		t.Fatalf("expected VS 2026 capabilities [msbuild], got %v", instances[0].Capabilities)
	}
	if len(instances[0].VCToolsets) != 0 || instances[0].MSVCCL != "" {
		t.Fatalf("expected VS 2026 to have no C++ toolchain, got %+v", instances[0])
	}

	if instances[1].Name != "Visual Studio Community 2022" {
		t.Fatalf("expected VS 2022 second, got %q", instances[1].Name)
	}
	if !reflect.DeepEqual(instances[1].Capabilities, []string{"msbuild", "cpp"}) {
		t.Fatalf("expected VS 2022 capabilities [msbuild cpp], got %v", instances[1].Capabilities)
	}
	if !reflect.DeepEqual(instances[1].VCToolsets, []string{"v143", "v142"}) {
		t.Fatalf("expected VS 2022 toolsets [v143 v142], got %v", instances[1].VCToolsets)
	}
	if instances[1].MSVCCL != vs2022NewestCL {
		t.Fatalf("expected numeric-newest cl.exe %q, got %q", vs2022NewestCL, instances[1].MSVCCL)
	}

	toolchains := make(map[string]string)
	applyVSToolchains(toolchains, instances, "")

	if toolchains["vs_install"] != vs2026 {
		t.Fatalf("expected vs_install=%q, got %q", vs2026, toolchains["vs_install"])
	}
	if toolchains["msbuild"] != vs2026MSBuild {
		t.Fatalf("expected msbuild=%q, got %q", vs2026MSBuild, toolchains["msbuild"])
	}
	if toolchains["msbuild_cpp"] != vs2022MSBuild {
		t.Fatalf("expected msbuild_cpp=%q, got %q", vs2022MSBuild, toolchains["msbuild_cpp"])
	}
	if toolchains["msvc_cl"] != vs2022NewestCL {
		t.Fatalf("expected msvc_cl=%q, got %q", vs2022NewestCL, toolchains["msvc_cl"])
	}
	if toolchains["vcvars64"] != vs2022VCVars {
		t.Fatalf("expected vcvars64=%q, got %q", vs2022VCVars, toolchains["vcvars64"])
	}
}

func TestVSInstances_StablePreferredOverPrereleaseAndPathMSBuildPreserved(t *testing.T) {
	root := t.TempDir()
	stableDir := filepath.Join(root, "VS2026-Stable")
	preDir := filepath.Join(root, "VS2026-Preview")
	touchTestFile(t, filepath.Join(stableDir, "MSBuild", "Current", "Bin", "MSBuild.exe"))
	touchTestFile(t, filepath.Join(preDir, "MSBuild", "Current", "Bin", "MSBuild.exe"))

	rawPayload := []map[string]any{
		{
			"displayName":         "Visual Studio 2026 Preview",
			"installationVersion": "18.0.0",
			"installationPath":    preDir,
			"isPrerelease":        true,
		},
		{
			"displayName":         "Visual Studio 2026",
			"installationVersion": "18.0",
			"installationPath":    stableDir,
			"isPrerelease":        false,
		},
	}
	b, _ := json.Marshal(rawPayload)
	instances := parseAndInspectVSWhere(b)
	if len(instances) != 2 {
		t.Fatalf("expected 2 instances, got %d", len(instances))
	}
	if instances[0].InstallPath != stableDir {
		t.Fatalf("expected stable install first, got %q", instances[0].InstallPath)
	}

	toolchains := make(map[string]string)
	customPathMSBuild := filepath.Join(root, "custom", "msbuild.exe")
	applyVSToolchains(toolchains, instances, customPathMSBuild)
	if toolchains["msbuild"] != customPathMSBuild {
		t.Fatalf("expected PATH msbuild to be preserved, got %q", toolchains["msbuild"])
	}
}
