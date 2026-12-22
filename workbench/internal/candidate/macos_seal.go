package candidate

import (
	"fmt"
	"os/exec"
)

// The Go linker already supplies an ad hoc seal on Darwin ARM64, but not on
// AMD64. Without an Intel seal the Desktop packager signs the nested helper
// during assembly, after its bytes have been frozen. Seal only this freshly
// built candidate, then hash it. This uses no private key, timestamp service
// or Developer ID and must never turn a development cohort into a release.
const intelHelperID = "io.github.orz-i.gam"

func sealIntelHelper(path string) error {
	for _, args := range [][]string{
		{"--sign", "-", "--identifier", intelHelperID, "--timestamp=none", path},
		{"--verify", "--strict", "--all-architectures", "-R", "=identifier \"" + intelHelperID + "\"", path},
	} {
		if raw, err := exec.Command("/usr/bin/codesign", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("seal Intel GAM before freezing candidate bytes: %s: %w", raw, err)
		}
	}
	return nil
}
