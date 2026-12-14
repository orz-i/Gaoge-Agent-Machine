//go:build windows || darwin

package hostdesktop

import (
	"crypto/sha256"
	"fmt"
)

func strictDisplayID(identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return fmt.Sprintf("%s%x", strictDisplayPrefix, sum[:16])
}

func nonempty(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
