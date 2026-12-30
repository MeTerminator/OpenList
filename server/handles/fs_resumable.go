package handles

import (
	"encoding/hex"
	"errors"
	"io"
	"net/url"
	stdpath "path"
	"strconv"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/fs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/gin-gonic/gin"
)

func parseOptionalSha256Header(raw string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return "", true
	}
	if len(v) != 64 {
		return "", false
	}
	if _, err := hex.DecodeString(v); err != nil {
		return "", false
	}
	return v, true
}

func resumableErrCode(err error) int {
	switch {
	case errors.Is(err, errs.ErrHashMismatch):
		return 422
	case errs.IsNotImplementError(err) || errs.IsNotSupportError(err) || errors.Is(err, errs.UploadNotSupported):
		return 405
	case errors.Is(err, errs.PermissionDenied) || errs.IsObjectAlreadyExists(err):
		return 403
	case errors.Is(err, errs.ResumableOffsetMismatch) || errors.Is(err, errs.ResumableInProgress):
		return 409
	default:
		return 500
	}
}

func parseResumablePath(c *gin.Context) (user *model.User, full, dir, name string, ok bool) {
	raw, err := url.PathUnescape(c.GetHeader("File-Path"))
	if err != nil || raw == "" || strings.HasSuffix(raw, "/") || stdpath.Base(raw) == "." || stdpath.Base(raw) == ".." {
		common.ErrorStrResp(c, "invalid file path", 400)
		return nil, "", "", "", false
	}
	user = c.Request.Context().Value(conf.UserKey).(*model.User)
	full, err = user.JoinPath(raw)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return nil, "", "", "", false
	}
	dir, name = stdpath.Split(full)
	if shouldIgnoreSystemFile(name) {
		common.ErrorStrResp(c, errs.IgnoredSystemFile.Error(), 403)
		return nil, "", "", "", false
	}
	return user, full, dir, name, true
}

func FsResumableStatus(c *gin.Context) {
	ctx := c.Request.Context()
	_, full, dir, name, ok := parseResumablePath(c)
	if !ok {
		return
	}
	size, err := strconv.ParseInt(c.GetHeader("X-File-Size"), 10, 64)
	if err != nil {
		common.ErrorStrResp(c, "invalid X-File-Size header", 400)
		return
	}
	if size <= 0 {
		common.SuccessResp(c, gin.H{"supported": false, "verify_hash_supported": false, "offset": 0})
		return
	}
	overwrite := c.GetHeader("Overwrite") != "false"
	if !overwrite {
		if res, _ := fs.Get(ctx, full, &fs.GetArgs{NoLog: true}); res != nil {
			common.ErrorStrResp(c, "file exists", 403)
			return
		}
	}
	if shouldGenerateUploadSeed(c, dir) {
		common.SuccessResp(c, gin.H{"supported": false, "verify_hash_supported": false, "offset": 0})
		return
	}
	tempName := driver.ResumableTempName(name, size)
	tempSize, supported, exists, err := fs.StatResumableTemp(ctx, dir, tempName)
	if err != nil {
		common.ErrorResp(c, err, resumableErrCode(err))
		return
	}
	if !supported {
		common.SuccessResp(c, gin.H{"supported": false, "verify_hash_supported": false, "offset": 0})
		return
	}
	var offset int64
	if exists && tempSize >= 0 && tempSize <= size {
		offset = tempSize
	}
	common.SuccessResp(c, gin.H{
		"supported":             true,
		"verify_hash_supported": true,
		"offset":                offset,
		"temp_name":             tempName,
	})
}

func handleResumablePut(
	c *gin.Context,
	dir, name string,
	chunkSize int64,
	reader io.Reader,
	mimetype string,
	overwrite, asTask, generateSeed bool,
	hashes map[*utils.HashType]string,
) {
	if asTask {
		common.ErrorStrResp(c, "resumable upload does not support add as task", 400)
		return
	}
	if generateSeed {
		common.ErrorStrResp(c, "resumable upload does not support seed sidecar generation", 400)
		return
	}
	if chunkSize < 0 {
		common.ErrorStrResp(c, "resumable upload requires a known Content-Length", 400)
		return
	}
	totalSize, err := strconv.ParseInt(c.GetHeader("X-File-Size"), 10, 64)
	if err != nil || totalSize <= 0 {
		common.ErrorStrResp(c, "resumable upload requires a positive X-File-Size header", 400)
		return
	}
	var offset int64
	if rawOffset := strings.TrimSpace(c.GetHeader("X-Upload-Offset")); rawOffset != "" {
		offset, err = strconv.ParseInt(rawOffset, 10, 64)
		if err != nil {
			common.ErrorStrResp(c, "invalid X-Upload-Offset header", 400)
			return
		}
	}
	if offset < 0 || offset > totalSize || offset+chunkSize > totalSize {
		common.ErrorStrResp(c, "invalid resumable upload offset or length", 400)
		return
	}
	verifySha256, ok := parseOptionalSha256Header(c.GetHeader("X-Verify-Sha256"))
	if !ok {
		common.ErrorStrResp(c, "invalid X-Verify-Sha256 header", 400)
		return
	}
	tempName := driver.ResumableTempName(name, totalSize)
	s := &stream.FileStream{
		Obj: &model.Object{
			Name:     name,
			Size:     chunkSize,
			Modified: getLastModified(c),
			HashInfo: utils.NewHashInfoByMap(hashes),
		},
		Reader:   reader,
		Mimetype: mimetype,
	}
	newOffset, completed, err := fs.PutResumable(c.Request.Context(), dir, driver.ResumablePutReq{
		TempName:     tempName,
		Offset:       offset,
		TotalSize:    totalSize,
		Overwrite:    overwrite,
		VerifySha256: verifySha256,
	}, s)
	if err != nil {
		if errors.Is(err, errs.ErrHashMismatch) {
			common.ErrorStrResp(c, "hash verification failed", 422)
			return
		}
		common.ErrorResp(c, err, resumableErrCode(err))
		return
	}
	common.SuccessResp(c, gin.H{
		"offset":    newOffset,
		"completed": completed,
		"temp_name": tempName,
	})
}

func FsResumableSessionInit(c *gin.Context) {
	user, _, dir, name, ok := parseResumablePath(c)
	if !ok {
		return
	}
	if shouldGenerateUploadSeed(c, dir) {
		common.ErrorStrResp(c, "resumable session does not support seed sidecar generation", 400)
		return
	}
	size, err := strconv.ParseInt(c.GetHeader("X-File-Size"), 10, 64)
	if err != nil || size <= 0 {
		common.ErrorStrResp(c, "resumable session requires a positive X-File-Size header", 400)
		return
	}
	var requestedChunkSize int64
	if raw := strings.TrimSpace(c.GetHeader("X-Chunk-Size")); raw != "" {
		requestedChunkSize, err = strconv.ParseInt(raw, 10, 64)
		if err != nil {
			common.ErrorStrResp(c, "invalid X-Chunk-Size header", 400)
			return
		}
	}
	fingerprint := strings.TrimSpace(c.GetHeader("X-File-Fingerprint"))
	overwrite := c.GetHeader("Overwrite") != "false"
	verifyHash := c.GetHeader("X-Verify-Hash") == "true"

	resp, err := fs.InitResumableSession(
		c.Request.Context(),
		user.ID,
		dir,
		name,
		size,
		requestedChunkSize,
		fingerprint,
		overwrite,
		verifyHash,
	)
	if err != nil {
		common.ErrorResp(c, err, resumableErrCode(err))
		return
	}
	common.SuccessResp(c, resp)
}

func FsResumableSessionChunk(c *gin.Context) {
	defer func() {
		if n, _ := io.ReadFull(c.Request.Body, []byte{0}); n == 1 {
			_, _ = utils.CopyWithBuffer(io.Discard, c.Request.Body)
		}
		_ = c.Request.Body.Close()
	}()
	user, _, dir, name, ok := parseResumablePath(c)
	if !ok {
		return
	}
	if c.Request.ContentLength < 0 {
		common.ErrorStrResp(c, "resumable session chunk requires a known Content-Length", 400)
		return
	}
	size, err := strconv.ParseInt(c.GetHeader("X-File-Size"), 10, 64)
	if err != nil || size <= 0 {
		common.ErrorStrResp(c, "resumable session chunk requires a positive X-File-Size header", 400)
		return
	}
	chunkIndex, err := strconv.Atoi(c.GetHeader("X-Chunk-Index"))
	if err != nil || chunkIndex < 0 {
		common.ErrorStrResp(c, "invalid X-Chunk-Index header", 400)
		return
	}
	chunkSha256, ok := parseOptionalSha256Header(c.GetHeader("X-Chunk-Sha256"))
	if !ok {
		common.ErrorStrResp(c, "invalid X-Chunk-Sha256 header", 400)
		return
	}
	fingerprint := strings.TrimSpace(c.GetHeader("X-File-Fingerprint"))

	meta, err := fs.UploadResumableSessionChunk(
		c.Request.Context(),
		user.ID,
		dir,
		name,
		size,
		chunkIndex,
		c.Request.ContentLength,
		chunkSha256,
		fingerprint,
		c.Request.Body,
	)
	if err != nil {
		if errors.Is(err, errs.ErrHashMismatch) {
			common.ErrorStrResp(c, "chunk hash verification failed", 422)
			return
		}
		common.ErrorResp(c, err, resumableErrCode(err))
		return
	}
	common.SuccessResp(c, meta)
}

func FsResumableSessionComplete(c *gin.Context) {
	user, _, dir, name, ok := parseResumablePath(c)
	if !ok {
		return
	}
	size, err := strconv.ParseInt(c.GetHeader("X-File-Size"), 10, 64)
	if err != nil || size <= 0 {
		common.ErrorStrResp(c, "resumable session complete requires a positive X-File-Size header", 400)
		return
	}
	fileSha256, ok := parseOptionalSha256Header(c.GetHeader("X-File-Sha256"))
	if !ok {
		common.ErrorStrResp(c, "invalid X-File-Sha256 header", 400)
		return
	}
	fingerprint := strings.TrimSpace(c.GetHeader("X-File-Fingerprint"))
	overwrite := c.GetHeader("Overwrite") != "false"
	mimetype := c.GetHeader("Content-Type")
	if len(mimetype) == 0 {
		mimetype = utils.GetMimeType(name)
	}

	err = fs.CompleteResumableSession(
		c.Request.Context(),
		user.ID,
		dir,
		name,
		size,
		fingerprint,
		fileSha256,
		getLastModified(c),
		mimetype,
		overwrite,
	)
	if err != nil {
		if errors.Is(err, errs.ErrHashMismatch) {
			common.ErrorStrResp(c, "file hash verification failed", 422)
			return
		}
		code := resumableErrCode(err)
		if code == 500 && (strings.Contains(err.Error(), "missing chunk") || strings.Contains(err.Error(), "incomplete")) {
			code = 400
		}
		common.ErrorResp(c, err, code)
		return
	}
	common.SuccessResp(c, gin.H{"completed": true})
}
