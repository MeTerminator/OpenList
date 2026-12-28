package handles

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestArchiveResponses(t *testing.T) {
	for _, tc := range []struct {
		method, requested          string
		status                     int
		contentRange, body, length string
	}{
		{"GET", "", 200, "", "0123456789", "10"},
		{"GET", "bytes=2-5", 206, "bytes 2-5/10", "2345", "4"},
		{"GET", "bytes=7-", 206, "bytes 7-9/10", "789", "3"},
		{"GET", "bytes=-2", 206, "bytes 8-9/10", "89", "2"},
		{"GET", "bytes=8-20", 206, "bytes 8-9/10", "89", "2"},
		{"GET", "bytes=10-", 416, "bytes */10", "", ""},
		{"GET", "bytes=oops", 416, "bytes */10", "", ""},
		{"GET", "bytes=0-1,5-7", 200, "", "0123456789", "10"},
		{"HEAD", "", 200, "", "", "10"},
	} {
		t.Run(tc.method+tc.requested, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(tc.method, "/ae/test.zip", nil)
			c.Request.Header.Set("Range", tc.requested)
			r := strings.NewReader("0123456789")
			proxyInternalExtract(c, io.NopCloser(r), 10, "clip.mp4")
			c.Writer.WriteHeaderNow()
			if w.Code != tc.status || w.Body.String() != tc.body || w.Header().Get("Content-Range") != tc.contentRange || w.Header().Get("Content-Length") != tc.length || w.Header().Get("Accept-Ranges") != "bytes" {
				t.Fatalf("got %d %v %q", w.Code, w.Header(), w.Body.String())
			}
			if tc.method == "HEAD" && r.Len() != 10 {
				t.Fatal("HEAD consumed the entry")
			}
		})
	}
}

func TestArchiveAbandonedSeek(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Request = httptest.NewRequestWithContext(ctx, "GET", "/ae/test.zip", nil)
	c.Request.Header.Set("Range", "bytes=8-")
	r := strings.NewReader("0123456789")
	proxyInternalExtract(c, io.NopCloser(r), 10, "clip.mp4")
	if r.Len() != 10 {
		t.Fatal("cancelled request still decompressed the prefix")
	}
}
