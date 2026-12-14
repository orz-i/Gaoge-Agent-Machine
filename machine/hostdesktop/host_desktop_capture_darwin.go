//go:build darwin

package hostdesktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego/objc"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// SCScreenshotManager is available from macOS 14. Its display filter, unlike
// a global rectangle, targets exactly one display even in a mixed-scale setup.
var darwinScreenshotReady = sync.OnceValue(func() error {
	if _, err := darwinFramework("ScreenCaptureKit"); err != nil {
		return fmt.Errorf("%w: %w", ErrHostDesktopUnsupported, err)
	}
	for _, name := range []string{"SCShareableContent", "SCScreenshotManager", "SCContentFilter", "SCStreamConfiguration"} {
		if objc.GetClass(name) == 0 {
			return fmt.Errorf("%w: %s requires macOS 14 or later", ErrHostDesktopUnsupported, name)
		}
	}
	return nil
})

func darwinPool() func() {
	runtime.LockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	return func() {
		pool.Send(objc.RegisterName("drain"))
		runtime.UnlockOSThread()
	}
}

type darwinCaptureFilter struct {
	display darwinMonitor
	ref     objc.ID
}

func (f *darwinCaptureFilter) clear() {
	if f.ref != 0 {
		f.ref.Send(objc.RegisterName("release"))
		*f = darwinCaptureFilter{}
	}
}

// Both ScreenCaptureKit completion handlers return a borrowed object and an
// NSError. Only retain if we still have a receiver. The framework copies the
// block for asynchronous calls, so late callbacks remain valid after timeout.
func darwinScreenshotResult(ctx context.Context, retain func(uintptr) uintptr, start func(objc.Block)) (uintptr, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var once sync.Once
	var result uintptr
	var err error
	done := make(chan struct{})
	block := objc.NewBlock(func(_ objc.Block, value, failure objc.ID) {
		once.Do(func() {
			switch {
			case ctx.Err() != nil:
				err = ctx.Err()
			case failure != 0:
				code := int(failure.Send(objc.RegisterName("code")))
				if code == -3801 { // SCStreamErrorUserDeclined
					err = ErrDesktopCapturePermissionRequired
				} else {
					err = fmt.Errorf("ScreenCaptureKit failed (%d)", code)
				}
			case value == 0:
				err = errors.New("ScreenCaptureKit returned an empty result")
			default:
				result = retain(uintptr(value))
				if result == 0 {
					err = errors.New("could not retain ScreenCaptureKit result")
				}
			}
			close(done)
		})
	})
	defer block.Release()
	start(block)
	select {
	case <-done:
	case <-ctx.Done():
		once.Do(func() { err = ctx.Err() })
	}
	return result, err
}

func (f *darwinCaptureFilter) prepare(ctx context.Context, monitor darwinMonitor) error {
	if f.ref != 0 && monitor == f.display {
		return nil
	}
	f.clear()
	retain := func(v uintptr) uintptr { return uintptr(objc.ID(v).Send(objc.RegisterName("retain"))) }
	content, err := darwinScreenshotResult(ctx, retain, func(callback objc.Block) {
		objc.ID(objc.GetClass("SCShareableContent")).Send(objc.RegisterName("getShareableContentExcludingDesktopWindows:onScreenWindowsOnly:completionHandler:"), true, true, callback)
	})
	if err != nil {
		return err
	}
	defer objc.ID(content).Send(objc.RegisterName("release"))
	displays := objc.ID(content).Send(objc.RegisterName("displays"))
	for i := range int(displays.Send(objc.RegisterName("count"))) {
		display := displays.Send(objc.RegisterName("objectAtIndex:"), i)
		if uint32(display.Send(objc.RegisterName("displayID"))) != monitor.nativeID {
			continue
		}
		empty := objc.ID(objc.GetClass("NSArray")).Send(objc.RegisterName("array"))
		filter := objc.ID(objc.GetClass("SCContentFilter")).Send(objc.RegisterName("alloc"))
		f.ref = filter.Send(objc.RegisterName("initWithDisplay:excludingWindows:"), display, empty)
		if f.ref == 0 {
			return errors.New("ScreenCaptureKit could not create a display filter")
		}
		f.display = monitor
		return nil
	}
	return errDesktopDisplayChanged
}

type darwinCapturePlan struct {
	source        darwinRect
	width, height int
}

func (*hostDarwinDriver) capturePixels(d v1.DesktopDisplay) (int, int) {
	return darwinBackingPixels(d.Width, d.Height, d.ScaleFactor)
}

func darwinBackingPixels(width, height int, scale float64) (int, int) {
	return int(math.Round(float64(width) * scale)), int(math.Round(float64(height) * scale))
}

func planDarwinCapture(d v1.DesktopDisplay, crop *v1.DesktopRect, maxW, maxH int) (darwinCapturePlan, error) {
	r := v1.DesktopRect{X: d.X, Y: d.Y, Width: d.Width, Height: d.Height}
	if crop != nil {
		r = *crop
	}
	r, ok := clipDesktopRectToDisplay(r, d)
	if !ok {
		return darwinCapturePlan{}, errors.New("desktop capture region is outside display")
	}
	scale := d.ScaleFactor
	if scale <= 0 || math.IsInf(scale, 0) || math.IsNaN(scale) {
		return darwinCapturePlan{}, errors.New("invalid macOS display scale")
	}
	maxW, maxH = hostImageBounds(maxW, maxH)
	w, h := darwinBackingPixels(r.Width, r.Height, scale)
	w, h = hostFrameSize(w, h, maxW, maxH)
	if w > 7680 || h > 4320 {
		return darwinCapturePlan{}, errors.New("desktop image bounds exceed 7680x4320")
	}
	return darwinCapturePlan{
		source: darwinRect{float64(r.X - d.X), float64(r.Y - d.Y), float64(r.Width), float64(r.Height)},
		width:  w, height: h,
	}, nil
}

// The negotiated frame has one pixel per Quartz point. Fitting the rounded
// backing size to a box can drop a row or column at fractional scales.
func (d *hostDarwinDriver) capturePlan(display v1.DesktopDisplay, crop *v1.DesktopRect, w, h int) (darwinCapturePlan, error) {
	plan, err := planDarwinCapture(display, crop, w, h)
	if err == nil && d.strictFrame {
		if crop != nil || w != display.Width || h != display.Height || w > 7680 || h > 4320 {
			return darwinCapturePlan{}, errDesktopDisplayChanged
		}
		plan.width, plan.height = w, h
	}
	return plan, err
}

func (p darwinCapturePlan) configuration() (objc.ID, error) {
	config := objc.ID(objc.GetClass("SCStreamConfiguration")).Send(objc.RegisterName("new"))
	if config == 0 {
		return 0, errors.New("ScreenCaptureKit could not create a configuration")
	}
	config.Send(objc.RegisterName("setSourceRect:"), p.source)
	config.Send(objc.RegisterName("setWidth:"), max(p.width, 2))
	config.Send(objc.RegisterName("setHeight:"), max(p.height, 2))
	config.Send(objc.RegisterName("setPreservesAspectRatio:"), false) // dimensions already aspect fitted
	config.Send(objc.RegisterName("setShowsCursor:"), true)
	config.Send(objc.RegisterName("setShouldBeOpaque:"), true)
	return config, nil
}

func (d *hostDarwinDriver) capture(ctx context.Context, display v1.DesktopDisplay, w, h int, format string, quality int, previous *uint64) (hostDesktopFrame, error) {
	return d.captureRegion(ctx, display, nil, w, h, format, quality, previous)
}

func (d *hostDarwinDriver) captureRegion(ctx context.Context, display v1.DesktopDisplay, crop *v1.DesktopRect, w, h int, format string, quality int, previous *uint64) (frame hostDesktopFrame, err error) {
	if err := ctx.Err(); err != nil {
		return hostDesktopFrame{}, err
	}
	plan, err := d.capturePlan(display, crop, w, h)
	if err != nil {
		return hostDesktopFrame{}, err
	}
	a, err := darwinNative()
	if err != nil {
		return hostDesktopFrame{}, err
	}
	// A filter references a specific SCDisplay. Rebuild it after a failed
	// capture, even when the restored display has the same ID and geometry.
	defer func() {
		if err != nil && d.filter.ref != 0 {
			defer darwinPool()()
			d.filter.clear()
		}
	}()
	if err := a.captureReady(); err != nil {
		return hostDesktopFrame{}, err
	}
	monitor, err := a.captureDisplay(display)
	if err != nil {
		return hostDesktopFrame{}, err
	}
	ref, err := d.captureMonitor(ctx, a, monitor, plan)
	if err != nil {
		if ctx.Err() != nil {
			return hostDesktopFrame{}, ctx.Err()
		}
		if denied := a.captureReady(); denied != nil {
			return hostDesktopFrame{}, denied
		}
		return hostDesktopFrame{}, err
	}
	defer a.CFRelease(ref)
	return d.finishCapture(ctx, a, ref, monitor, plan, format, quality, previous)
}

func (d *hostDarwinDriver) finishCapture(ctx context.Context, a *darwinAPI, ref uintptr, monitor darwinMonitor, plan darwinCapturePlan, format string, quality int, previous *uint64) (hostDesktopFrame, error) {
	if d.strictFrame && (a.CGImageGetWidth(ref) != uintptr(plan.width) || a.CGImageGetHeight(ref) != uintptr(plan.height)) {
		return hostDesktopFrame{}, errDesktopDisplayChanged
	}
	if err := a.captureReady(); err != nil {
		return hostDesktopFrame{}, err
	}
	frame, err := a.encodeScreenshot(ref, plan, format, quality, previous)
	if ctx.Err() != nil {
		return hostDesktopFrame{}, ctx.Err()
	}
	// Encoding a Retina PNG can outlive a session lock or revocation.
	if denied := a.captureReady(); denied != nil {
		return hostDesktopFrame{}, denied
	}
	if _, err := a.captureDisplay(monitor.DesktopDisplay); err != nil {
		return hostDesktopFrame{}, err
	}
	return frame, err
}

func (d *hostDarwinDriver) captureMonitor(ctx context.Context, a *darwinAPI, monitor darwinMonitor, plan darwinCapturePlan) (uintptr, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer darwinPool()()
	if err := d.filter.prepare(ctx, monitor); err != nil {
		return 0, err
	}
	config, err := plan.configuration()
	if err != nil {
		return 0, err
	}
	defer config.Send(objc.RegisterName("release"))
	if err := a.captureReady(); err != nil {
		return 0, err
	}
	ref, err := darwinScreenshotResult(ctx, a.CFRetain, func(callback objc.Block) {
		objc.ID(objc.GetClass("SCScreenshotManager")).Send(objc.RegisterName("captureImageWithFilter:configuration:completionHandler:"), d.filter.ref, config, callback)
	})
	if err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		a.CFRelease(ref)
		return 0, err
	}
	return ref, nil
}

var darwinFrameSeed = maphash.MakeSeed()

func (a *darwinAPI) encodeScreenshot(ref uintptr, plan darwinCapturePlan, format string, quality int, previous *uint64) (hostDesktopFrame, error) {
	if a.CGImageGetWidth(ref) == 0 || a.CGImageGetHeight(ref) == 0 {
		return hostDesktopFrame{}, errors.New("empty macOS desktop image")
	}
	// Render into a tightly packed sRGB RGBA bitmap. Quartz handles native
	// byte order, row padding, wide-gamut displays and rounded output sizes.
	space := a.CGColorSpaceCreateWithName(a.srgb)
	if space == 0 {
		return hostDesktopFrame{}, errors.New("macOS sRGB color space is unavailable")
	}
	defer a.CFRelease(space)
	w, h := plan.width, plan.height
	const rgba = 1 | 4<<12 // kCGImageAlphaPremultipliedLast | kCGImageByteOrder32Big
	bitmap := a.CGBitmapContextCreate(0, uintptr(w), uintptr(h), 8, uintptr(w*4), space, rgba)
	if bitmap == 0 {
		return hostDesktopFrame{}, errors.New("create macOS screenshot bitmap")
	}
	defer a.CFRelease(bitmap)
	a.CGContextDrawImage(bitmap, darwinRect{Width: float64(w), Height: float64(h)}, ref)
	data := a.CGBitmapContextGetData(bitmap)
	if data == nil {
		return hostDesktopFrame{}, errors.New("read macOS screenshot bitmap")
	}
	pixels := unsafe.Slice(data, w*h*4)
	frame := hostDesktopFrame{width: w, height: h, hash: maphash.Bytes(darwinFrameSeed, pixels)}
	if previous != nil && *previous == frame.hash {
		return frame, nil
	}
	img := &image.RGBA{Pix: pixels, Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
	var buffer bytes.Buffer
	var err error
	if format == "png" {
		err = png.Encode(&buffer, img)
		if buffer.Len() > v1.MaxScreenshotBytes {
			return hostDesktopFrame{}, errors.New("desktop screenshot exceeds 16 MiB")
		}
	} else {
		if quality == 0 {
			quality = 60
		}
		err = jpeg.Encode(&buffer, img, &jpeg.Options{Quality: clampHostInt(quality, 40, 85)})
	}
	frame.data = buffer.Bytes()
	return frame, err
}
