package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func apiFixture(t *testing.T) *runner {
	t.Helper()
	r := fixtureRunner(t)
	if err := os.MkdirAll(filepath.Join(r.root, "api", "v1"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"go.mod":         "module example.com/root\n\ngo 1.26.0\n\nrequire " + apiModule + " v0.0.0\nreplace " + apiModule + " => ./api\n",
		"root.go":        "package root\nfunc Value() int { return 1 }\n",
		"root_test.go":   "package root\nimport \"testing\"\nfunc TestValue(t *testing.T) { if Value() != 1 { t.Fatal() } }\n",
		"api/go.mod":     "module " + apiModule + "\n\ngo 1.26.0\n",
		"api/v1/wire.go": "package v1\nfunc Protocol() int { return 1 }\n",
		"api/v1/wire_test.go": `//go:build race

package v1
import ("os"; "testing")

func TestSchemaMatchesExportedGoTypes(t *testing.T) {
	if os.Getenv("GOPROXY") != "off" || os.Getenv("GONOPROXY") != "none" || os.Getenv("GAM_BROWSER_EXECUTABLE") != "" {
		t.Fatal("inherited external capabilities or network module resolution")
	}
	if os.Getenv("QUALITY_FIXTURE_SKIP") == "1" { t.Skip("schema disabled") }
}
func TestOperationExtensionsSchema(t *testing.T) {}
func TestHostDesktopSchemaContracts(t *testing.T) {}
func TestV1ExtensionsPreserveLegacyJSON(t *testing.T) {}
func TestProtocolJSONRoundTrip(t *testing.T) { if Protocol() != 1 { t.Fatal() } }
func TestMachineEnvironmentFieldsAreOptional(t *testing.T) {}
func TestDesktopNegotiationFourPolicies(t *testing.T) {
	for _, name := range []string{"read_only", "targeted", "isolated", "shared"} {
		t.Run(name, func(t *testing.T) {})
	}
}
`,
	} {
		if name == "api/v1/wire_test.go" {
			for _, path := range requiredAPITests() {
				test := strings.TrimPrefix(path, apiModule+"/v1/")
				if !strings.Contains(test, "/") && !strings.Contains(contents, "func "+test+"(") {
					contents += "func " + test + "(t *testing.T) {}\n"
				}
			}
		}
		if err := os.WriteFile(filepath.Join(r.root, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func TestAPIGateRequiresStrictDesktopContractsInV1(t *testing.T) {
	for _, test := range []string{
		"TestDesktopNegotiationFourPolicies/isolated", "TestDesktopOneCandidateExactArgumentsAndAllowlist",
		"TestDesktopContentDigestChecksTransmittedBytes", "TestDesktopLegacyCreateRejectsNegotiation",
		"TestDesktopStrictCreateRejectsAmbiguousWire", "TestDesktopStrictActionPresenceAndText",
		"TestDesktopControlChecksCredentialsAndRotation", "TestDesktopErrorNeverAuthorizesRetry",
		"TestNegotiatedDesktopWireMatchesSchema", "TestDesktopNegotiatedSessionSchema",
	} {
		requireExactEvidence(t, requiredAPITests(), apiModule+"/v1/"+test)
	}
}

func TestQualityTestRequiresOfflineAPIRaceOutsideRootCoverage(t *testing.T) {
	r := apiFixture(t)
	t.Setenv("GAM_BROWSER_EXECUTABLE", "unexpected-browser")
	t.Setenv("GOWORK", filepath.Join(r.root, "missing.work"))
	t.Setenv("GOFLAGS", "-run=NoTests")
	t.Setenv("GONOPROXY", "*")
	t.Setenv("QUALITY_BASE_REF", "")
	t.Setenv("QUALITY_FIXTURE_SKIP", "")
	if err := r.check("test"); err != nil {
		t.Fatal(err)
	}
	counts, err := readCoverageProfile(filepath.Join(r.reports, "coverage.out"))
	if err != nil || counts != (coverageCounts{Covered: 1, Total: 1}) {
		t.Fatalf("unexpected root coverage: %+v, %v", counts, err)
	}
	const contract = apiModule + "/v1/TestSchemaMatchesExportedGoTypes"
	if err := requireTestPasses(filepath.Join(r.reports, "api-tests-summary.json"), []string{contract}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUALITY_FIXTURE_SKIP", "1")
	if err := r.check("test"); err == nil || !strings.Contains(err.Error(), contract) {
		t.Fatalf("skipped protocol contract did not block test: %v", err)
	}
	// Historical worktrees may predate today's protocol contracts.
	base, err := r.testAt(r.root, "base-")
	if err != nil || base != counts {
		t.Fatalf("baseline coverage depends on the standalone API run: %+v, %v", base, err)
	}
}

func TestAPIRejectsLocalDependenciesAndDifferentRootProtocol(t *testing.T) {
	r := apiFixture(t)
	if err := os.WriteFile(filepath.Join(r.root, "api", "go.mod"), []byte("module "+apiModule+"\n\ngo 1.26.0\nrequire example.com/root v0.0.0\nreplace example.com/root => ..\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.checkAPIModule(); err == nil || !strings.Contains(err.Error(), "example.com/root") {
		t.Fatalf("local API dependency escaped offline check: %v", err)
	}
	r = apiFixture(t)
	if err := os.Mkdir(filepath.Join(r.root, "other"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.root, "other", "go.mod"), []byte("module "+apiModule+"\n\ngo 1.26.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.root, "go.mod"), []byte("module example.com/root\n\ngo 1.26.0\nrequire "+apiModule+" v0.0.0\nreplace "+apiModule+" => ./other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.checkAPIModule(); err == nil || !strings.Contains(err.Error(), "other") {
		t.Fatalf("root and standalone tests can select different protocol modules: %v", err)
	}
}
