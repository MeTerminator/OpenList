package _123

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

var href = regexp.MustCompile(`(?i)href\s*=\s*['"]([^'"]+)['"]`)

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

func downloadTarget(raw string) (string, string, error) {
	if !validDownload(raw) {
		return "", "", errors.New("invalid 123Pan download URL")
	}
	u, _ := url.Parse(raw)
	target := raw
	if encoded := u.Query().Get("params"); encoded != "" {
		encoded = strings.TrimRight(strings.ReplaceAll(encoded, " ", "+"), "=")
		for _, enc := range []*base64.Encoding{base64.RawURLEncoding, base64.RawStdEncoding} {
			if b, err := enc.DecodeString(encoded); err == nil && validDownload(string(b)) {
				target = string(b)
				break
			}
		}
		if target == raw {
			return "", "", errors.New("invalid 123Pan download parameters")
		}
	}
	inner, _ := url.Parse(target)
	if !inner.Query().Has("auto_redirect") {
		if inner.RawQuery != "" {
			inner.RawQuery += "&"
		}
		inner.RawQuery += "auto_redirect=0"
	}
	return "https://web-pro2.123952.com/download-v2/?params=" + base64.URLEncoding.EncodeToString([]byte(inner.String())) + "&is_s3=0", target, nil
}

func (d *Pan123) downloadLink(ctx context.Context, body []byte) (*model.Link, error) {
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
	for _, raw := range []string{reply.Data.RedirectURL, reply.Data.Redirect} {
		if raw != "" {
			if !validDownload(raw) {
				return nil, errors.New("invalid 123Pan redirect")
			}
			return &model.Link{URL: raw}, nil
		}
	}
	endpoint, target, err := downloadTarget(reply.Data.DownloadURL)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := base.For(d).NoRedirectClient.R().SetContext(ctx).SetDoNotParseResponse(true).Get(endpoint)
	if err != nil {
		return nil, err
	}
	defer res.RawBody().Close()
	location := res.Header().Get("Location")
	if res.IsSuccess() {
		data, err := io.ReadAll(io.LimitReader(res.RawBody(), 64<<10))
		if err != nil {
			return nil, err
		}
		var info struct {
			Data struct {
				Redirect string `json:"redirect_url"`
			}
		}
		if json.Unmarshal(data, &info) == nil {
			location = info.Data.Redirect
		} else if match := href.FindSubmatch(data); len(match) > 0 {
			location = html.UnescapeString(string(match[1]))
		}
	}
	if location != "" {
		if !validDownload(location) {
			return nil, errors.New("invalid 123Pan redirect")
		}
		target = location
	}
	return &model.Link{URL: target}, nil
}
