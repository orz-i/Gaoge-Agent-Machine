// Package desktopauth checks target-side desktop grants and operator approvals.
package desktopauth

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"math/big"
	"regexp"
	"slices"
	"strconv"
)

const AuthorizationHeader = "X-Desktop-Control-Authorization"

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// SignControl returns a single AuthorizationHeader value for a negotiated
// transfer. The operator keeps the private key separate from the service and
// automation credentials. epoch is the current epoch, before the transfer.
func SignControl(privateKey ed25519.PrivateKey, machineID, sessionID, owner string, epoch uint64) (string, error) {
	if len(privateKey) != ed25519.PrivateKeySize || !privateKey.Equal(ed25519.NewKeyFromSeed(privateKey.Seed())) {
		return "", errors.New("invalid desktop operator private key")
	}
	message, err := controlMessage(machineID, sessionID, owner, epoch)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, message)), nil
}

// VerifyControl authenticates exactly one Header.Values(AuthorizationHeader)
// against the target's configured operator key. Also check the session grant,
// live epoch and (on return to agent) manual token under the lease.
func VerifyControl(publicKey ed25519.PublicKey, machineID, sessionID, owner string, epoch uint64, values []string) error {
	message, err := controlMessage(machineID, sessionID, owner, epoch)
	if err != nil {
		return err
	}
	if len(values) != 1 || len(values[0]) != base64.StdEncoding.EncodedLen(ed25519.SignatureSize) || !validPublicKey(publicKey) {
		return errors.New("missing or invalid desktop operator authorization")
	}
	signature, err := base64.StdEncoding.Strict().DecodeString(values[0])
	if err != nil || !ed25519.Verify(publicKey, message, signature) {
		return errors.New("invalid desktop operator signature")
	}
	return nil
}

// Ed25519.Verify assumes a trusted public key. Reject non-canonical, off-curve
// and small-order operator keys in configuration, including the identity.
// Only public data is handled here. RFC 8032 §5.1.3 gives the equation for x².
func validPublicKey(key ed25519.PublicKey) bool {
	if len(key) != ed25519.PublicKeySize {
		return false
	}
	encoded := slices.Clone(key)
	encoded[31] &= 0x7f
	slices.Reverse(encoded)
	y := new(big.Int).SetBytes(encoded)
	one := big.NewInt(1)
	p := new(big.Int).Sub(new(big.Int).Lsh(one, 255), big.NewInt(19))
	if y.Cmp(one) <= 0 || y.Cmp(new(big.Int).Sub(p, one)) >= 0 {
		return false // y = 0, ±1 (orders 1, 2, 4) or non-canonical.
	}
	y2 := new(big.Int).Mul(y, y)
	u := new(big.Int).Mul(new(big.Int).Sub(y2, one), big.NewInt(121666))
	v := new(big.Int).Sub(big.NewInt(121666), new(big.Int).Mul(y2, big.NewInt(121665)))
	if big.Jacobi(new(big.Int).Mul(u, v), p) != 1 {
		return false // x² = u/v must be a nonzero square modulo p.
	}
	// Order 8 doubles to an order-4 point (y = 0) iff x² + y² = 0.
	sum := new(big.Int).Add(u, new(big.Int).Mul(v, y2))
	return sum.Mod(sum, p).Sign() != 0
}

// The domain and field delimiters are fixed. IDs cannot contain newlines.
func controlMessage(machineID, sessionID, owner string, epoch uint64) ([]byte, error) {
	if !identifier.MatchString(machineID) || !identifier.MatchString(sessionID) || (owner != "manual" && owner != "agent") || epoch == 0 {
		return nil, errors.New("invalid desktop control identity, owner or epoch")
	}
	return []byte("gam.desktop.control.v1\n" + machineID + "\n" + sessionID + "\n" + owner + "\n" + strconv.FormatUint(epoch, 10)), nil
}
