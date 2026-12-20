package client

import (
	"net/url"
	"strconv"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func clearDesktopPasswords(elements []v1.DesktopUIElement) {
	for i := range elements {
		if elements[i].Password {
			elements[i].Value = ""
		}
	}
}

func desktopSnapshotPath(mid, id string, query v1.DesktopElementQuery) string {
	values := url.Values{}
	if query.IncludeTree {
		values.Set("includeTree", "true")
	}
	for key, value := range map[string]string{
		"windowId": query.WindowID, "windowTitle": query.WindowTitle, "role": query.Role,
		"name": query.Name, "automationId": query.AutomationID,
	} {
		if value != "" {
			values.Set(key, value)
		}
	}
	if query.MaxDepth != 0 {
		values.Set("maxDepth", strconv.Itoa(query.MaxDepth))
	}
	if query.MaxElements != 0 {
		values.Set("maxElements", strconv.Itoa(query.MaxElements))
	}
	path := desktopPath(mid, id) + "/snapshot"
	if len(values) != 0 {
		path += "?" + values.Encode()
	}
	return path
}
