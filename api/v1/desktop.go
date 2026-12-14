package v1

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// MaxScreenshotBytes bounds the PNG body of browser and desktop HTTP responses.
const MaxScreenshotBytes = 16 << 20

// DesktopElementQuery holds snapshot URL parameters for one desktop window.
// Zero limits use depth 6 and 120 elements. The hard limits are 12 and 300.
type DesktopElementQuery struct {
	IncludeTree                                     bool
	WindowID, WindowTitle, Role, Name, AutomationID string
	MaxDepth, MaxElements                           int
}

// WantsElements reports whether the snapshot needs an accessibility query.
func (q DesktopElementQuery) WantsElements() bool {
	return q.IncludeTree || q.WindowID != "" || q.WindowTitle != "" || q.Role != "" ||
		q.Name != "" || q.AutomationID != "" || q.MaxDepth > 0 || q.MaxElements > 0
}

// Validate rejects invalid input before any platform calls or defaulting.
func (q DesktopElementQuery) Validate() error {
	for _, field := range []struct {
		value string
		limit int
	}{
		{q.WindowID, 128}, {q.WindowTitle, 1024}, {q.Role, 64}, {q.Name, 1024}, {q.AutomationID, 1024},
	} {
		if !utf8.ValidString(field.value) || len(field.value) > field.limit || strings.ContainsRune(field.value, 0) {
			return errors.New("desktop element filter exceeds bounds or contains invalid text")
		}
	}
	if q.MaxDepth < 0 || q.MaxDepth > 12 || q.MaxElements < 0 || q.MaxElements > 300 {
		return errors.New("desktop element limits must be depth 0..12 and elements 0..300")
	}
	return nil
}

// WithDefaults fills omitted limits after the caller has checked WantsElements.
func (q DesktopElementQuery) WithDefaults() DesktopElementQuery {
	if q.MaxDepth == 0 {
		q.MaxDepth = 6
	}
	if q.MaxElements == 0 {
		q.MaxElements = 120
	}
	return q
}

// DesktopScreenshotOptions holds the URL parameters for a desktop screenshot.
type DesktopScreenshotOptions struct {
	DisplayID string
	MaxWidth  int          // 320..3840, or 0 for the session maximum
	MaxHeight int          // 240..2160, or 0 for the session maximum
	Region    *DesktopRect // optional normalized 0..1000 crop on the target display
}

// Validate checks the requested size and normalized crop.
func (o DesktopScreenshotOptions) Validate() error {
	if o.MaxWidth != 0 && (o.MaxWidth < 320 || o.MaxWidth > 3840) {
		return errors.New("desktop screenshot maxWidth must be 0 or 320..3840")
	}
	if o.MaxHeight != 0 && (o.MaxHeight < 240 || o.MaxHeight > 2160) {
		return errors.New("desktop screenshot maxHeight must be 0 or 240..2160")
	}
	if r := o.Region; r != nil {
		if r.X < 0 || r.Y < 0 || r.Width <= 0 || r.Height <= 0 || r.X+r.Width > 1000 || r.Y+r.Height > 1000 {
			return errors.New("desktop screenshot region must be inside 0..1000 with positive size")
		}
	}
	return nil
}

// DesktopScreenshotResult combines the PNG body with metadata from HTTP headers.
type DesktopScreenshotResult struct {
	PNG           []byte
	ObservationID string
	Width         int
	Height        int
	DisplayID     string
	DisplayWidth  int
	DisplayHeight int
	ScaleFactor   float64
	Region        *DesktopRect
}
