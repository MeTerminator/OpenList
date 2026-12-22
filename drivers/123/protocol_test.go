package _123

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/go-resty/resty/v2"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLoginListAndCopy(t *testing.T) {
	var loginCount int
	client := resty.New().SetTransport(transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "www.123pan.cn" || r.Header.Get("platform") != "android" || r.Header.Get("app-version") != "61" {
			t.Fatalf("unexpected request %v %s", r.URL, r.Header.Get("platform"))
		}
		var body string
		switch r.URL.Path {
		case "/b/api/user/sign_in":
			loginCount++
			var form struct {
				Passport string
				Type     int
			}
			if err := json.NewDecoder(r.Body).Decode(&form); err != nil || form.Passport != "10000" || form.Type != 1 {
				t.Fatal("bad login payload")
			}
			body = `{"code":200,"data":{"token":"abc"}}`
		case "/api/file/list/new":
			if r.URL.Query().Get("parentFileId") != "0" {
				t.Fatal("missing parent ID")
			}
			body = `{"code":2}`
			if r.Header.Get("Authorization") == "Bearer abc" {
				body = `{"code":0,"data":{"Total":1,"Next":"-1","InfoList":[{"FileId":4,"FileName":"demo"}]}}`
			}
		case "/b/api/restful/goapi/v1/file/copy/async":
			body = `{"code":0,"data":{"taskId":123}}`
		case "/b/api/restful/goapi/v1/file/copy/task":
			if r.URL.Query().Get("taskId") != "123" {
				t.Fatal("missing task ID")
			}
			body = `{"code":0,"data":{"status":2}}`
		default:
			t.Fatalf("unexpected API %v", r.URL)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}))
	d := &Pan123{Addition: Addition{Username: "10000"}}
	d.RequestClients = &model.RequestClients{RestyClient: client}
	files, err := d.getFiles(t.Context(), "0", "root")
	if err != nil || loginCount != 1 || len(files) != 1 || files[0].FileName != "demo" {
		t.Fatalf("list: %v %v", files, err)
	}
	if err := d.Copy(t.Context(), files[0], File{FileId: 8}); err != nil {
		t.Fatal(err)
	}
}
func TestDownloadURL(t *testing.T) {
	const target = "https://cdn.example.org/file?sign=foo%2Bbar"
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawURLEncoding} {
		raw := "https://web-pro2.123952.com/download-v2/?params=" + enc.EncodeToString([]byte(target))
		decoded, err := downloadTarget(raw)
		if err != nil || decoded != target {
			t.Fatalf("%s %v", decoded, err)
		}
	}
	link, err := downloadLink([]byte(`{"data":{"RedirectUrl":"https://cdn.example.org/direct"}}`))
	if err != nil || link.URL != "https://cdn.example.org/direct" {
		t.Fatalf("direct link: %v %v", link, err)
	}
	for _, raw := range []string{"file:///tmp/test", "http://localhost", "http://169.254.169.254", "http://[::1]"} {
		if validDownload(raw) {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestTrashPayload(t *testing.T) {
	d := new(Pan123)
	client := resty.New().SetTransport(transportFunc(func(r *http.Request) (*http.Response, error) {
		var body struct{ FileTrashInfoList []map[string]int }
		if r.URL.Path != "/a/api/file/trash" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body.FileTrashInfoList) != 1 || len(body.FileTrashInfoList[0]) != 1 || body.FileTrashInfoList[0]["FileId"] != 42 {
			t.Fatal("trash must send only the numeric file ID")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0}`)), Request: r}, nil
	}))
	d.RequestClients = &model.RequestClients{RestyClient: client}
	if err := d.Remove(t.Context(), File{FileId: 42, FileName: "example"}); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadDoesNotRequireRelay(t *testing.T) {
	const signed = "https://vip-download-cdn.123773.com/file?sign=abc%2Bdef&filename=test.docx"
	wrapped := "https://web-pro2.123952.com/download-v2/?params=" + base64.URLEncoding.EncodeToString([]byte(signed+"&auto_redirect=0")) + "&is_s3=0"
	for _, raw := range []string{signed, wrapped, signed + "&auto_redirect=0"} {
		body, _ := json.Marshal(map[string]any{"data": map[string]string{"DownloadUrl": raw}})
		link, err := downloadLink(body)
		if err != nil || link.URL != signed {
			t.Fatalf("expected original signed URL, got %v %v", link, err)
		}
	}
	for _, params := range []string{"invalid!", base64.StdEncoding.EncodeToString([]byte("http://127.0.0.1/private"))} {
		if _, err := downloadTarget("https://example.com/download-v2/?params=" + params); err == nil {
			t.Error("invalid targets must be rejected")
		}
	}
}
