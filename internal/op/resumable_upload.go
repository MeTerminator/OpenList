package op

import (
	"context"
	stdpath "path"
	"sync"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/pkg/errors"
)

var resumableInFlight sync.Map

func StatResumableTemp(ctx context.Context, storage driver.Driver, dstDirPath, tempName string) (size int64, supported bool, exists bool, err error) {
	if storage.Config().CheckStatus && storage.GetStorage().Status != WORK {
		return 0, false, false, errors.WithMessagef(errs.StorageNotInit, "storage status: %s", storage.GetStorage().Status)
	}
	if storage.Config().NoUpload {
		return 0, false, false, errors.WithStack(errs.UploadNotSupported)
	}
	rp, ok := storage.(driver.ResumablePut)
	if !ok {
		return 0, false, false, nil
	}
	dstDirPath = utils.FixAndCleanPath(dstDirPath)
	parentDir, err := GetUnwrap(ctx, storage, dstDirPath)
	if err != nil {
		if errs.IsNotFoundError(err) {
			return 0, true, false, nil
		}
		return 0, true, false, err
	}
	if !parentDir.IsDir() {
		return 0, true, false, errors.WithStack(errs.NotFolder)
	}
	if model.ObjHasMask(parentDir, model.NoWrite) {
		return 0, true, false, errors.WithStack(errs.PermissionDenied)
	}
	sz, ex, err := rp.StatResumableTemp(ctx, parentDir, tempName)
	if err != nil {
		return 0, true, false, errors.WithStack(err)
	}
	return sz, true, ex, nil
}

func PutResumable(ctx context.Context, storage driver.Driver, dstDirPath string, req driver.ResumablePutReq, file model.FileStreamer, up driver.UpdateProgress) (newOffset int64, completed bool, err error) {
	defer func() {
		_ = file.Close()
	}()
	if storage.Config().CheckStatus && storage.GetStorage().Status != WORK {
		return 0, false, errors.WithMessagef(errs.StorageNotInit, "storage status: %s", storage.GetStorage().Status)
	}
	if storage.Config().NoUpload {
		return 0, false, errors.WithStack(errs.UploadNotSupported)
	}
	rp, ok := storage.(driver.ResumablePut)
	if !ok {
		return 0, false, errors.WithStack(errs.NotImplement)
	}
	if req.TempName == "" || req.TotalSize <= 0 || req.Offset < 0 || req.Offset > req.TotalSize || file.GetSize() < 0 || req.Offset+file.GetSize() > req.TotalSize {
		return 0, false, errors.New("invalid resumable upload range")
	}

	dstDirPath = utils.FixAndCleanPath(dstDirPath)
	lockKey := Key(storage, stdpath.Join(dstDirPath, req.TempName))
	if _, loaded := resumableInFlight.LoadOrStore(lockKey, struct{}{}); loaded {
		return 0, false, errors.WithStack(errs.ResumableInProgress)
	}
	defer resumableInFlight.Delete(lockKey)

	if err = MakeDir(ctx, storage, dstDirPath); err != nil && !errs.IsObjectAlreadyExists(err) {
		return 0, false, errors.WithMessagef(err, "failed to make dir [%s]", dstDirPath)
	}
	parentDir, err := GetUnwrap(ctx, storage, dstDirPath)
	if err != nil {
		return 0, false, errors.WithMessagef(err, "failed to get dir [%s]", dstDirPath)
	}
	if !parentDir.IsDir() {
		return 0, false, errors.WithStack(errs.NotFolder)
	}
	if model.ObjHasMask(parentDir, model.NoWrite) {
		return 0, false, errors.WithStack(errs.PermissionDenied)
	}

	dstPath := stdpath.Join(dstDirPath, file.GetName())
	if existing, gerr := GetUnwrap(ctx, storage, dstPath); gerr == nil {
		if !req.Overwrite || existing.IsDir() {
			return 0, false, errors.WithStack(errs.ObjectAlreadyExists)
		}
	} else if !errs.IsNotFoundError(gerr) {
		return 0, false, gerr
	}

	if up == nil {
		up = func(float64) {}
	}
	written, completed, err := rp.PutResumable(ctx, parentDir, req, file, up)
	if !storage.Config().NoCache && (written > 0 || completed) {
		Cache.DeleteDirectory(storage, dstDirPath)
	}
	if err == nil && completed {
		Cache.linkCache.DeleteKey(Key(storage, dstPath))
		if ctx.Value(conf.SkipHookKey) == nil && needHandleObjsUpdateHook() {
			go objsUpdateHook(context.WithoutCancel(ctx), storage, dstDirPath, false)
		}
	}
	return req.Offset + written, completed, errors.WithStack(err)
}
