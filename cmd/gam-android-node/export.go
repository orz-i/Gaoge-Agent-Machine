//go:build android && cgo

package main

/*
#include <stdlib.h>
*/
import "C"

import (
	"unsafe"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/androidnode"
)

func goString(value *C.char) string {
	if value == nil {
		return ""
	}
	return C.GoString(value)
}

//export GamNodePair
func GamNodePair(dataDir, serverURL, token, name *C.char, allowInsecure C.int, identityJSON *C.char) *C.char {
	return C.CString(androidnode.HandlePair(
		goString(dataDir),
		goString(serverURL),
		goString(token),
		goString(name),
		allowInsecure != 0,
		goString(identityJSON),
	))
}

//export GamNodeStart
func GamNodeStart(configJSON *C.char) *C.char {
	return C.CString(androidnode.HandleStart(goString(configJSON)))
}

//export GamNodeStop
func GamNodeStop() *C.char {
	return C.CString(androidnode.HandleStop())
}

//export GamNodeStatus
func GamNodeStatus(dataDir *C.char) *C.char {
	return C.CString(androidnode.HandleStatus(goString(dataDir)))
}

//export GamNodeUpdateReadiness
func GamNodeUpdateReadiness(readinessJSON *C.char) *C.char {
	return C.CString(androidnode.HandleUpdateReadiness(goString(readinessJSON)))
}

//export GamNodeSavePolicy
func GamNodeSavePolicy(dataDir, policyJSON *C.char) *C.char {
	return C.CString(androidnode.HandleSavePolicy(goString(dataDir), goString(policyJSON)))
}

//export GamNodeReadPolicy
func GamNodeReadPolicy(dataDir *C.char) *C.char {
	return C.CString(androidnode.HandleReadPolicy(goString(dataDir)))
}

//export GamNodePolicyTemplate
func GamNodePolicyTemplate(identityJSON *C.char) *C.char {
	return C.CString(androidnode.HandlePolicyTemplate(goString(identityJSON)))
}

//export GamNodeClearCredentials
func GamNodeClearCredentials(dataDir *C.char) *C.char {
	return C.CString(androidnode.HandleClearCredentials(goString(dataDir)))
}

//export GamNodeHasCredentials
func GamNodeHasCredentials(dataDir *C.char) *C.char {
	return C.CString(androidnode.HandleHasCredentials(goString(dataDir)))
}

//export GamNodeFreeString
func GamNodeFreeString(value *C.char) {
	if value != nil {
		C.free(unsafe.Pointer(value))
	}
}

func main() {}
