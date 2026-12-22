package base

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

func TestStorageProxyIsolation(t *testing.T) {
	for _, name := range []string{"one", "two"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Host != "127.0.0.1:1" {
					t.Errorf("unexpected request %v", r.URL)
				}
				fmt.Fprint(w, name)
			}))
			defer srv.Close()
			s := &model.Storage{RequestProxy: srv.URL}
			if err := ConfigureProxy(s); err != nil {
				t.Fatal(err)
			}
			clients := For(s)
			for _, c := range []*http.Client{clients.HttpClient, clients.RestyClient.GetClient(), clients.NoRedirectClient.GetClient(), NewRestyClientFor(s).GetClient()} {
				resp, err := c.Get("http://127.0.0.1:1/list")
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil || string(data) != name {
					t.Fatalf("proxy returned %q %v", data, err)
				}
			}
			s.RequestProxy = ""
			if err := ConfigureProxy(s); err != nil || For(s).RestyClient != RestyClient || s.ProxyTransport() != nil {
				t.Fatal("failed to reset proxy")
			}
		})
	}
}

func TestValidateProxy(t *testing.T) {
	for _, s := range []string{"", "http://localhost:7890", "https://user:pass@example.org", "socks5://[::1]:1080", "socks5h://test:8080"} {
		if err := ValidateProxy(s); err != nil {
			t.Error(err)
		}
	}
	for _, s := range []string{"localhost:8080", "ftp://example.org", "http:///path", "http://example.org:65536", "https://proxy/foo", "socks5://proxy:0"} {
		if ValidateProxy(s) == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestConnectTunnel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Host != "example.org:22" {
			t.Error("incorrect tunnel request")
		}
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		fmt.Fprint(buf, "HTTP/1.1 200 OK\r\n\r\nhello")
		buf.Flush()
	}))
	defer srv.Close()
	conn, err := DialStorage(t.Context(), srv.URL, "example.org:22")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	data, err := io.ReadAll(conn)
	if err != nil || string(data) != "hello" {
		t.Fatalf("greeting: %s %v", data, err)
	}
}
