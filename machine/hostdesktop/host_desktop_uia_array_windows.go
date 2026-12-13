//go:build windows

package hostdesktop

import (
	"errors"
	"unsafe"
)

// VARIANT is 24 bytes on Windows amd64/arm64: the union includes BRECORD,
// two pointers, following the eight-byte vt/reserved header (oaidl.h).
type uiaVariant struct {
	kind     uint16
	reserved [3]uint16
	array    uintptr
	record   uintptr
}

func uiaRuntimeID(element *uiaObject) ([]int32, error) {
	var array uintptr
	err := uiaCall(element, uiaGetRuntimeID, uintptr(unsafe.Pointer(&array)))
	if array != 0 {
		defer hostCall(hostOLEAut32, "SafeArrayDestroy", array)
	}
	if errors.Is(err, ErrDesktopActionUnsupported) {
		return nil, nil
	}
	if err != nil || array == 0 {
		return nil, err
	}
	var lower, upper int32
	if err := uiaHRESULT(hostCall(hostOLEAut32, "SafeArrayGetLBound", array, 1, uintptr(unsafe.Pointer(&lower)))); err != nil {
		return nil, err
	}
	if err := uiaHRESULT(hostCall(hostOLEAut32, "SafeArrayGetUBound", array, 1, uintptr(unsafe.Pointer(&upper)))); err != nil {
		return nil, err
	}
	if upper < lower {
		return nil, nil
	}
	if int64(upper)-int64(lower) >= 256 {
		return nil, ErrDesktopActionUnsupported
	}
	result := make([]int32, int(upper-lower)+1)
	for i := range result {
		index := lower + int32(i)
		if err := uiaHRESULT(hostCall(hostOLEAut32, "SafeArrayGetElement", array, uintptr(unsafe.Pointer(&index)), uintptr(unsafe.Pointer(&result[i])))); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func uiaRuntimeCondition(automation *uiaObject, id []int32) (*uiaObject, error) {
	const vtI4 = 3
	array := hostCall(hostOLEAut32, "SafeArrayCreateVector", vtI4, 0, uintptr(len(id)))
	if array == 0 {
		return nil, ErrDesktopActionUnsupported
	}
	variant := uiaVariant{kind: 0x2000 | vtI4, array: array}                        // VT_ARRAY | VT_I4
	defer hostCall(hostOLEAut32, "VariantClear", uintptr(unsafe.Pointer(&variant))) // owns SAFEARRAY
	for i := range id {
		index := int32(i)
		if err := uiaHRESULT(hostCall(hostOLEAut32, "SafeArrayPutElement", array, uintptr(unsafe.Pointer(&index)), uintptr(unsafe.Pointer(&id[i])))); err != nil {
			return nil, err
		}
	}
	// Windows x64/arm64 pass the 24-byte by-value VARIANT as an indirect
	// argument. The C declaration is CreatePropertyCondition(PROPERTYID,
	// VARIANT, IUIAutomationCondition**) in UIAutomationClient.h.
	return uiaObjectResult(automation, uiaCreatePropertyCondition, uiaRuntimeIDProperty, uintptr(unsafe.Pointer(&variant)))
}
