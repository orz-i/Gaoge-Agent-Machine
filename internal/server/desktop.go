package server

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func parseDesktopElementQuery(values url.Values) (v1.DesktopElementQuery, error) {
	q := v1.DesktopElementQuery{WindowID: values.Get("windowId"), WindowTitle: values.Get("windowTitle"), Role: values.Get("role"), Name: values.Get("name"), AutomationID: values.Get("automationId")}
	for _, key := range []string{"windowId", "windowTitle", "role", "name", "automationId"} {
		if len(values[key]) > 1 {
			return q, fmt.Errorf("%s must occur once", key)
		}
	}
	if entries, exists := values["includeTree"]; exists {
		if len(entries) != 1 {
			return q, fmt.Errorf("includeTree must occur once")
		}
		switch entries[0] {
		case "true", "1":
			q.IncludeTree = true
		case "false", "0":
		default:
			return q, fmt.Errorf("includeTree must be true, 1, false or 0")
		}
	}
	for key, target := range map[string]*int{"maxDepth": &q.MaxDepth, "maxElements": &q.MaxElements} {
		if entries, exists := values[key]; exists {
			if len(entries) != 1 {
				return q, fmt.Errorf("%s must occur once", key)
			}
			number, err := strconv.Atoi(entries[0])
			if err != nil {
				return q, fmt.Errorf("invalid %s: %w", key, err)
			}
			*target = number
		}
	}
	return q, q.Validate()
}

func setDesktopScreenshotResultHeaders(w http.ResponseWriter, result v1.DesktopScreenshotResult) {
	h := w.Header()
	h.Set(v1.DesktopDisplayIDHeader, result.DisplayID)
	h.Set(v1.DesktopWidthHeader, strconv.Itoa(result.Width))
	h.Set(v1.DesktopHeightHeader, strconv.Itoa(result.Height))
	if result.DisplayWidth > 0 {
		h.Set(v1.DesktopDisplayWidthHeader, strconv.Itoa(result.DisplayWidth))
	}
	if result.DisplayHeight > 0 {
		h.Set(v1.DesktopDisplayHeightHeader, strconv.Itoa(result.DisplayHeight))
	}
	if result.ScaleFactor > 0 {
		h.Set(v1.DesktopScaleFactorHeader, strconv.FormatFloat(result.ScaleFactor, 'f', -1, 64))
	}
	if result.Region != nil {
		h.Set(v1.DesktopRegionHeader, fmt.Sprintf("%d,%d,%d,%d", result.Region.X, result.Region.Y, result.Region.Width, result.Region.Height))
	}
}
