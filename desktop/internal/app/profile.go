// Package app owns the workbench's connection lifecycle and presentation data.
// It has no dependency on MyGo or on GAM's host runtime.
package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

type EndpointKind string

const (
	LocalEndpoint  EndpointKind = "local"
	RemoteEndpoint EndpointKind = "remote"
)

// Profile is session-only. Its secret cannot be serialized or formatted by
// callers. Discovery reads only private local management state; tunnel
// configuration and tunnel credentials are never read.
type Profile struct {
	info  ProfileInfo
	token string
}

// ProfileInfo is the only profile data allowed across the UI boundary.
type ProfileInfo struct {
	Name     string       `json:"name"`
	Endpoint string       `json:"endpoint"`
	Kind     EndpointKind `json:"kind"`
}

func NewProfile(name, endpoint, token string) (Profile, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 80 || strings.ContainsFunc(name, unicode.IsControl) {
		return Profile{}, errors.New("连接名称须为 1–80 个可见字符")
	}
	u, kind, err := parseProfileEndpoint(endpoint)
	if err != nil {
		return Profile{}, err
	}
	// RFC 6750 b64token; reject header injection and accidental pasted whitespace.
	if token == "" || len(token) > 8192 || !validToken(token) {
		return Profile{}, errors.New("请输入有效的 Bearer 令牌（不含空白或 Bearer 前缀）")
	}
	if strings.Contains(name, token) || strings.Contains(endpoint, token) {
		return Profile{}, errors.New("连接名称与地址不可包含令牌")
	}
	return Profile{info: ProfileInfo{Name: name, Endpoint: strings.TrimSuffix(u.String(), "/"), Kind: kind}, token: token}, nil
}

func parseProfileEndpoint(endpoint string) (*url.URL, EndpointKind, error) {
	u, err := url.Parse(endpoint)
	if err != nil || len(endpoint) > 2048 {
		return nil, "", errors.New("请输入有效的 API 基础地址")
	}
	if err := validateEndpointAddress(u, endpoint); err != nil {
		return nil, "", err
	}
	if strings.HasSuffix(u.Host, ":") {
		return nil, "", errors.New("API 端口须为 1–65535")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, "", errors.New("API 端口须为 1–65535")
		}
	}
	kind := RemoteEndpoint
	if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsLoopback() {
		kind = LocalEndpoint
	}
	if u.Scheme != "https" && (u.Scheme != "http" || kind != LocalEndpoint) {
		return nil, "", errors.New("HTTP 仅允许回环 IP；远程端点必须使用 HTTPS")
	}
	return u, kind, nil
}

func validateEndpointAddress(u *url.URL, endpoint string) error {
	if u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(endpoint, "#") || (u.Path != "" && u.Path != "/") || u.RawPath != "" {
		return errors.New("API 地址只能包含 HTTP(S) 协议、主机与端口")
	}
	return nil
}

func validToken(token string) bool {
	padding := false
	for i, c := range token {
		if c == '=' && i > 0 {
			padding = true
			continue
		}
		valid := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-._~+/", c)
		if padding || !valid {
			return false
		}
	}
	return true
}

func (p Profile) Info() ProfileInfo { return p.info }

func (p Profile) String() string {
	return fmt.Sprintf("Profile{%s %s token:[REDACTED]}", p.info.Name, p.info.Endpoint)
}

func (p Profile) GoString() string { return p.String() }

func (p Profile) MarshalJSON() ([]byte, error) { return json.Marshal(p.info) }

func (p Profile) redact(text string) string {
	if p.token != "" {
		text = strings.ReplaceAll(text, p.token, "[REDACTED]")
	}
	return text
}
