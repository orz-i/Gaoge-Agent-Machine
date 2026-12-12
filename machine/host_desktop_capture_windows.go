//go:build windows

package machine

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"image/png"
	"runtime"
	"unsafe"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type hostBitmapInfo struct {
	size          uint32
	width, height int32
	planes, bits  uint16
	compression   uint32
	sizeImage     uint32
	xppm, yppm    int32
	used, needed  uint32
	colors        uint32
}

type hostCaptureSurface struct {
	screen, memory, bitmap, previous uintptr
	pixels                           unsafe.Pointer
	width, height                    int
}

func newHostCaptureSurface(width, height int) (*hostCaptureSurface, error) {
	if width <= 0 || height <= 0 || int64(width)*int64(height) > 64<<20 {
		return nil, hostWindowsError("invalid capture dimensions")
	}
	s := &hostCaptureSurface{width: width, height: height}
	s.screen = hostCall(hostUser32, "GetDC", 0)
	if s.screen != 0 {
		s.memory = hostCall(hostGDI32, "CreateCompatibleDC", s.screen)
	}
	if s.memory != 0 {
		info := hostBitmapInfo{size: 40, width: int32(width), height: -int32(height), planes: 1, bits: 32}
		s.bitmap = hostCall(hostGDI32, "CreateDIBSection", s.screen, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&s.pixels)), 0, 0)
	}
	if s.bitmap != 0 {
		s.previous = hostCall(hostGDI32, "SelectObject", s.memory, s.bitmap)
	}
	if s.previous == 0 || s.previous == ^uintptr(0) || s.pixels == nil {
		s.free()
		return nil, hostWindowsError("create capture DIB")
	}
	return s, nil
}

func (s *hostCaptureSurface) free() {
	if s.previous != 0 && s.previous != ^uintptr(0) {
		hostCall(hostGDI32, "SelectObject", s.memory, s.previous)
	}
	if s.bitmap != 0 {
		hostCall(hostGDI32, "DeleteObject", s.bitmap)
	}
	if s.memory != 0 {
		hostCall(hostGDI32, "DeleteDC", s.memory)
	}
	if s.screen != 0 {
		hostCall(hostUser32, "ReleaseDC", 0, s.screen)
	}
}

func captureDisplay(display v1.DesktopDisplay, maxW, maxH int, format string, quality int) (data []byte, outW, outH int, frameHash uint64, err error) {
	frame, err := captureHostDisplay(display, maxW, maxH, format, quality, nil)
	return frame.data, frame.width, frame.height, frame.hash, err
}

func captureHostDisplay(display v1.DesktopDisplay, maxW, maxH int, format string, quality int, previous *uint64) (hostDesktopFrame, error) {
	// GetDC/ReleaseDC and the GDI batch must run on the same Windows thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if isDesktopLocked() {
		return hostDesktopFrame{}, ErrDesktopLocked
	}
	surface, err := newHostCaptureSurface(display.Width, display.Height)
	if err != nil {
		return hostDesktopFrame{}, err
	}
	defer surface.free()
	if hostCall(hostGDI32, "BitBlt", surface.memory, 0, 0, uintptr(display.Width), uintptr(display.Height), surface.screen, uintptr(display.X), uintptr(display.Y), 0x40cc0020) == 0 {
		return hostDesktopFrame{}, hostWindowsError("BitBlt")
	}
	drawHostCursor(surface.memory, display)
	hostCall(hostGDI32, "GdiFlush")
	if isDesktopLocked() {
		return hostDesktopFrame{}, ErrDesktopLocked
	}
	pixels := unsafe.Slice((*byte)(surface.pixels), display.Width*display.Height*4)
	hash := hashHostPixels(pixels)
	maxW, maxH = hostImageBounds(maxW, maxH)
	w, h := hostFrameSize(display.Width, display.Height, maxW, maxH)
	frame := hostDesktopFrame{width: w, height: h, hash: hash}
	if previous != nil && *previous == hash {
		return frame, nil
	}
	img := scaleHostPixels(pixels, display.Width, display.Height, w, h)
	frame.data, err = encodeHostImage(img, format, quality)
	return frame, err
}

// Word-strided FNV-64a deduplication runs before allocation, scaling or encoding.
func hashHostPixels(pixels []byte) uint64 {
	hash := uint64(14695981039346656037)
	for i := 0; i+8 <= len(pixels); i += 16 {
		hash = (hash ^ binary.LittleEndian.Uint64(pixels[i:])) * 1099511628211
	}
	for i := len(pixels) - len(pixels)%8; i < len(pixels); i++ {
		hash = (hash ^ uint64(pixels[i])) * 1099511628211
	}
	return hash
}

func scaleHostPixels(pixels []byte, srcW, srcH, width, height int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		srcRow, dstRow := (y*srcH/height)*srcW*4, y*img.Stride
		for x := range width {
			src, dst := srcRow+(x*srcW/width)*4, dstRow+x*4
			img.Pix[dst], img.Pix[dst+1], img.Pix[dst+2], img.Pix[dst+3] = pixels[src+2], pixels[src+1], pixels[src], 255
		}
	}
	return img
}

func encodeHostImage(img image.Image, format string, quality int) ([]byte, error) {
	var buffer bytes.Buffer
	var err error
	if format == "png" {
		err = png.Encode(&buffer, img)
	} else {
		if quality == 0 {
			quality = 60
		}
		err = jpeg.Encode(&buffer, img, &jpeg.Options{Quality: min(max(quality, 40), 85)})
	}
	return buffer.Bytes(), err
}

type hostCursorInfo struct {
	size, flags uint32
	cursor      uintptr
	position    hostWinPoint
}

type hostIconInfo struct {
	isIcon int32
	hotX   uint32
	hotY   uint32
	mask   uintptr
	color  uintptr
}

func drawHostCursor(dc uintptr, display v1.DesktopDisplay) {
	info := hostCursorInfo{size: uint32(unsafe.Sizeof(hostCursorInfo{}))}
	if hostCall(hostUser32, "GetCursorInfo", uintptr(unsafe.Pointer(&info))) == 0 || info.flags&1 == 0 {
		return
	}
	x, y := int(info.position.x)-display.X, int(info.position.y)-display.Y
	if x < 0 || y < 0 || x >= display.Width || y >= display.Height {
		return
	}
	var icon hostIconInfo
	if hostCall(hostUser32, "GetIconInfo", info.cursor, uintptr(unsafe.Pointer(&icon))) == 0 {
		return
	}
	if icon.mask != 0 {
		defer hostCall(hostGDI32, "DeleteObject", icon.mask)
	}
	if icon.color != 0 {
		defer hostCall(hostGDI32, "DeleteObject", icon.color)
	}
	hostCall(hostUser32, "DrawIconEx", dc, uintptr(x-int(icon.hotX)), uintptr(y-int(icon.hotY)), info.cursor, 0, 0, 0, 0, 3)
}
