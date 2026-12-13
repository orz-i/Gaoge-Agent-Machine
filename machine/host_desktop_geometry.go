package machine

import (
	"errors"
	"math"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func hostImageBounds(width, height int) (int, int) {
	if width == 0 {
		width = 1280
	}
	if height == 0 {
		height = 800
	}
	return width, height
}

func hostFrameSize(width, height, maxWidth, maxHeight int) (int, int) {
	scale := min(1.0, float64(maxWidth)/float64(max(width, 1)), float64(maxHeight)/float64(max(height, 1)))
	return max(1, int(float64(width)*scale)), max(1, int(float64(height)*scale))
}

func validateDesktopCoordSpace(space string) error {
	switch space {
	case "", "frame", "normalized_1000", "normalized", "screen":
		return nil
	default:
		return errors.New("unsupported desktop coordSpace")
	}
}

func validateDesktopCoordValue(value float64, coordSpace string) error {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return errors.New("desktop input coordinates must be finite numbers")
	}
	switch coordSpace {
	case "normalized":
		if value < 0 || value > 1 {
			return errors.New("normalized desktop coordinates must be in 0..1")
		}
	case "normalized_1000":
		if value < 0 || value > 1000 {
			return errors.New("normalized_1000 desktop coordinates must be in 0..1000")
		}
	case "", "frame", "screen":
		if value < -100000 || value > 100000 {
			return errors.New("desktop input coordinates exceed bounds")
		}
	default:
		return errors.New("unsupported desktop coordSpace")
	}
	return nil
}

func resolveDesktopPoint(x, y float64, coordSpace string, frameW, frameH int, display v1.DesktopDisplay) (physX, physY int, err error) {
	if err := validateDesktopCoordValue(x, coordSpace); err != nil {
		return 0, 0, err
	}
	if err := validateDesktopCoordValue(y, coordSpace); err != nil {
		return 0, 0, err
	}
	switch coordSpace {
	case "", "frame":
		return display.X + hostPhysicalOffsetFloat(x, frameW, display.Width),
			display.Y + hostPhysicalOffsetFloat(y, frameH, display.Height),
			nil
	case "normalized_1000":
		maxX, maxY := max(display.Width-1, 0), max(display.Height-1, 0)
		return display.X + clampHostInt(int(math.Round(x/1000.0*float64(maxX))), 0, maxX),
			display.Y + clampHostInt(int(math.Round(y/1000.0*float64(maxY))), 0, maxY),
			nil
	case "normalized":
		maxX, maxY := max(display.Width-1, 0), max(display.Height-1, 0)
		return display.X + clampHostInt(int(math.Round(x*float64(maxX))), 0, maxX),
			display.Y + clampHostInt(int(math.Round(y*float64(maxY))), 0, maxY),
			nil
	case "screen":
		return int(math.Round(x)), int(math.Round(y)), nil
	default:
		return 0, 0, errors.New("unsupported desktop coordSpace")
	}
}

func mapDesktopPointToVirtualDesktop(x, y float64, coordSpace string, frameW, frameH int, display v1.DesktopDisplay, vx, vy, vw, vh int) (normX, normY int32, physX, physY int, err error) {
	physX, physY, err = resolveDesktopPoint(x, y, coordSpace, frameW, frameH, display)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	return hostNormalizePixel(physX, vx, vw), hostNormalizePixel(physY, vy, vh), physX, physY, nil
}

// Coordinates are relative to the most recently observed frame. The endpoints
// clamp to real pixels; negative virtual desktop origins remain signed.
func mapFramePointToVirtualDesktop(frameX, frameY, frameW, frameH int, display v1.DesktopDisplay, vx, vy, vw, vh int) (normX, normY int32, physX, physY int) {
	physX = display.X + hostPhysicalOffsetFloat(float64(frameX), frameW, display.Width)
	physY = display.Y + hostPhysicalOffsetFloat(float64(frameY), frameH, display.Height)
	return hostNormalizePixel(physX, vx, vw), hostNormalizePixel(physY, vy, vh), physX, physY
}

func desktopPointNormalized(x, y float64, coordSpace string, frameW, frameH int, display v1.DesktopDisplay) (*v1.BrowserPoint, bool) {
	if validateDesktopCoordValue(x, coordSpace) != nil || validateDesktopCoordValue(y, coordSpace) != nil {
		return nil, false
	}
	switch coordSpace {
	case "normalized":
		return &v1.BrowserPoint{X: x, Y: y}, true
	case "normalized_1000":
		return &v1.BrowserPoint{X: x / 1000.0, Y: y / 1000.0}, true
	case "", "frame":
		if frameW <= 0 || frameH <= 0 {
			return nil, false
		}
		return &v1.BrowserPoint{
			X: clampHostFloat(x/float64(frameW), 0, 1),
			Y: clampHostFloat(y/float64(frameH), 0, 1),
		}, true
	case "screen":
		return desktopScreenPointNormalized(x, y, display)
	default:
		return nil, false
	}
}

func desktopScreenPointNormalized(x, y float64, display v1.DesktopDisplay) (*v1.BrowserPoint, bool) {
	if display.Width <= 0 || display.Height <= 0 {
		return nil, false
	}
	if x < float64(display.X) || x > float64(display.X+display.Width) || y < float64(display.Y) || y > float64(display.Y+display.Height) {
		return nil, false
	}
	return &v1.BrowserPoint{
		X: clampHostFloat((x-float64(display.X))/float64(display.Width), 0, 1),
		Y: clampHostFloat((y-float64(display.Y))/float64(display.Height), 0, 1),
	}, true
}

func desktopNormBounds(bounds v1.DesktopRect, display v1.DesktopDisplay) *v1.DesktopRect {
	return desktopFrameBounds(bounds, display, 1000, 1000)
}

func desktopGestureNormBBox(bounds v1.DesktopRect, display v1.DesktopDisplay) *v1.BrowserRect {
	if display.Width <= 0 || display.Height <= 0 || bounds.Width <= 0 || bounds.Height <= 0 {
		return nil
	}
	x, y := max(bounds.X, display.X), max(bounds.Y, display.Y)
	right, bottom := min(bounds.X+bounds.Width, display.X+display.Width), min(bounds.Y+bounds.Height, display.Y+display.Height)
	if right <= x || bottom <= y {
		return nil
	}
	return &v1.BrowserRect{
		X:      float64(x-display.X) / float64(display.Width),
		Y:      float64(y-display.Y) / float64(display.Height),
		Width:  float64(right-x) / float64(display.Width),
		Height: float64(bottom-y) / float64(display.Height),
	}
}

func desktopPhysicalRegion(region v1.DesktopRect, display v1.DesktopDisplay) v1.DesktopRect {
	if display.Width <= 0 || display.Height <= 0 {
		return v1.DesktopRect{X: display.X, Y: display.Y, Width: max(display.Width, 1), Height: max(display.Height, 1)}
	}
	x0 := clampHostInt(int(math.Floor(float64(region.X)*float64(display.Width)/1000.0)), 0, display.Width-1)
	y0 := clampHostInt(int(math.Floor(float64(region.Y)*float64(display.Height)/1000.0)), 0, display.Height-1)
	x1 := clampHostInt(int(math.Ceil(float64(region.X+region.Width)*float64(display.Width)/1000.0)), x0+1, display.Width)
	y1 := clampHostInt(int(math.Ceil(float64(region.Y+region.Height)*float64(display.Height)/1000.0)), y0+1, display.Height)
	return v1.DesktopRect{X: display.X + x0, Y: display.Y + y0, Width: max(1, x1-x0), Height: max(1, y1-y0)}
}

func clipDesktopRectToDisplay(rect v1.DesktopRect, display v1.DesktopDisplay) (v1.DesktopRect, bool) {
	if display.Width <= 0 || display.Height <= 0 || rect.Width <= 0 || rect.Height <= 0 {
		return v1.DesktopRect{}, false
	}
	x0, y0 := max(rect.X, display.X), max(rect.Y, display.Y)
	x1, y1 := min(rect.X+rect.Width, display.X+display.Width), min(rect.Y+rect.Height, display.Y+display.Height)
	if x1 <= x0 || y1 <= y0 {
		return v1.DesktopRect{}, false
	}
	return v1.DesktopRect{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0}, true
}

func hostInterpolateDragPoint(startX, startY, endX, endY, step, total int) (int, int) {
	if total <= 0 {
		return endX, endY
	}
	ratio := float64(step) / float64(total)
	return startX + int(math.Round(float64(endX-startX)*ratio)),
		startY + int(math.Round(float64(endY-startY)*ratio))
}

func hostPhysicalOffsetFloat(point float64, frameSpan, physicalSpan int) int {
	clamped := clampHostFloat(point, 0, float64(max(frameSpan, 0)))
	value := int(math.Round(clamped * float64(physicalSpan) / float64(max(frameSpan, 1))))
	return clampHostInt(value, 0, max(physicalSpan-1, 0))
}

func clampHostInt(value, low, high int) int { return min(max(value, low), max(low, high)) }

func clampHostFloat(value, low, high float64) float64 { return min(max(value, low), max(low, high)) }

func hostNormalizePixel(point, origin, span int) int32 {
	value := ((2*(int64(point)-int64(origin)) + 1) * 65536) / (2 * int64(max(span, 1)))
	return int32(min(max(value, 0), 65535))
}
