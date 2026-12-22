package _123

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

func validDownload(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	ip := net.ParseIP(host)
	return ip == nil || (ip.IsGlobalUnicast() && !ip.IsPrivate())
}

// Use the signed CDN URL directly. The download-v2 wrapper may point at
// an unavailable relay. Avoid re-encoding the signed query string.
func downloadTarget(raw string) (string, error) {
	if !validDownload(raw) {
		return "", errors.New("invalid 123Pan download URL")
	}
	u, _ := url.Parse(raw)
	if strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/download-v2") {
		encoded := strings.TrimRight(strings.ReplaceAll(u.Query().Get("params"), " ", "+"), "=")
		encoded = strings.NewReplacer("+", "-", "/", "_").Replace(encoded)
		decoded, err := base64.RawURLEncoding.DecodeString(encoded)
		if err != nil || !validDownload(string(decoded)) {
			return "", errors.New("invalid 123Pan download parameters")
		}
		raw = string(decoded)
	}
	// auto_redirect=0 makes the CDN return JSON instead of the file.
	if strings.Contains(raw, "auto_redirect=0") {
		target, _ := url.Parse(raw)
		parts := strings.Split(target.RawQuery, "&")
		keep := parts[:0]
		for _, part := range parts {
			if part != "auto_redirect=0" {
				keep = append(keep, part)
			}
		}
		target.RawQuery = strings.Join(keep, "&")
		raw = target.String()
	}
	return raw, nil
}

func downloadLink(body []byte) (*model.Link, error) {
	var reply struct {
		Data struct {
			RedirectURL string
			Redirect    string `json:"redirect_url"`
			DownloadURL string
		}
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		return nil, err
	}
	for _, raw := range []string{reply.Data.RedirectURL, reply.Data.Redirect, reply.Data.DownloadURL} {
		if raw == "" {
			continue
		}
		target, err := downloadTarget(raw)
		if err != nil {
			return nil, err
		}
		return &model.Link{URL: target}, nil
	}
	return nil, errors.New("123Pan returned no download URL")
}
