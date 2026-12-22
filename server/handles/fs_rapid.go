package handles

import (
	"encoding/hex"
	"errors"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/gin-gonic/gin"
)

// FsRapidUpload accepts only metadata. FsUp checks the same File-Path and
// parent write permissions as the stream, form and multipart handlers.
func FsRapidUpload(c *gin.Context) {
	ctx := c.Request.Context()
	raw, err := url.PathUnescape(c.GetHeader("File-Path"))
	if err != nil || raw == "" || strings.HasSuffix(raw, "/") || path.Base(raw) == "." || path.Base(raw) == ".." {
		common.ErrorStrResp(c, "invalid file path", 400)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	full, err := user.JoinPath(raw)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	dir, name := path.Split(full)
	if shouldIgnoreSystemFile(name) {
		common.ErrorResp(c, errs.IgnoredSystemFile, 403)
		return
	}
	size, err := strconv.ParseInt(c.GetHeader("X-File-Size"), 10, 64)
	md5 := c.GetHeader("X-File-Md5")
	if err != nil || size <= 0 || len(md5) != utils.MD5.Width {
		common.ErrorStrResp(c, "invalid file size or MD5", 400)
		return
	}
	if _, err = hex.DecodeString(md5); err != nil {
		common.ErrorStrResp(c, "invalid MD5", 400)
		return
	}
	storage, actual, err := op.GetStorageAndActualPath(dir)
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	if storage.Config().NoUpload {
		common.ErrorResp(c, errs.UploadNotSupported, 405)
		return
	}
	// Sidecars require the original bytes for piece hashes.
	if storage.Config().Name != "123Pan" || shouldGenerateUploadSeed(c, dir) {
		common.SuccessResp(c, gin.H{"reuse": false})
		return
	}
	hashes := utils.NewHashInfo(utils.MD5, strings.ToLower(md5))
	hit, err := op.TryRapidUpload(ctx, storage, actual, &driver.SeedRapidUploadRequest{Name: name, Size: size, Whole: &hashes}, c.GetHeader("Overwrite") == "true")
	if err != nil {
		if errors.Is(err, errs.PermissionDenied) || errs.IsObjectAlreadyExists(err) {
			common.ErrorResp(c, err, 403)
			return
		}
		common.ErrorResp(c, err, 500)
		return
	}
	common.SuccessResp(c, gin.H{"reuse": hit})
}
