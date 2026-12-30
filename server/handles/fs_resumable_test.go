package handles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/gin-gonic/gin"
)

type unsupportedResumableDriver struct {
	model.Storage
	addition struct{}
}

func (d *unsupportedResumableDriver) Config() driver.Config {
	return driver.Config{
		Name:        "ResumableTestUnsupported",
		LocalSort:   true,
		DefaultRoot: "/",
	}
}
func (d *unsupportedResumableDriver) GetAddition() driver.Additional { return &d.addition }
func (d *unsupportedResumableDriver) Init(context.Context) error     { return nil }
func (d *unsupportedResumableDriver) Drop(context.Context) error     { return nil }
func (d *unsupportedResumableDriver) List(context.Context, model.Obj, model.ListArgs) ([]model.Obj, error) {
	return nil, nil
}
func (d *unsupportedResumableDriver) Link(context.Context, model.Obj, model.LinkArgs) (*model.Link, error) {
	return nil, nil
}
func (d *unsupportedResumableDriver) GetRoot(context.Context) (model.Obj, error) {
	return &model.Object{Name: "root", Path: "/", IsFolder: true}, nil
}

type stubCloudDriver struct {
	model.Storage
	addition struct{}
	files    map[string][]byte
}

func (d *stubCloudDriver) Config() driver.Config {
	return driver.Config{
		Name:        "ResumableTestCloudStub",
		LocalSort:   true,
		DefaultRoot: "/",
		NoCache:     true,
	}
}
func (d *stubCloudDriver) GetAddition() driver.Additional { return &d.addition }
func (d *stubCloudDriver) Init(context.Context) error {
	d.files = make(map[string][]byte)
	return nil
}
func (d *stubCloudDriver) Drop(context.Context) error { return nil }
func (d *stubCloudDriver) List(context.Context, model.Obj, model.ListArgs) ([]model.Obj, error) {
	return nil, nil
}
func (d *stubCloudDriver) Link(context.Context, model.Obj, model.LinkArgs) (*model.Link, error) {
	return nil, nil
}
func (d *stubCloudDriver) GetRoot(context.Context) (model.Obj, error) {
	return &model.Object{Name: "root", Path: "/", IsFolder: true}, nil
}
func (d *stubCloudDriver) Put(ctx context.Context, dstDir model.Obj, file model.FileStreamer, up driver.UpdateProgress) error {
	data, err := io.ReadAll(file)
	if err != nil {
		return err
	}
	if d.files == nil {
		d.files = make(map[string][]byte)
	}
	d.files[file.GetName()] = data
	return nil
}

var lastCloudStub *stubCloudDriver

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &unsupportedResumableDriver{}
	})
	op.RegisterDriver(func() driver.Driver {
		d := &stubCloudDriver{}
		lastCloudStub = d
		return d
	})
}

func mountTestStorage(t *testing.T, driverName, addition string) string {
	t.Helper()
	mount := "/" + strings.ReplaceAll(t.Name(), "/", "_")
	storageID, err := op.CreateStorage(context.Background(), model.Storage{
		Driver:    driverName,
		MountPath: mount,
		Addition:  addition,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := op.DeleteStorageById(context.Background(), storageID); err != nil {
			t.Errorf("delete fixture storage: %v", err)
		}
	})
	return mount
}

func newResumableContext(method, target string, body []byte, headers map[string]string) (*gin.Context, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	user := &model.User{ID: 1, Username: "admin", BasePath: "/", Role: model.ADMIN}
	req = req.WithContext(context.WithValue(req.Context(), conf.UserKey, user))
	c.Request = req
	return c, rec
}

func TestFsResumableStreamEndToEnd(t *testing.T) {
	root := t.TempDir()
	addition, _ := json.Marshal(struct {
		RootFolderPath string `json:"root_folder_path"`
	}{RootFolderPath: root})
	mount := mountTestStorage(t, "Local", string(addition))

	full := []byte("hello-resumable-stream-payload-123456")
	remotePath := mount + "/movie.mp4"
	tempName := driver.ResumableTempName("movie.mp4", int64(len(full)))

	// 1. Initial probe
	c, rec := newResumableContext(http.MethodPost, "/api/fs/resumable_status", nil, map[string]string{
		"File-Path":   url.PathEscape(remotePath),
		"X-File-Size": strconv.Itoa(len(full)),
		"Overwrite":   "false",
	})
	FsResumableStatus(c)
	var statusResp common.Resp[map[string]any]
	if err := json.Unmarshal(rec.Body.Bytes(), &statusResp); err != nil {
		t.Fatal(err)
	}
	if statusResp.Code != 200 || statusResp.Data["supported"] != true || statusResp.Data["offset"] != float64(0) || statusResp.Data["temp_name"] != tempName {
		t.Fatalf("unexpected initial status: %#v", statusResp)
	}

	// 2. Upload first partial chunk via FsStream
	part1 := full[:12]
	c, rec = newResumableContext(http.MethodPut, "/api/fs/put", part1, map[string]string{
		"File-Path":       url.PathEscape(remotePath),
		"X-Resumable":     "true",
		"X-File-Size":     strconv.Itoa(len(full)),
		"X-Upload-Offset": "0",
		"Overwrite":       "false",
	})
	FsStream(c)
	var putResp common.Resp[map[string]any]
	if err := json.Unmarshal(rec.Body.Bytes(), &putResp); err != nil {
		t.Fatal(err)
	}
	if putResp.Code != 200 || putResp.Data["offset"] != float64(len(part1)) || putResp.Data["completed"] != false {
		t.Fatalf("unexpected partial put resp: %#v", putResp)
	}
	if _, err := os.Stat(filepath.Join(root, tempName)); err != nil {
		t.Fatalf("expected temp file to exist: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "movie.mp4")); !os.IsNotExist(err) {
		t.Fatalf("final file must not exist yet")
	}

	// 3. Re-probe returns exact partial offset
	c, rec = newResumableContext(http.MethodPost, "/api/fs/resumable_status", nil, map[string]string{
		"File-Path":   url.PathEscape(remotePath),
		"X-File-Size": strconv.Itoa(len(full)),
		"Overwrite":   "false",
	})
	FsResumableStatus(c)
	statusResp = common.Resp[map[string]any]{}
	if err := json.Unmarshal(rec.Body.Bytes(), &statusResp); err != nil {
		t.Fatal(err)
	}
	if statusResp.Code != 200 || statusResp.Data["offset"] != float64(len(part1)) {
		t.Fatalf("unexpected resume status: %#v", statusResp)
	}

	// 4. Append remaining bytes via FsStream
	part2 := full[len(part1):]
	c, rec = newResumableContext(http.MethodPut, "/api/fs/put", part2, map[string]string{
		"File-Path":       url.PathEscape(remotePath),
		"X-Resumable":     "true",
		"X-File-Size":     strconv.Itoa(len(full)),
		"X-Upload-Offset": strconv.Itoa(len(part1)),
		"Overwrite":       "false",
	})
	FsStream(c)
	putResp = common.Resp[map[string]any]{}
	if err := json.Unmarshal(rec.Body.Bytes(), &putResp); err != nil {
		t.Fatal(err)
	}
	if putResp.Code != 200 || putResp.Data["offset"] != float64(len(full)) || putResp.Data["completed"] != true {
		t.Fatalf("unexpected final put resp: %#v", putResp)
	}
	got, err := os.ReadFile(filepath.Join(root, "movie.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, full) {
		t.Fatalf("got %q, want %q", got, full)
	}
	if _, err := os.Stat(filepath.Join(root, tempName)); !os.IsNotExist(err) {
		t.Fatalf("temp file should be renamed away")
	}

	// 5. Overwrite=false returns 403 when target exists
	c, rec = newResumableContext(http.MethodPost, "/api/fs/resumable_status", nil, map[string]string{
		"File-Path":   url.PathEscape(remotePath),
		"X-File-Size": strconv.Itoa(len(full)),
		"Overwrite":   "false",
	})
	FsResumableStatus(c)
	var errResp common.Resp[any]
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatal(err)
	}
	if errResp.Code != 403 {
		t.Fatalf("expected 403 when file exists with Overwrite=false, got %#v", errResp)
	}
}

func TestFsResumableFormEndToEnd(t *testing.T) {
	root := t.TempDir()
	addition, _ := json.Marshal(struct {
		RootFolderPath string `json:"root_folder_path"`
	}{RootFolderPath: root})
	mount := mountTestStorage(t, "Local", string(addition))

	full := []byte("form-resumable-data-abcdef")
	remotePath := mount + "/note.txt"
	tempName := driver.ResumableTempName("note.txt", int64(len(full)))

	sendForm := func(offset int, chunk []byte) common.Resp[map[string]any] {
		t.Helper()
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		fw, err := w.CreateFormFile("file", "note.txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(chunk); err != nil {
			t.Fatal(err)
		}
		_ = w.Close()

		c, rec := newResumableContext(http.MethodPut, "/api/fs/form", buf.Bytes(), map[string]string{
			"Content-Type":    w.FormDataContentType(),
			"File-Path":       url.PathEscape(remotePath),
			"X-Resumable":     "true",
			"X-File-Size":     strconv.Itoa(len(full)),
			"X-Upload-Offset": strconv.Itoa(offset),
			"Overwrite":       "true",
		})
		FsForm(c)
		var resp common.Resp[map[string]any]
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}

	r1 := sendForm(0, full[:10])
	if r1.Code != 200 || r1.Data["offset"] != float64(10) || r1.Data["completed"] != false {
		t.Fatalf("unexpected form part1 resp: %#v", r1)
	}
	if _, err := os.Stat(filepath.Join(root, tempName)); err != nil {
		t.Fatalf("expected temp file after form part1: %v", err)
	}

	r2 := sendForm(10, full[10:])
	if r2.Code != 200 || r2.Data["offset"] != float64(len(full)) || r2.Data["completed"] != true {
		t.Fatalf("unexpected form part2 resp: %#v", r2)
	}
	got, err := os.ReadFile(filepath.Join(root, "note.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, full) {
		t.Fatalf("got %q, want %q", got, full)
	}
}

func TestFsResumableStatusUnsupportedStorage(t *testing.T) {
	mount := mountTestStorage(t, "ResumableTestUnsupported", "{}")
	c, rec := newResumableContext(http.MethodPost, "/api/fs/resumable_status", nil, map[string]string{
		"File-Path":   url.PathEscape(mount + "/file.bin"),
		"X-File-Size": "1234",
		"Overwrite":   "false",
	})
	FsResumableStatus(c)
	var resp common.Resp[map[string]any]
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Code != 200 || resp.Data["supported"] != false || resp.Data["offset"] != float64(0) {
		t.Fatalf("expected unsupported response, got %#v", resp)
	}
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestFsResumableSessionLocalTargetDirAndVerify(t *testing.T) {
	root := t.TempDir()
	addition, _ := json.Marshal(struct {
		RootFolderPath string `json:"root_folder_path"`
	}{RootFolderPath: root})
	mount := mountTestStorage(t, "Local", string(addition))

	chunk0Len := 1 << 20 // 1 MiB (minimum clamped chunk size)
	full := make([]byte, chunk0Len+128)
	for i := range full {
		full[i] = byte(i % 251)
	}
	chunk0 := full[:chunk0Len]
	chunk1 := full[chunk0Len:]
	remotePath := mount + "/big.bin"
	sessionDir := filepath.Join(root, driver.ResumableSessionDirName("big.bin"))
	fp := "fp-big-bin-v1"
	badHash := strings.Repeat("0", 64)

	// 1. Init session with verify_hash=true
	c, rec := newResumableContext(http.MethodPost, "/api/fs/resumable_session/init", nil, map[string]string{
		"File-Path":          url.PathEscape(remotePath),
		"X-File-Size":        strconv.Itoa(len(full)),
		"X-Chunk-Size":       strconv.Itoa(chunk0Len),
		"X-File-Fingerprint": fp,
		"X-Verify-Hash":      "true",
		"Overwrite":          "false",
	})
	FsResumableSessionInit(c)
	var initResp common.Resp[map[string]any]
	if err := json.Unmarshal(rec.Body.Bytes(), &initResp); err != nil {
		t.Fatal(err)
	}
	if initResp.Code != 200 ||
		initResp.Data["storage_mode"] != "target_dir" ||
		initResp.Data["verify_hash_supported"] != true ||
		initResp.Data["total_chunks"] != float64(2) ||
		initResp.Data["resumed"] != false {
		t.Fatalf("unexpected initResp: %#v", initResp)
	}
	if _, err := os.Stat(filepath.Join(sessionDir, "upload.json")); err != nil {
		t.Fatalf("expected upload.json in target dir session folder: %v", err)
	}

	// 2. Upload chunk 0 with valid SHA-256
	c, rec = newResumableContext(http.MethodPut, "/api/fs/resumable_session/chunk", chunk0, map[string]string{
		"File-Path":          url.PathEscape(remotePath),
		"X-File-Size":        strconv.Itoa(len(full)),
		"X-Chunk-Index":      "0",
		"X-File-Fingerprint": fp,
		"X-Chunk-Sha256":     sha256Hex(chunk0),
	})
	FsResumableSessionChunk(c)
	var chunkResp common.Resp[map[string]any]
	if err := json.Unmarshal(rec.Body.Bytes(), &chunkResp); err != nil {
		t.Fatal(err)
	}
	if chunkResp.Code != 200 {
		t.Fatalf("chunk 0 failed: %#v", chunkResp)
	}

	// 3. Reject chunk 1 with bad SHA-256 (422)
	c, rec = newResumableContext(http.MethodPut, "/api/fs/resumable_session/chunk", chunk1, map[string]string{
		"File-Path":          url.PathEscape(remotePath),
		"X-File-Size":        strconv.Itoa(len(full)),
		"X-Chunk-Index":      "1",
		"X-File-Fingerprint": fp,
		"X-Chunk-Sha256":     badHash,
	})
	FsResumableSessionChunk(c)
	chunkResp = common.Resp[map[string]any]{}
	if err := json.Unmarshal(rec.Body.Bytes(), &chunkResp); err != nil {
		t.Fatal(err)
	}
	if chunkResp.Code != 422 {
		t.Fatalf("expected 422 on bad chunk hash, got %#v", chunkResp)
	}

	// 4. Re-init resumes with only chunk 0 uploaded
	c, rec = newResumableContext(http.MethodPost, "/api/fs/resumable_session/init", nil, map[string]string{
		"File-Path":          url.PathEscape(remotePath),
		"X-File-Size":        strconv.Itoa(len(full)),
		"X-Chunk-Size":       strconv.Itoa(chunk0Len),
		"X-File-Fingerprint": fp,
		"X-Verify-Hash":      "true",
		"Overwrite":          "false",
	})
	FsResumableSessionInit(c)
	initResp = common.Resp[map[string]any]{}
	if err := json.Unmarshal(rec.Body.Bytes(), &initResp); err != nil {
		t.Fatal(err)
	}
	uploaded, _ := initResp.Data["uploaded_chunks"].([]any)
	if initResp.Code != 200 || initResp.Data["resumed"] != true || len(uploaded) != 1 || uploaded[0] != float64(0) {
		t.Fatalf("expected resumed with [0], got %#v", initResp)
	}

	// 5. Upload chunk 1 with valid SHA-256
	c, rec = newResumableContext(http.MethodPut, "/api/fs/resumable_session/chunk", chunk1, map[string]string{
		"File-Path":          url.PathEscape(remotePath),
		"X-File-Size":        strconv.Itoa(len(full)),
		"X-Chunk-Index":      "1",
		"X-File-Fingerprint": fp,
		"X-Chunk-Sha256":     sha256Hex(chunk1),
	})
	FsResumableSessionChunk(c)
	chunkResp = common.Resp[map[string]any]{}
	if err := json.Unmarshal(rec.Body.Bytes(), &chunkResp); err != nil {
		t.Fatal(err)
	}
	if chunkResp.Code != 200 {
		t.Fatalf("chunk 1 failed: %#v", chunkResp)
	}

	// 6. Complete with valid whole-file SHA-256 merges, renames, and removes session dir
	c, rec = newResumableContext(http.MethodPost, "/api/fs/resumable_session/complete", nil, map[string]string{
		"File-Path":          url.PathEscape(remotePath),
		"X-File-Size":        strconv.Itoa(len(full)),
		"X-File-Fingerprint": fp,
		"X-File-Sha256":      sha256Hex(full),
		"Overwrite":          "false",
	})
	FsResumableSessionComplete(c)
	var compResp common.Resp[map[string]any]
	if err := json.Unmarshal(rec.Body.Bytes(), &compResp); err != nil {
		t.Fatal(err)
	}
	if compResp.Code != 200 || compResp.Data["completed"] != true {
		t.Fatalf("complete failed: %#v", compResp)
	}
	got, err := os.ReadFile(filepath.Join(root, "big.bin"))
	if err != nil || !bytes.Equal(got, full) {
		t.Fatalf("merged file mismatch: err=%v len=%d", err, len(got))
	}
	if _, err := os.Stat(sessionDir); !os.IsNotExist(err) {
		t.Fatalf("session dir should be cleaned up after complete, got err=%v", err)
	}
}

func TestFsResumableSessionLocalBadFileHash(t *testing.T) {
	root := t.TempDir()
	addition, _ := json.Marshal(struct {
		RootFolderPath string `json:"root_folder_path"`
	}{RootFolderPath: root})
	mount := mountTestStorage(t, "Local", string(addition))

	full := []byte("bad-file-hash-verification-payload")
	remotePath := mount + "/badhash.bin"
	sessionDir := filepath.Join(root, driver.ResumableSessionDirName("badhash.bin"))
	fp := "fp-badhash"

	c, _ := newResumableContext(http.MethodPost, "/api/fs/resumable_session/init", nil, map[string]string{
		"File-Path":          url.PathEscape(remotePath),
		"X-File-Size":        strconv.Itoa(len(full)),
		"X-File-Fingerprint": fp,
		"X-Verify-Hash":      "true",
	})
	FsResumableSessionInit(c)

	c, _ = newResumableContext(http.MethodPut, "/api/fs/resumable_session/chunk", full, map[string]string{
		"File-Path":          url.PathEscape(remotePath),
		"X-File-Size":        strconv.Itoa(len(full)),
		"X-Chunk-Index":      "0",
		"X-File-Fingerprint": fp,
		"X-Chunk-Sha256":     sha256Hex(full),
	})
	FsResumableSessionChunk(c)

	c, rec := newResumableContext(http.MethodPost, "/api/fs/resumable_session/complete", nil, map[string]string{
		"File-Path":          url.PathEscape(remotePath),
		"X-File-Size":        strconv.Itoa(len(full)),
		"X-File-Fingerprint": fp,
		"X-File-Sha256":      strings.Repeat("0", 64),
	})
	FsResumableSessionComplete(c)
	var compResp common.Resp[map[string]any]
	if err := json.Unmarshal(rec.Body.Bytes(), &compResp); err != nil {
		t.Fatal(err)
	}
	if compResp.Code != 422 {
		t.Fatalf("expected 422 on bad file hash, got %#v", compResp)
	}
	if _, err := os.Stat(filepath.Join(root, "badhash.bin")); !os.IsNotExist(err) {
		t.Fatalf("final file must not exist after failed hash verification")
	}
	if _, err := os.Stat(sessionDir); !os.IsNotExist(err) {
		t.Fatalf("session dir should be cleaned up after progressive-delete hash failure")
	}
}

func TestFsResumableSessionResetsOnDifferentFile(t *testing.T) {
	root := t.TempDir()
	addition, _ := json.Marshal(struct {
		RootFolderPath string `json:"root_folder_path"`
	}{RootFolderPath: root})
	mount := mountTestStorage(t, "Local", string(addition))
	remotePath := mount + "/same.bin"

	c, _ := newResumableContext(http.MethodPost, "/api/fs/resumable_session/init", nil, map[string]string{
		"File-Path":          url.PathEscape(remotePath),
		"X-File-Size":        "1024",
		"X-File-Fingerprint": "fp-old",
	})
	FsResumableSessionInit(c)

	c, rec := newResumableContext(http.MethodPost, "/api/fs/resumable_session/init", nil, map[string]string{
		"File-Path":          url.PathEscape(remotePath),
		"X-File-Size":        "2048",
		"X-File-Fingerprint": "fp-new",
	})
	FsResumableSessionInit(c)
	var initResp common.Resp[map[string]any]
	if err := json.Unmarshal(rec.Body.Bytes(), &initResp); err != nil {
		t.Fatal(err)
	}
	if initResp.Code != 200 || initResp.Data["resumed"] != false {
		t.Fatalf("expected stale session reset (resumed=false), got %#v", initResp)
	}
}

func TestFsResumableSessionCloudLocalStaging(t *testing.T) {
	mount := mountTestStorage(t, "ResumableTestCloudStub", "{}")
	remotePath := mount + "/cloud.bin"
	full := []byte("cloud-staging-stream-content-123456")
	fp := "fp-cloud-1"

	c, rec := newResumableContext(http.MethodPost, "/api/fs/resumable_session/init", nil, map[string]string{
		"File-Path":          url.PathEscape(remotePath),
		"X-File-Size":        strconv.Itoa(len(full)),
		"X-File-Fingerprint": fp,
		"X-Verify-Hash":      "true",
	})
	FsResumableSessionInit(c)
	var initResp common.Resp[map[string]any]
	if err := json.Unmarshal(rec.Body.Bytes(), &initResp); err != nil {
		t.Fatal(err)
	}
	if initResp.Code != 200 || initResp.Data["storage_mode"] != "local_staging" || initResp.Data["verify_hash_supported"] != false {
		t.Fatalf("unexpected cloud initResp: %#v", initResp)
	}

	c, rec = newResumableContext(http.MethodPut, "/api/fs/resumable_session/chunk", full, map[string]string{
		"File-Path":          url.PathEscape(remotePath),
		"X-File-Size":        strconv.Itoa(len(full)),
		"X-Chunk-Index":      "0",
		"X-File-Fingerprint": fp,
	})
	FsResumableSessionChunk(c)
	var chunkResp common.Resp[map[string]any]
	if err := json.Unmarshal(rec.Body.Bytes(), &chunkResp); err != nil {
		t.Fatal(err)
	}
	if chunkResp.Code != 200 {
		t.Fatalf("cloud chunk 0 failed: %#v", chunkResp)
	}

	c, rec = newResumableContext(http.MethodPost, "/api/fs/resumable_session/complete", nil, map[string]string{
		"File-Path":          url.PathEscape(remotePath),
		"X-File-Size":        strconv.Itoa(len(full)),
		"X-File-Fingerprint": fp,
	})
	FsResumableSessionComplete(c)
	var compResp common.Resp[map[string]any]
	if err := json.Unmarshal(rec.Body.Bytes(), &compResp); err != nil {
		t.Fatal(err)
	}
	if compResp.Code != 200 || compResp.Data["completed"] != true {
		t.Fatalf("cloud complete failed: %#v", compResp)
	}
	if !bytes.Equal(lastCloudStub.files["cloud.bin"], full) {
		t.Fatalf("cloud stub received %q, want %q", lastCloudStub.files["cloud.bin"], full)
	}
}
