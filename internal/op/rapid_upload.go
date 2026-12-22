package op

import (
	"context"
	"errors"
	"path"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

// TryRapidUpload never removes an existing file before the cloud confirms reuse.
func TryRapidUpload(ctx context.Context, storage driver.Driver, dir string, req *driver.SeedRapidUploadRequest, overwrite bool) (bool, error) {
	uploader, ok := storage.(driver.SeedRapidUploader)
	if !ok || uploader.RapidHashNeedsPieces() {
		return false, nil
	}
	dir = utils.FixAndCleanPath(dir)
	dst := path.Join(dir, req.Name)
	if err := MakeDir(ctx, storage, dir); err != nil && !errs.IsObjectAlreadyExists(err) {
		return false, err
	}
	parent, err := GetUnwrap(ctx, storage, dir)
	if err != nil {
		return false, err
	}
	if !parent.IsDir() || model.ObjHasMask(parent, model.NoWrite) {
		return false, errs.PermissionDenied
	}
	existing, err := Get(ctx, storage, dst)
	if err == nil {
		if !overwrite || existing.IsDir() {
			return false, errs.ObjectAlreadyExists
		}
	} else if !errs.IsObjectNotFound(err) {
		return false, err
	}
	_, err = uploader.RapidUploadByHashes(ctx, parent, req, overwrite)
	if errors.Is(err, errs.ErrHashMismatch) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	Cache.linkCache.DeleteKey(Key(storage, dst))
	Cache.DeleteDirectory(storage, dir)
	if needHandleObjsUpdateHook() {
		go objsUpdateHook(context.WithoutCancel(ctx), storage, dir, false)
	}
	return true, nil
}
