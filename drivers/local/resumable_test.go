package local

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
)

type canceledAfterReader struct {
	data     []byte
	sent     bool
	cancelFn context.CancelFunc
}

func (r *canceledAfterReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		n := copy(p, r.data)
		r.cancelFn()
		return n, nil
	}
	return 0, io.EOF
}

func newTestFileStream(name string, size int64, mtime time.Time, r io.Reader) *stream.FileStream {
	return &stream.FileStream{
		Obj: &model.Object{
			Name:     name,
			Size:     size,
			Modified: mtime,
		},
		Reader: r,
	}
}

func TestLocalResumableFreshAndModTime(t *testing.T) {
	root := t.TempDir()
	d := &Local{directoryMap: DirectoryMap{}}
	dstDir := &model.Object{Path: root, IsFolder: true}
	content := []byte("hello resumable world")
	mtime := time.Date(2025, 6, 15, 12, 30, 0, 0, time.UTC)
	tempName := driver.ResumableTempName("video.mp4", int64(len(content)))

	written, completed, err := d.PutResumable(
		context.Background(),
		dstDir,
		driver.ResumablePutReq{
			TempName:  tempName,
			Offset:    0,
			TotalSize: int64(len(content)),
			Overwrite: false,
		},
		newTestFileStream("video.mp4", int64(len(content)), mtime, bytes.NewReader(content)),
		nil,
	)
	if err != nil {
		t.Fatalf("PutResumable failed: %v", err)
	}
	if !completed || written != int64(len(content)) {
		t.Fatalf("got written=%d completed=%v, want %d/true", written, completed, len(content))
	}
	got, err := os.ReadFile(filepath.Join(root, "video.mp4"))
	if err != nil {
		t.Fatalf("read final file: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("got %q, want %q", got, content)
	}
	if _, err := os.Stat(filepath.Join(root, tempName)); !os.IsNotExist(err) {
		t.Fatalf("temp file should be gone after rename, got err=%v", err)
	}
	info, err := os.Stat(filepath.Join(root, "video.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(mtime) {
		t.Fatalf("modtime = %v, want %v", info.ModTime(), mtime)
	}
}

func TestLocalResumableInterruptedPreservesTempAndResumes(t *testing.T) {
	root := t.TempDir()
	d := &Local{directoryMap: DirectoryMap{}}
	dstDir := &model.Object{Path: root, IsFolder: true}
	full := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	tempName := driver.ResumableTempName("archive.zip", int64(len(full)))
	tempPath := filepath.Join(root, tempName)
	finalPath := filepath.Join(root, "archive.zip")

	ctx, cancel := context.WithCancel(context.Background())
	partial := full[:10]
	_, completed, err := d.PutResumable(
		ctx,
		dstDir,
		driver.ResumablePutReq{
			TempName:  tempName,
			Offset:    0,
			TotalSize: int64(len(full)),
			Overwrite: false,
		},
		newTestFileStream("archive.zip", int64(len(full)), time.Now(), &canceledAfterReader{data: partial, cancelFn: cancel}),
		nil,
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if completed {
		t.Fatal("expected completed=false on interruption")
	}
	if _, err := os.Stat(finalPath); !os.IsNotExist(err) {
		t.Fatalf("final file must not exist after interruption, got err=%v", err)
	}
	size, exists, err := d.StatResumableTemp(context.Background(), dstDir, tempName)
	if err != nil || !exists || size != int64(len(partial)) {
		t.Fatalf("StatResumableTemp = (%d, %v, %v), want (%d, true, nil)", size, exists, err, len(partial))
	}

	// Resume remaining bytes
	rest := full[size:]
	written, completed, err := d.PutResumable(
		context.Background(),
		dstDir,
		driver.ResumablePutReq{
			TempName:  tempName,
			Offset:    size,
			TotalSize: int64(len(full)),
			Overwrite: false,
		},
		newTestFileStream("archive.zip", int64(len(rest)), time.Now(), bytes.NewReader(rest)),
		nil,
	)
	if err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	if !completed || written != int64(len(rest)) {
		t.Fatalf("got written=%d completed=%v, want %d/true", written, completed, len(rest))
	}
	got, err := os.ReadFile(finalPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, full) {
		t.Fatalf("final content = %q, want %q", got, full)
	}
	if _, err := os.Stat(tempPath); !os.IsNotExist(err) {
		t.Fatalf("temp file should be renamed away, got err=%v", err)
	}
}

func TestLocalResumableTruncatedStreamPreservesTemp(t *testing.T) {
	root := t.TempDir()
	d := &Local{directoryMap: DirectoryMap{}}
	dstDir := &model.Object{Path: root, IsFolder: true}
	tempName := driver.ResumableTempName("short.bin", 100)

	written, completed, err := d.PutResumable(
		context.Background(),
		dstDir,
		driver.ResumablePutReq{TempName: tempName, Offset: 0, TotalSize: 100, Overwrite: false},
		newTestFileStream("short.bin", 100, time.Now(), bytes.NewReader([]byte("partial"))),
		nil,
	)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected io.ErrUnexpectedEOF, got %v", err)
	}
	if completed || written != 7 {
		t.Fatalf("got written=%d completed=%v, want 7/false", written, completed)
	}
	size, exists, err := d.StatResumableTemp(context.Background(), dstDir, tempName)
	if err != nil || !exists || size != 7 {
		t.Fatalf("StatResumableTemp = (%d, %v, %v), want (7, true, nil)", size, exists, err)
	}
}

func TestLocalResumableMultiChunkAndOffsetMismatch(t *testing.T) {
	root := t.TempDir()
	d := &Local{directoryMap: DirectoryMap{}}
	dstDir := &model.Object{Path: root, IsFolder: true}
	full := []byte("AAAAABBBBBCCCCC")
	tempName := driver.ResumableTempName("multi.dat", int64(len(full)))
	tempPath := filepath.Join(root, tempName)
	finalPath := filepath.Join(root, "multi.dat")

	for i, chunk := range [][]byte{full[:5], full[5:10], full[10:]} {
		offset := int64(i * 5)
		written, completed, err := d.PutResumable(
			context.Background(),
			dstDir,
			driver.ResumablePutReq{TempName: tempName, Offset: offset, TotalSize: int64(len(full)), Overwrite: false},
			newTestFileStream("multi.dat", int64(len(chunk)), time.Now(), bytes.NewReader(chunk)),
			nil,
		)
		if err != nil {
			t.Fatalf("chunk %d failed: %v", i, err)
		}
		if written != int64(len(chunk)) {
			t.Fatalf("chunk %d written=%d, want %d", i, written, len(chunk))
		}
		wantComplete := i == 2
		if completed != wantComplete {
			t.Fatalf("chunk %d completed=%v, want %v", i, completed, wantComplete)
		}
		if !wantComplete {
			if _, err := os.Stat(tempPath); err != nil {
				t.Fatalf("chunk %d temp missing: %v", i, err)
			}
			if _, err := os.Stat(finalPath); !os.IsNotExist(err) {
				t.Fatalf("chunk %d final should not exist yet", i)
			}
			// Check offset mismatch error
			if _, _, merr := d.PutResumable(
				context.Background(),
				dstDir,
				driver.ResumablePutReq{TempName: tempName, Offset: offset + 1, TotalSize: int64(len(full)), Overwrite: false},
				newTestFileStream("multi.dat", 1, time.Now(), bytes.NewReader([]byte("X"))),
				nil,
			); !errors.Is(merr, errs.ResumableOffsetMismatch) {
				t.Fatalf("expected ResumableOffsetMismatch, got %v", merr)
			}
		}
	}

	got, err := os.ReadFile(finalPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, full) {
		t.Fatalf("got %q, want %q", got, full)
	}
}

func TestLocalResumableOverwriteSemantics(t *testing.T) {
	root := t.TempDir()
	d := &Local{directoryMap: DirectoryMap{}}
	dstDir := &model.Object{Path: root, IsFolder: true}
	finalPath := filepath.Join(root, "doc.txt")
	if err := os.WriteFile(finalPath, []byte("old-data"), 0o666); err != nil {
		t.Fatal(err)
	}
	newData := []byte("new-content!")
	tempName := driver.ResumableTempName("doc.txt", int64(len(newData)))

	// Overwrite=false should reject on finalize
	_, completed, err := d.PutResumable(
		context.Background(),
		dstDir,
		driver.ResumablePutReq{TempName: tempName, Offset: 0, TotalSize: int64(len(newData)), Overwrite: false},
		newTestFileStream("doc.txt", int64(len(newData)), time.Now(), bytes.NewReader(newData)),
		nil,
	)
	if !errors.Is(err, errs.ObjectAlreadyExists) || completed {
		t.Fatalf("expected ObjectAlreadyExists/false, got %v/%v", err, completed)
	}
	got, _ := os.ReadFile(finalPath)
	if string(got) != "old-data" {
		t.Fatalf("existing file was modified: %q", got)
	}

	// Overwrite=true leaves existing file intact during partial write, replaces on completion
	_, completed, err = d.PutResumable(
		context.Background(),
		dstDir,
		driver.ResumablePutReq{TempName: tempName, Offset: 0, TotalSize: int64(len(newData)), Overwrite: true},
		newTestFileStream("doc.txt", 4, time.Now(), bytes.NewReader(newData[:4])),
		nil,
	)
	if err != nil || completed {
		t.Fatalf("partial overwrite failed: err=%v completed=%v", err, completed)
	}
	got, _ = os.ReadFile(finalPath)
	if string(got) != "old-data" {
		t.Fatalf("existing file changed before completion: %q", got)
	}
	_, completed, err = d.PutResumable(
		context.Background(),
		dstDir,
		driver.ResumablePutReq{TempName: tempName, Offset: 4, TotalSize: int64(len(newData)), Overwrite: true},
		newTestFileStream("doc.txt", int64(len(newData)-4), time.Now(), bytes.NewReader(newData[4:])),
		nil,
	)
	if err != nil || !completed {
		t.Fatalf("final overwrite failed: err=%v completed=%v", err, completed)
	}
	got, _ = os.ReadFile(finalPath)
	if !bytes.Equal(got, newData) {
		t.Fatalf("got %q, want %q", got, newData)
	}
}

func TestLocalResumableVerifySha256(t *testing.T) {
	root := t.TempDir()
	d := &Local{directoryMap: DirectoryMap{}}
	dstDir := &model.Object{Path: root, IsFolder: true}
	data := []byte("verify-this-payload-sha256")
	sum := sha256.Sum256(data)
	goodHex := hex.EncodeToString(sum[:])
	badHex := "0000000000000000000000000000000000000000000000000000000000000000"
	tempName := driver.ResumableTempName("verified.bin", int64(len(data)))
	tempPath := filepath.Join(root, tempName)
	finalPath := filepath.Join(root, "verified.bin")

	// Mismatch must delete temp file and return ErrHashMismatch
	_, completed, err := d.PutResumable(
		context.Background(),
		dstDir,
		driver.ResumablePutReq{
			TempName:     tempName,
			Offset:       0,
			TotalSize:    int64(len(data)),
			Overwrite:    false,
			VerifySha256: badHex,
		},
		newTestFileStream("verified.bin", int64(len(data)), time.Now(), bytes.NewReader(data)),
		nil,
	)
	if !errors.Is(err, errs.ErrHashMismatch) || completed {
		t.Fatalf("expected ErrHashMismatch/false, got %v/%v", err, completed)
	}
	if _, serr := os.Stat(tempPath); !os.IsNotExist(serr) {
		t.Fatalf("corrupted temp file should be deleted on hash mismatch, got %v", serr)
	}
	if _, serr := os.Stat(finalPath); !os.IsNotExist(serr) {
		t.Fatalf("final file must not exist on hash mismatch, got %v", serr)
	}

	// Match succeeds and renames
	_, completed, err = d.PutResumable(
		context.Background(),
		dstDir,
		driver.ResumablePutReq{
			TempName:     tempName,
			Offset:       0,
			TotalSize:    int64(len(data)),
			Overwrite:    false,
			VerifySha256: goodHex,
		},
		newTestFileStream("verified.bin", int64(len(data)), time.Now(), bytes.NewReader(data)),
		nil,
	)
	if err != nil || !completed {
		t.Fatalf("expected success on valid hash, got err=%v completed=%v", err, completed)
	}
	got, err := os.ReadFile(finalPath)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("final file mismatch: err=%v got=%q", err, got)
	}
}
