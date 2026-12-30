package op

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	stdpath "path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/pkg/errors"
)

const (
	ResumableSessionMinChunkSize     int64 = 1 << 20    // 1 MiB
	ResumableSessionDefaultChunkSize int64 = 20 << 20   // 20 MiB
	ResumableSessionMaxChunkSize     int64 = 1024 << 20 // 1 GiB
	resumableSessionMetaFile               = "upload.json"
	resumableSessionVersion                = 1
)

type ResumableChunkMeta struct {
	Index  int    `json:"index"`
	Size   int64  `json:"size"`
	Sha256 string `json:"sha256,omitempty"`
}

type ResumableSessionMeta struct {
	Version     int                        `json:"version"`
	FileName    string                     `json:"file_name"`
	FileSize    int64                      `json:"file_size"`
	ChunkSize   int64                      `json:"chunk_size"`
	TotalChunks int                        `json:"total_chunks"`
	Fingerprint string                     `json:"fingerprint"`
	VerifyHash  bool                       `json:"verify_hash"`
	Chunks      map[int]ResumableChunkMeta `json:"chunks"`
	CreatedAt   int64                      `json:"created_at"`
	UpdatedAt   int64                      `json:"updated_at"`
}

type ResumableSessionInitResp struct {
	StorageMode         string `json:"storage_mode"`
	ChunkSize           int64  `json:"chunk_size"`
	TotalChunks         int    `json:"total_chunks"`
	UploadedChunks      []int  `json:"uploaded_chunks"`
	VerifyHashSupported bool   `json:"verify_hash_supported"`
	Resumed             bool   `json:"resumed"`
	SessionDir          string `json:"session_dir"`
}

var resumableSessionLocks sync.Map

func lockResumableSession(key string) func() {
	muAny, _ := resumableSessionLocks.LoadOrStore(key, &sync.Mutex{})
	mu := muAny.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func clampResumableChunkSize(requested int64) int64 {
	if requested <= 0 {
		return ResumableSessionDefaultChunkSize
	}
	if requested < ResumableSessionMinChunkSize {
		return ResumableSessionMinChunkSize
	}
	if requested > ResumableSessionMaxChunkSize {
		return ResumableSessionMaxChunkSize
	}
	return requested
}

func resumableChunkRelPath(sessionDir string, index int) string {
	return stdpath.Join(sessionDir, fmt.Sprintf("chunk_%06d", index))
}

func resumableMetaRelPath(sessionDir string) string {
	return stdpath.Join(sessionDir, resumableSessionMetaFile)
}

func expectedSessionChunkSize(meta *ResumableSessionMeta, index int) int64 {
	if index == meta.TotalChunks-1 {
		rem := meta.FileSize - int64(index)*meta.ChunkSize
		if rem > 0 {
			return rem
		}
	}
	return meta.ChunkSize
}

func sessionMetaMatches(meta *ResumableSessionMeta, name string, fileSize int64, fingerprint string) bool {
	if meta == nil || meta.Version != resumableSessionVersion {
		return false
	}
	if meta.FileName != name || meta.FileSize != fileSize {
		return false
	}
	if meta.ChunkSize <= 0 || meta.TotalChunks <= 0 {
		return false
	}
	if fingerprint != "" && meta.Fingerprint != fingerprint {
		return false
	}
	return true
}

func resumableSessionLockKey(storage driver.Driver, userID uint, dstDirPath, name string) string {
	return fmt.Sprintf("%d|%s|%s", userID, storage.GetStorage().MountPath, stdpath.Join(dstDirPath, name))
}

func stagingDirForSession(key string) string {
	sum := sha256.Sum256([]byte(key))
	base := conf.Conf.TempDir
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "resumable_sessions", hex.EncodeToString(sum[:]))
}

type stagingSessionFS struct {
	root string
}

func (s *stagingSessionFS) full(rel string) string {
	return filepath.Join(s.root, filepath.FromSlash(rel))
}

func (s *stagingSessionFS) MkdirAll(ctx context.Context, relDir string) error {
	return os.MkdirAll(s.full(relDir), 0o755)
}

func (s *stagingSessionFS) ReadFile(ctx context.Context, relPath string) ([]byte, error) {
	return os.ReadFile(s.full(relPath))
}

func (s *stagingSessionFS) WriteFile(ctx context.Context, relPath string, data []byte) error {
	return os.WriteFile(s.full(relPath), data, 0o644)
}

func (s *stagingSessionFS) WriteStream(ctx context.Context, relPath string, r io.Reader, size int64) (int64, error) {
	out, err := os.OpenFile(s.full(relPath), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}
	written, copyErr := utils.CopyWithCtxN(ctx, out, r, size, nil)
	closeErr := out.Close()
	if copyErr != nil {
		return written, copyErr
	}
	if closeErr != nil {
		return written, closeErr
	}
	return written, nil
}

func (s *stagingSessionFS) Open(ctx context.Context, relPath string) (io.ReadCloser, error) {
	return os.Open(s.full(relPath))
}

func (s *stagingSessionFS) StatSize(ctx context.Context, relPath string) (int64, bool, error) {
	info, err := os.Stat(s.full(relPath))
	if err != nil {
		if os.IsNotExist(err) {
			return 0, false, nil
		}
		return 0, false, err
	}
	if info.IsDir() {
		return 0, false, errs.NotFile
	}
	return info.Size(), true, nil
}

func (s *stagingSessionFS) RemoveAll(ctx context.Context, relPath string) error {
	return os.RemoveAll(s.full(relPath))
}

func (s *stagingSessionFS) FinalizeFromTemp(ctx context.Context, tempRelPath, finalName string, mtime time.Time, overwrite bool) error {
	return errs.NotSupport
}

func resolveResumableSessionFS(
	ctx context.Context,
	storage driver.Driver,
	userID uint,
	dstDirPath, name string,
	ensureDir bool,
) (driver.ResumableSessionFS, string, bool, string, error) {
	if storage.Config().CheckStatus && storage.GetStorage().Status != WORK {
		return nil, "", false, "", errors.WithMessagef(errs.StorageNotInit, "storage status: %s", storage.GetStorage().Status)
	}
	if storage.Config().NoUpload {
		return nil, "", false, "", errors.WithStack(errs.UploadNotSupported)
	}
	dstDirPath = utils.FixAndCleanPath(dstDirPath)
	if ensureDir {
		if err := MakeDir(ctx, storage, dstDirPath); err != nil && !errs.IsObjectAlreadyExists(err) {
			return nil, "", false, "", errors.WithMessagef(err, "failed to make dir [%s]", dstDirPath)
		}
	}
	parentDir, err := GetUnwrap(ctx, storage, dstDirPath)
	if err != nil {
		return nil, "", false, "", errors.WithMessagef(err, "failed to get dir [%s]", dstDirPath)
	}
	if !parentDir.IsDir() {
		return nil, "", false, "", errors.WithStack(errs.NotFolder)
	}
	if model.ObjHasMask(parentDir, model.NoWrite) {
		return nil, "", false, "", errors.WithStack(errs.PermissionDenied)
	}
	lockKey := resumableSessionLockKey(storage, userID, dstDirPath, name)
	if p, ok := storage.(driver.ResumableSessionProvider); ok {
		sfs, err := p.OpenResumableSessionFS(ctx, parentDir)
		if err != nil {
			return nil, "", false, "", err
		}
		return sfs, "target_dir", true, lockKey, nil
	}
	root := stagingDirForSession(lockKey)
	return &stagingSessionFS{root: root}, "local_staging", false, lockKey, nil
}

func readSessionMeta(ctx context.Context, sfs driver.ResumableSessionFS, sessionDir string) (*ResumableSessionMeta, error) {
	data, err := sfs.ReadFile(ctx, resumableMetaRelPath(sessionDir))
	if err != nil {
		return nil, err
	}
	var meta ResumableSessionMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, err
	}
	if meta.Chunks == nil {
		meta.Chunks = make(map[int]ResumableChunkMeta)
	}
	return &meta, nil
}

func writeSessionMeta(ctx context.Context, sfs driver.ResumableSessionFS, sessionDir string, meta *ResumableSessionMeta) error {
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return sfs.WriteFile(ctx, resumableMetaRelPath(sessionDir), data)
}

func InitResumableSession(
	ctx context.Context,
	storage driver.Driver,
	userID uint,
	dstDirPath, name string,
	fileSize, requestedChunkSize int64,
	fingerprint string,
	overwrite, verifyHash bool,
) (ResumableSessionInitResp, error) {
	if fileSize <= 0 {
		return ResumableSessionInitResp{}, errors.New("resumable session requires a positive file size")
	}
	dstDirPath = utils.FixAndCleanPath(dstDirPath)
	dstPath := stdpath.Join(dstDirPath, name)
	if existing, err := GetUnwrap(ctx, storage, dstPath); err == nil {
		if !overwrite || existing.IsDir() {
			return ResumableSessionInitResp{}, errors.WithStack(errs.ObjectAlreadyExists)
		}
	} else if !errs.IsNotFoundError(err) {
		return ResumableSessionInitResp{}, err
	}

	sfs, storageMode, verifyHashSupported, lockKey, err := resolveResumableSessionFS(ctx, storage, userID, dstDirPath, name, true)
	if err != nil {
		return ResumableSessionInitResp{}, err
	}
	unlock := lockResumableSession(lockKey)
	defer unlock()

	sessionDir := driver.ResumableSessionDirName(name)
	effectiveVerify := verifyHashSupported && verifyHash

	if meta, err := readSessionMeta(ctx, sfs, sessionDir); err == nil && sessionMetaMatches(meta, name, fileSize, fingerprint) {
		pruned := false
		uploaded := make([]int, 0, len(meta.Chunks))
		for idx, cm := range meta.Chunks {
			if idx < 0 || idx >= meta.TotalChunks {
				delete(meta.Chunks, idx)
				pruned = true
				continue
			}
			expectedSize := expectedSessionChunkSize(meta, idx)
			actualSize, exists, serr := sfs.StatSize(ctx, resumableChunkRelPath(sessionDir, idx))
			if serr != nil || !exists || actualSize != expectedSize || cm.Size != expectedSize {
				delete(meta.Chunks, idx)
				pruned = true
				continue
			}
			uploaded = append(uploaded, idx)
		}
		sort.Ints(uploaded)
		if meta.VerifyHash != effectiveVerify {
			meta.VerifyHash = effectiveVerify
			pruned = true
		}
		if pruned {
			meta.UpdatedAt = time.Now().Unix()
			if err := writeSessionMeta(ctx, sfs, sessionDir, meta); err != nil {
				return ResumableSessionInitResp{}, err
			}
		}
		return ResumableSessionInitResp{
			StorageMode:         storageMode,
			ChunkSize:           meta.ChunkSize,
			TotalChunks:         meta.TotalChunks,
			UploadedChunks:      uploaded,
			VerifyHashSupported: verifyHashSupported,
			Resumed:             true,
			SessionDir:          sessionDir,
		}, nil
	}

	// Clean any stale or mismatched session directory before initializing fresh.
	_ = sfs.RemoveAll(ctx, sessionDir)
	if err := sfs.MkdirAll(ctx, sessionDir); err != nil {
		return ResumableSessionInitResp{}, err
	}
	chunkSize := clampResumableChunkSize(requestedChunkSize)
	totalChunks := int((fileSize + chunkSize - 1) / chunkSize)
	now := time.Now().Unix()
	meta := &ResumableSessionMeta{
		Version:     resumableSessionVersion,
		FileName:    name,
		FileSize:    fileSize,
		ChunkSize:   chunkSize,
		TotalChunks: totalChunks,
		Fingerprint: fingerprint,
		VerifyHash:  effectiveVerify,
		Chunks:      make(map[int]ResumableChunkMeta),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := writeSessionMeta(ctx, sfs, sessionDir, meta); err != nil {
		return ResumableSessionInitResp{}, err
	}
	if storageMode == "target_dir" && !storage.Config().NoCache {
		Cache.DeleteDirectory(storage, dstDirPath)
	}
	return ResumableSessionInitResp{
		StorageMode:         storageMode,
		ChunkSize:           chunkSize,
		TotalChunks:         totalChunks,
		UploadedChunks:      []int{},
		VerifyHashSupported: verifyHashSupported,
		Resumed:             false,
		SessionDir:          sessionDir,
	}, nil
}

func UploadResumableSessionChunk(
	ctx context.Context,
	storage driver.Driver,
	userID uint,
	dstDirPath, name string,
	fileSize int64,
	chunkIndex int,
	chunkSizeActual int64,
	expectedChunkSha256, fingerprint string,
	reader io.Reader,
) (ResumableChunkMeta, error) {
	dstDirPath = utils.FixAndCleanPath(dstDirPath)
	sfs, _, verifyHashSupported, lockKey, err := resolveResumableSessionFS(ctx, storage, userID, dstDirPath, name, false)
	if err != nil {
		return ResumableChunkMeta{}, err
	}
	sessionDir := driver.ResumableSessionDirName(name)

	// 1. Read & validate session metadata under lock, then release before network/disk I/O.
	unlock := lockResumableSession(lockKey)
	meta, err := readSessionMeta(ctx, sfs, sessionDir)
	unlock()
	if err != nil {
		return ResumableChunkMeta{}, errors.WithMessage(err, "resumable session not found")
	}
	if !sessionMetaMatches(meta, name, fileSize, fingerprint) {
		return ResumableChunkMeta{}, errors.WithStack(errs.ResumableOffsetMismatch)
	}
	if chunkIndex < 0 || chunkIndex >= meta.TotalChunks {
		return ResumableChunkMeta{}, errors.New("chunk index out of range")
	}
	expectedLen := expectedSessionChunkSize(meta, chunkIndex)
	if chunkSizeActual != expectedLen {
		return ResumableChunkMeta{}, errors.WithStack(errs.ResumableOffsetMismatch)
	}

	// 2. Write chunk data concurrently while hashing on the fly.
	chunkRel := resumableChunkRelPath(sessionDir, chunkIndex)
	hasher := sha256.New()
	tee := io.TeeReader(io.LimitReader(reader, expectedLen), hasher)
	written, err := sfs.WriteStream(ctx, chunkRel, tee, expectedLen)
	if err != nil {
		_ = sfs.RemoveAll(ctx, chunkRel)
		return ResumableChunkMeta{}, err
	}
	if written != expectedLen {
		_ = sfs.RemoveAll(ctx, chunkRel)
		return ResumableChunkMeta{}, io.ErrUnexpectedEOF
	}
	actualSha256 := hex.EncodeToString(hasher.Sum(nil))
	if verifyHashSupported && meta.VerifyHash && expectedChunkSha256 != "" {
		if strings.ToLower(strings.TrimSpace(expectedChunkSha256)) != actualSha256 {
			_ = sfs.RemoveAll(ctx, chunkRel)
			return ResumableChunkMeta{}, errors.WithStack(errs.ErrHashMismatch)
		}
	}

	// 3. Record chunk receipt in upload.json under lock.
	receipt := ResumableChunkMeta{
		Index:  chunkIndex,
		Size:   written,
		Sha256: actualSha256,
	}
	unlock = lockResumableSession(lockKey)
	defer unlock()
	latest, err := readSessionMeta(ctx, sfs, sessionDir)
	if err != nil {
		return ResumableChunkMeta{}, errors.WithMessage(err, "resumable session disappeared")
	}
	if !sessionMetaMatches(latest, name, fileSize, fingerprint) || latest.ChunkSize != meta.ChunkSize {
		return ResumableChunkMeta{}, errors.WithStack(errs.ResumableOffsetMismatch)
	}
	latest.Chunks[chunkIndex] = receipt
	latest.UpdatedAt = time.Now().Unix()
	if err := writeSessionMeta(ctx, sfs, sessionDir, latest); err != nil {
		return ResumableChunkMeta{}, err
	}
	return receipt, nil
}

type multiChunkReader struct {
	ctx              context.Context
	sfs              driver.ResumableSessionFS
	sessionDir       string
	total            int
	idx              int
	cur              io.ReadCloser
	deleteAfterWrite bool
	pendingDeleteIdx int
}

func (m *multiChunkReader) flushPendingDelete() {
	if m.deleteAfterWrite && m.pendingDeleteIdx >= 0 {
		_ = m.sfs.RemoveAll(m.ctx, resumableChunkRelPath(m.sessionDir, m.pendingDeleteIdx))
		m.pendingDeleteIdx = -1
	}
}

func (m *multiChunkReader) Read(p []byte) (int, error) {
	// io.Copy only calls Read again after writing the previous buffer, so any
	// finished chunk is guaranteed to be persisted in the destination file.
	m.flushPendingDelete()
	for {
		if m.cur == nil {
			if m.idx >= m.total {
				return 0, io.EOF
			}
			rc, err := m.sfs.Open(m.ctx, resumableChunkRelPath(m.sessionDir, m.idx))
			if err != nil {
				return 0, err
			}
			m.cur = rc
		}
		n, err := m.cur.Read(p)
		if err == io.EOF {
			_ = m.cur.Close()
			m.cur = nil
			finishedIdx := m.idx
			m.idx++
			if n > 0 {
				if m.deleteAfterWrite {
					m.pendingDeleteIdx = finishedIdx
				}
				return n, nil
			}
			if m.deleteAfterWrite {
				_ = m.sfs.RemoveAll(m.ctx, resumableChunkRelPath(m.sessionDir, finishedIdx))
			}
			continue
		}
		return n, err
	}
}

func (m *multiChunkReader) Close() error {
	if m.cur != nil {
		err := m.cur.Close()
		m.cur = nil
		return err
	}
	return nil
}

func CompleteResumableSession(
	ctx context.Context,
	storage driver.Driver,
	userID uint,
	dstDirPath, name string,
	fileSize int64,
	fingerprint, expectedFileSha256 string,
	mtime time.Time,
	mimetype string,
	overwrite bool,
) error {
	dstDirPath = utils.FixAndCleanPath(dstDirPath)
	sfs, storageMode, verifyHashSupported, lockKey, err := resolveResumableSessionFS(ctx, storage, userID, dstDirPath, name, false)
	if err != nil {
		return err
	}
	unlock := lockResumableSession(lockKey)
	defer unlock()

	sessionDir := driver.ResumableSessionDirName(name)
	meta, err := readSessionMeta(ctx, sfs, sessionDir)
	if err != nil {
		return errors.WithMessage(err, "resumable session not found")
	}
	if !sessionMetaMatches(meta, name, fileSize, fingerprint) {
		return errors.WithStack(errs.ResumableOffsetMismatch)
	}
	for i := 0; i < meta.TotalChunks; i++ {
		cm, ok := meta.Chunks[i]
		expectedLen := expectedSessionChunkSize(meta, i)
		if !ok || cm.Size != expectedLen {
			return fmt.Errorf("missing chunk %d of %d", i, meta.TotalChunks)
		}
		sz, exists, serr := sfs.StatSize(ctx, resumableChunkRelPath(sessionDir, i))
		if serr != nil || !exists || sz != expectedLen {
			return fmt.Errorf("chunk %d is missing or incomplete", i)
		}
	}

	dstPath := stdpath.Join(dstDirPath, name)
	if existing, gerr := GetUnwrap(ctx, storage, dstPath); gerr == nil {
		if !overwrite || existing.IsDir() {
			return errors.WithStack(errs.ObjectAlreadyExists)
		}
	} else if !errs.IsNotFoundError(gerr) {
		return gerr
	}

	mr := &multiChunkReader{
		ctx:              ctx,
		sfs:              sfs,
		sessionDir:       sessionDir,
		total:            meta.TotalChunks,
		deleteAfterWrite: storageMode == "target_dir",
		pendingDeleteIdx: -1,
	}
	defer func() { _ = mr.Close() }()

	if storageMode == "target_dir" {
		tempMergeName := fmt.Sprintf("%s.openlist%dtempmerge", name, fileSize)
		hasher := sha256.New()
		written, werr := sfs.WriteStream(ctx, tempMergeName, io.TeeReader(mr, hasher), fileSize)
		_ = mr.Close()
		if werr != nil {
			_ = sfs.RemoveAll(ctx, tempMergeName)
			return werr
		}
		mr.flushPendingDelete()
		if written != fileSize {
			_ = sfs.RemoveAll(ctx, tempMergeName)
			return io.ErrUnexpectedEOF
		}
		if verifyHashSupported && meta.VerifyHash && expectedFileSha256 != "" {
			actualSha256 := hex.EncodeToString(hasher.Sum(nil))
			if strings.ToLower(strings.TrimSpace(expectedFileSha256)) != actualSha256 {
				_ = sfs.RemoveAll(ctx, tempMergeName)
				_ = sfs.RemoveAll(ctx, sessionDir)
				return errors.WithStack(errs.ErrHashMismatch)
			}
		}
		if err := sfs.FinalizeFromTemp(ctx, tempMergeName, name, mtime, overwrite); err != nil {
			_ = sfs.RemoveAll(ctx, tempMergeName)
			return err
		}
		_ = sfs.RemoveAll(ctx, sessionDir)
		Cache.linkCache.DeleteKey(Key(storage, dstPath))
		if !storage.Config().NoCache {
			Cache.DeleteDirectory(storage, dstDirPath)
		}
		if ctx.Value(conf.SkipHookKey) == nil && needHandleObjsUpdateHook() {
			go objsUpdateHook(context.WithoutCancel(ctx), storage, dstDirPath, false)
		}
		return nil
	}

	// local_staging mode for non-POSIX/cloud storages: stream directly into op.Put.
	fsStream := &stream.FileStream{
		Obj: &model.Object{
			Name:     name,
			Size:     fileSize,
			Modified: mtime,
		},
		Reader:   mr,
		Mimetype: mimetype,
	}
	if err := Put(ctx, storage, dstDirPath, fsStream, nil); err != nil {
		return err
	}
	_ = sfs.RemoveAll(ctx, sessionDir)
	_ = os.Remove(stagingDirForSession(lockKey))
	return nil
}
