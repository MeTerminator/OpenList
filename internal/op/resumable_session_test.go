package op

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
)

type spySessionFS struct {
	root   string
	events []string
}

func (s *spySessionFS) full(rel string) string {
	return filepath.Join(s.root, filepath.FromSlash(rel))
}
func (s *spySessionFS) MkdirAll(ctx context.Context, relDir string) error {
	return os.MkdirAll(s.full(relDir), 0o755)
}
func (s *spySessionFS) ReadFile(ctx context.Context, relPath string) ([]byte, error) {
	return os.ReadFile(s.full(relPath))
}
func (s *spySessionFS) WriteFile(ctx context.Context, relPath string, data []byte) error {
	return os.WriteFile(s.full(relPath), data, 0o644)
}
func (s *spySessionFS) WriteStream(ctx context.Context, relPath string, r io.Reader, size int64) (int64, error) {
	return 0, nil
}
func (s *spySessionFS) Open(ctx context.Context, relPath string) (io.ReadCloser, error) {
	s.events = append(s.events, "open:"+filepath.Base(relPath))
	return os.Open(s.full(relPath))
}
func (s *spySessionFS) StatSize(ctx context.Context, relPath string) (int64, bool, error) {
	info, err := os.Stat(s.full(relPath))
	if err != nil {
		return 0, false, nil
	}
	return info.Size(), true, nil
}
func (s *spySessionFS) RemoveAll(ctx context.Context, relPath string) error {
	s.events = append(s.events, "remove:"+filepath.Base(relPath))
	return os.RemoveAll(s.full(relPath))
}
func (s *spySessionFS) FinalizeFromTemp(ctx context.Context, tempRelPath, finalName string, mtime time.Time, overwrite bool) error {
	return nil
}

func TestMultiChunkReaderDeletesEachChunkProgressively(t *testing.T) {
	root := t.TempDir()
	sessionDir := driver.ResumableSessionDirName("merge.bin")
	if err := os.MkdirAll(filepath.Join(root, sessionDir), 0o755); err != nil {
		t.Fatal(err)
	}
	c0 := bytes.Repeat([]byte("A"), 12)
	c1 := bytes.Repeat([]byte("B"), 10)
	c2 := bytes.Repeat([]byte("C"), 8)
	for i, data := range [][]byte{c0, c1, c2} {
		rel := resumableChunkRelPath(sessionDir, i)
		if err := os.WriteFile(filepath.Join(root, rel), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	spy := &spySessionFS{root: root}
	mr := &multiChunkReader{
		ctx:              context.Background(),
		sfs:              spy,
		sessionDir:       sessionDir,
		total:            3,
		deleteAfterWrite: true,
		pendingDeleteIdx: -1,
	}
	var out bytes.Buffer
	buf := make([]byte, 16)
	if _, err := io.CopyBuffer(&out, mr, buf); err != nil {
		t.Fatal(err)
	}
	mr.flushPendingDelete()

	want := append(append(c0, c1...), c2...)
	if !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("merged bytes mismatch: got len=%d want len=%d", out.Len(), len(want))
	}

	idxOf := func(ev string) int {
		for i, e := range spy.events {
			if e == ev {
				return i
			}
		}
		return -1
	}
	rem0 := idxOf("remove:chunk_000000")
	open1 := idxOf("open:chunk_000001")
	rem1 := idxOf("remove:chunk_000001")
	open2 := idxOf("open:chunk_000002")
	rem2 := idxOf("remove:chunk_000002")
	if !(rem0 >= 0 && open1 > rem0 && rem1 > open1 && open2 > rem1 && rem2 > open2) {
		t.Fatalf("expected progressive delete order, got events: %v", spy.events)
	}
}
