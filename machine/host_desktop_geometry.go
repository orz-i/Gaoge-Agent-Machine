package machine

import (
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

// Coordinates are relative to the most recently observed frame. The endpoints
// clamp to real pixels; negative virtual desktop origins remain signed.
func mapFramePointToVirtualDesktop(frameX, frameY, frameW, frameH int, display v1.DesktopDisplay, vx, vy, vw, vh int) (normX, normY int32, physX, physY int) {
	physX = display.X + hostPhysicalOffset(frameX, frameW, display.Width)
	physY = display.Y + hostPhysicalOffset(frameY, frameH, display.Height)
	return hostNormalizePixel(physX, vx, vw), hostNormalizePixel(physY, vy, vh), physX, physY
}

func hostPhysicalOffset(point, frameSpan, physicalSpan int) int {
	value := int(math.Round(float64(clampHostInt(point, 0, frameSpan)) * float64(physicalSpan) / float64(max(frameSpan, 1))))
	return clampHostInt(value, 0, max(physicalSpan-1, 0))
}

func clampHostInt(value, low, high int) int { return min(max(value, low), max(low, high)) }

func hostNormalizePixel(point, origin, span int) int32 {
	value := ((2*(int64(point)-int64(origin)) + 1) * 65536) / (2 * int64(max(span, 1)))
	return int32(min(max(value, 0), 65535))
}
