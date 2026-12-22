package _123

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/go-resty/resty/v2"
)

func TestRapidUploadRequiresConfirmedReuse(t *testing.T) {
	const md5 = "0123456789abcdef0123456789abcdef"
	hashes := utils.NewHashInfo(utils.MD5, md5)
	for _, tc := range []struct {
		name, reply string
		hit         bool
	}{
		{"hit", `{"code":0,"data":{"Reuse":true,"Info":{"FileId":123}}}`, true},
		{"miss", `{"code":0,"data":{"Reuse":false,"Key":"part"}}`, false},
		{"empty key", `{"code":0,"data":{}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := resty.New().SetTransport(transportFunc(func(r *http.Request) (*http.Response, error) {
				var payload struct {
					Etag, FileName  string
					Size, Duplicate int
				}
				if r.URL.String() != UploadRequest || r.Method != "POST" || json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Etag != md5 || payload.FileName != "test.bin" || payload.Size != 8192 || payload.Duplicate != 0 {
					t.Fatalf("unexpected request: %v", payload)
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Request: r, Body: io.NopCloser(strings.NewReader(tc.reply))}, nil
			}))
			d := new(Pan123)
			d.RequestClients = &model.RequestClients{RestyClient: client}
			obj, err := d.RapidUploadByHashes(t.Context(), File{FileId: 1}, &driver.SeedRapidUploadRequest{Name: "test.bin", Size: 8192, Whole: &hashes}, false)
			if tc.hit {
				if err != nil || obj.GetID() != "123" {
					t.Fatalf("hit: %v %v", obj, err)
				}
			} else if !errors.Is(err, errs.ErrHashMismatch) {
				t.Fatalf("expected miss, got %v", err)
			}
		})
	}
}
