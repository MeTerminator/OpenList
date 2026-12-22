package base

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/net"
	"github.com/go-resty/resty/v2"
)

type StorageProvider interface{ GetStorage() *model.Storage }

func ValidateProxy(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	invalid := errors.New("invalid request proxy: expected http, https, socks5 or socks5h URL with host and optional port")
	if err != nil || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return invalid
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return invalid
	}
	if u.Port() != "" {
		p, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || p == 0 {
			return invalid
		}
	}
	return nil
}

// ConfigureProxy builds private connection pools before publishing a mount.
func ConfigureProxy(s *model.Storage) error {
	s.RequestClients = nil
	if s.RequestProxy == "" {
		return nil
	}
	if err := ValidateProxy(s.RequestProxy); err != nil {
		return err
	}
	u, _ := url.Parse(s.RequestProxy)
	c := net.NewHttpClientWithProxy(u)
	s.RequestClients = &model.RequestClients{
		HttpClient:       c,
		RestyClient:      NewRestyClient().SetProxy(s.RequestProxy),
		NoRedirectClient: newNoRedirectClient().SetProxy(s.RequestProxy),
	}
	return nil
}

func For(d StorageProvider) model.RequestClients {
	if clients := d.GetStorage().RequestClients; clients != nil {
		return *clients
	}
	return model.RequestClients{HttpClient: HttpClient, RestyClient: RestyClient, NoRedirectClient: NoRedirectClient}
}

func NewRestyClientFor(d StorageProvider) *resty.Client {
	c := NewRestyClient()
	if proxy := d.GetStorage().RequestProxy; proxy != "" {
		c.SetProxy(proxy)
	}
	return c
}

// DefaultHTTPFor preserves the default transport for drivers using the standard library.
func DefaultHTTPFor(d StorageProvider) *http.Client {
	if clients := d.GetStorage().RequestClients; clients != nil {
		return clients.HttpClient
	}
	return http.DefaultClient
}
