//go:build windows

package hostdesktop

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"runtime"
	"strings"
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
	return captureHostDisplayRegion(display, nil, maxW, maxH, format, quality, previous)
}

func captureHostDisplayRegion(display v1.DesktopDisplay, crop *v1.DesktopRect, maxW, maxH int, format string, quality int, previous *uint64) (hostDesktopFrame, error) {
	// GetDC/ReleaseDC and the GDI batch must run on the same Windows thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if isDesktopLocked() {
		return hostDesktopFrame{}, ErrDesktopLocked
	}
	region := v1.DesktopRect{X: display.X, Y: display.Y, Width: display.Width, Height: display.Height}
	if crop != nil {
		clipped, ok := clipDesktopRectToDisplay(*crop, display)
		if !ok {
			return hostDesktopFrame{}, errors.New("desktop capture region is outside display")
		}
		region = clipped
	}
	surface, err := newHostCaptureSurface(region.Width, region.Height)
	if err != nil {
		return hostDesktopFrame{}, err
	}
	defer surface.free()
	if strings.HasPrefix(display.ID, strictDisplayPrefix) {
		displays, err := strictWindowsDisplays()
		if err != nil || !strictDisplayMatches(displays, display) {
			return hostDesktopFrame{}, errors.Join(errDesktopDisplayChanged, err)
		}
	}
	if hostCall(hostGDI32, "BitBlt", surface.memory, 0, 0, uintptr(region.Width), uintptr(region.Height), surface.screen, uintptr(region.X), uintptr(region.Y), 0x40cc0020) == 0 {
		return hostDesktopFrame{}, hostWindowsError("BitBlt")
	}
	drawHostCursor(surface.memory, v1.DesktopDisplay{X: region.X, Y: region.Y, Width: region.Width, Height: region.Height})
	hostCall(hostGDI32, "GdiFlush")
	if isDesktopLocked() {
		return hostDesktopFrame{}, ErrDesktopLocked
	}
	pixels := unsafe.Slice((*byte)(surface.pixels), region.Width*region.Height*4)
	hash := hashHostPixels(pixels)
	maxW, maxH = hostImageBounds(maxW, maxH)
	w, h := hostFrameSize(region.Width, region.Height, maxW, maxH)
	frame := hostDesktopFrame{width: w, height: h, hash: hash}
	if previous != nil && *previous == hash {
		return frame, nil
	}
	img := scaleHostPixels(pixels, region.Width, region.Height, w, h)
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
	if srcW <= 0 || srcH <= 0 || width <= 0 || height <= 0 || len(pixels) < srcW*srcH*4 {
		return image.NewRGBA(image.Rect(0, 0, max(width, 0), max(height, 0)))
	}
	if srcW == width && srcH == height {
		return copyHostBGRA(pixels, width, height)
	}
	if width <= srcW && height <= srcH {
		return scaleHostPixelsBox(pixels, srcW, srcH, width, height)
	}
	return scaleHostPixelsBilinear(pixels, srcW, srcH, width, height)
}

func copyHostBGRA(pixels []byte, width, height int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	total := width * height * 4
	for i := 0; i < total; i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = pixels[i+2], pixels[i+1], pixels[i], 255
	}
	return img
}

func scaleHostPixelsBox(pixels []byte, srcW, srcH, width, height int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	x0s, x1s := make([]int, width), make([]int, width)
	for x := range width {
		x0 := (x * srcW) / width
		x1 := ((x + 1) * srcW) / width
		if x1 <= x0 {
			x1 = min(x0+1, srcW)
		}
		x0s[x], x1s[x] = x0, x1
	}
	srcStride := srcW * 4
	for y := range height {
		y0 := (y * srcH) / height
		y1 := ((y + 1) * srcH) / height
		if y1 <= y0 {
			y1 = min(y0+1, srcH)
		}
		dstRow := y * img.Stride
		rowCount := uint64(y1 - y0)
		for x := range width {
			x0, x1 := x0s[x], x1s[x]
			var sumR, sumG, sumB uint64
			for sy := y0; sy < y1; sy++ {
				rowOff := sy * srcStride
				for sx := x0; sx < x1; sx++ {
					off := rowOff + sx*4
					sumB += uint64(pixels[off])
					sumG += uint64(pixels[off+1])
					sumR += uint64(pixels[off+2])
				}
			}
			count := rowCount * uint64(x1-x0)
			half := count / 2
			dst := dstRow + x*4
			img.Pix[dst] = uint8((sumR + half) / count)
			img.Pix[dst+1] = uint8((sumG + half) / count)
			img.Pix[dst+2] = uint8((sumB + half) / count)
			img.Pix[dst+3] = 255
		}
	}
	return img
}

func scaleHostPixelsBilinear(pixels []byte, srcW, srcH, width, height int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	srcStride := srcW * 4
	for y := range height {
		sy := clampHostFloat((float64(y)+0.5)*float64(srcH)/float64(height)-0.5, 0, float64(srcH-1))
		y0 := int(math.Floor(sy))
		y1 := min(y0+1, srcH-1)
		wy := sy - float64(y0)
		row0, row1 := y0*srcStride, y1*srcStride
		dstRow := y * img.Stride
		for x := range width {
			sx := clampHostFloat((float64(x)+0.5)*float64(srcW)/float64(width)-0.5, 0, float64(srcW-1))
			x0 := int(math.Floor(sx))
			x1 := min(x0+1, srcW-1)
			wx := sx - float64(x0)
			o00, o10 := row0+x0*4, row0+x1*4
			o01, o11 := row1+x0*4, row1+x1*4
			dst := dstRow + x*4
			img.Pix[dst] = hostBilinearChannel(pixels[o00+2], pixels[o10+2], pixels[o01+2], pixels[o11+2], wx, wy)
			img.Pix[dst+1] = hostBilinearChannel(pixels[o00+1], pixels[o10+1], pixels[o01+1], pixels[o11+1], wx, wy)
			img.Pix[dst+2] = hostBilinearChannel(pixels[o00], pixels[o10], pixels[o01], pixels[o11], wx, wy)
			img.Pix[dst+3] = 255
		}
	}
	return img
}

func hostBilinearChannel(c00, c10, c01, c11 byte, wx, wy float64) uint8 {
	top := float64(c00)*(1-wx) + float64(c10)*wx
	bottom := float64(c01)*(1-wx) + float64(c11)*wx
	return uint8(clampHostInt(int(math.Round(top*(1-wy)+bottom*wy)), 0, 255))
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
