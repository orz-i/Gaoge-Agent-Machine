package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const apiModule = "github.com/orz-i/Gaoge-Agent-Machine/api"

func apiEnvironment() []string {
	// GONOPROXY defaults to GOPRIVATE and can bypass GOPROXY=off.
	return append(quickTestEnvironment(), "GOPROXY=off", "GONOPROXY=none")
}

func (r *runner) checkAPIModule() error {
	// An offline build alone would still accept cached or locally replaced dependencies.
	modules, err := r.commandAt(r.root, apiEnvironment(), "go", "-C", "api", "list", "-m", "all").Output()
	if err != nil {
		return fmt.Errorf("list standalone API modules: %w", err)
	}
	if got := strings.TrimSpace(string(modules)); got != apiModule {
		return fmt.Errorf("%s must have no module dependencies, got %q", apiModule, got)
	}
	// The root client and server must consume the same protocol we test here.
	dir, err := r.commandAt(r.root, apiEnvironment(), "go", "list", "-m", "-f", "{{.Dir}}", apiModule).Output()
	if err != nil {
		return fmt.Errorf("resolve root API dependency: %w", err)
	}
	local, err := os.Stat(filepath.Join(r.root, "api"))
	if err != nil {
		return err
	}
	got := strings.TrimSpace(string(dir))
	dependency, err := os.Stat(got)
	if err != nil {
		return fmt.Errorf("resolve root API directory: %w", err)
	}
	if !os.SameFile(local, dependency) {
		return fmt.Errorf("root module must use ./api for %s, got %q", apiModule, got)
	}
	return nil
}

func requiredAPITests() []string {
	const v1 = apiModule + "/v1/"
	required := []string{
		v1 + "TestSchemaMatchesExportedGoTypes",
		v1 + "TestOperationExtensionsSchema",
		v1 + "TestHostDesktopSchemaContracts",
		v1 + "TestStableExtensionWireShapes",
		v1 + "TestOperationRevisionTwo",
		v1 + "TestConnectStatusRequiresOperationRevision",
		v1 + "TestProtocolJSONRoundTrip",
		v1 + "TestMachineEnvironmentFieldsAreOptional",
		v1 + "TestDesktopRejectsMalformedRequirementsBeforeMatching",
		v1 + "TestDesktopOneCandidateExactArgumentsAndAllowlist",
		v1 + "TestDesktopDisplayIdentityAndGeometry",
		v1 + "TestDesktopSessionIdentityAndLeaseFaults",
		v1 + "TestDesktopContentDigestChecksTransmittedBytes",
		v1 + "TestDesktopStrictCreateRejectsAmbiguousWire",
		v1 + "TestDesktopStrictActionPresenceAndText",
		v1 + "TestDesktopDiscoveryDoesNotAcceptPartialOrLegacyOffers",
		v1 + "TestDesktopObservationScope",
		v1 + "TestDesktopObservationsRequireMatchingMetadata",
		v1 + "TestDesktopActionsCheckBoundAndElement",
		v1 + "TestDesktopControlChecksCredentialsAndRotation",
		v1 + "TestDesktopStrictDeliveryRequiresCompleteSuccess",
		v1 + "TestDesktopErrorNeverAuthorizesRetry",
		v1 + "TestNegotiatedDesktopWireMatchesSchema",
		v1 + "TestDesktopNegotiatedSessionSchema",
	}
	return append(required, withCases(v1+"TestDesktopNegotiationFourPolicies", "read_only", "targeted", "isolated", "shared")...)
}

func (r *runner) testAPI() error {
	if err := r.checkAPIModule(); err != nil {
		return err
	}
	cmd := r.commandAt(r.root, apiEnvironment(), "go", "-C", "api", "test", "-race", "-count=1", "-timeout=180s", "-json", "./...")
	if err := r.runTests("api-tests", cmd, requiredAPITests()); err != nil {
		return err
	}
	fmt.Println("API race and protocol contracts passed", filepath.Join(r.reports, "api-tests-summary.json"))
	return nil
}
