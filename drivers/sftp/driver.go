package sftp

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/pkg/sftp"
	log "github.com/sirupsen/logrus"
)

type SFTP struct {
	model.Storage
	Addition
	client                *sftp.Client
	clientConnectionError error
}

func (d *SFTP) Config() driver.Config {
	return config
}

func (d *SFTP) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *SFTP) Init(ctx context.Context) error {
	return d._initClient()
}

func (d *SFTP) Drop(ctx context.Context) error {
	if d.client != nil {
		_ = d.client.Close()
	}
	return nil
}

func (d *SFTP) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	if err := d.clientReconnectOnConnectionError(); err != nil {
		return nil, err
	}
	log.Debugf("[sftp] list dir: %s", dir.GetPath())
	files, err := d.client.ReadDir(dir.GetPath())
	if err != nil {
		return nil, err
	}
	objs, err := utils.SliceConvert(files, func(src os.FileInfo) (model.Obj, error) {
		return d.fileToObj(src, dir.GetPath())
	})
	return objs, err
}

func (d *SFTP) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if err := d.clientReconnectOnConnectionError(); err != nil {
		return nil, err
	}
	remoteFile, err := d.client.Open(file.GetPath())
	if err != nil {
		return nil, err
	}
	return &model.Link{
		RangeReader:      stream.NewBufferedRangeReader(remoteFile, file.GetSize()),
		SyncClosers:      utils.NewSyncClosers(remoteFile),
		RequireReference: true,
	}, nil
}

func (d *SFTP) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) error {
	if err := d.clientReconnectOnConnectionError(); err != nil {
		return err
	}
	return d.client.MkdirAll(path.Join(parentDir.GetPath(), dirName))
}

func (d *SFTP) Move(ctx context.Context, srcObj, dstDir model.Obj) error {
	if err := d.clientReconnectOnConnectionError(); err != nil {
		return err
	}
	return d.client.Rename(srcObj.GetPath(), path.Join(dstDir.GetPath(), srcObj.GetName()))
}

func (d *SFTP) Rename(ctx context.Context, srcObj model.Obj, newName string) error {
	if err := d.clientReconnectOnConnectionError(); err != nil {
		return err
	}
	return d.client.Rename(srcObj.GetPath(), path.Join(path.Dir(srcObj.GetPath()), newName))
}

func (d *SFTP) Copy(ctx context.Context, srcObj, dstDir model.Obj) error {
	return errs.NotSupport
}

func (d *SFTP) Remove(ctx context.Context, obj model.Obj) error {
	if err := d.clientReconnectOnConnectionError(); err != nil {
		return err
	}
	return d.remove(obj.GetPath())
}

func (d *SFTP) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) error {
	if err := d.clientReconnectOnConnectionError(); err != nil {
		return err
	}
	dstFile, err := d.client.Create(path.Join(dstDir.GetPath(), stream.GetName()))
	if err != nil {
		return err
	}
	defer func() {
		_ = dstFile.Close()
	}()
	err = utils.CopyWithCtx(ctx, dstFile, driver.NewLimitedUploadStream(ctx, stream), stream.GetSize(), up)
	return err
}

func (d *SFTP) StatResumableTemp(ctx context.Context, dstDir model.Obj, tempName string) (int64, bool, error) {
	if err := d.clientReconnectOnConnectionError(); err != nil {
		return 0, false, err
	}
	tempPath := path.Join(dstDir.GetPath(), tempName)
	info, err := d.client.Stat(tempPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	if info.IsDir() {
		return 0, false, errs.NotFile
	}
	return info.Size(), true, nil
}

func (d *SFTP) PutResumable(ctx context.Context, dstDir model.Obj, req driver.ResumablePutReq, file model.FileStreamer, up driver.UpdateProgress) (int64, bool, error) {
	if err := d.clientReconnectOnConnectionError(); err != nil {
		return 0, false, err
	}
	tempPath := path.Join(dstDir.GetPath(), req.TempName)
	finalPath := path.Join(dstDir.GetPath(), file.GetName())
	expectedLen := file.GetSize()

	var dstFile *sftp.File
	var err error
	if req.Offset == 0 {
		dstFile, err = d.client.OpenFile(tempPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC)
		if err != nil {
			return 0, false, err
		}
	} else {
		dstFile, err = d.client.OpenFile(tempPath, os.O_WRONLY)
		if err != nil {
			return 0, false, err
		}
		info, serr := dstFile.Stat()
		if serr != nil {
			_ = dstFile.Close()
			return 0, false, serr
		}
		if info.Size() != req.Offset {
			_ = dstFile.Close()
			return 0, false, errs.ResumableOffsetMismatch
		}
		if _, serr = dstFile.Seek(req.Offset, io.SeekStart); serr != nil {
			_ = dstFile.Close()
			return 0, false, serr
		}
	}

	written, copyErr := utils.CopyWithCtxN(ctx, dstFile, driver.NewLimitedUploadStream(ctx, io.LimitReader(file, expectedLen)), expectedLen, up)
	closeErr := dstFile.Close()
	if copyErr != nil {
		return written, false, copyErr
	}
	if closeErr != nil {
		return written, false, closeErr
	}
	if written != expectedLen {
		return written, false, io.ErrUnexpectedEOF
	}
	if req.Offset+written < req.TotalSize {
		return written, false, nil
	}

	info, err := d.client.Stat(tempPath)
	if err != nil {
		return written, false, err
	}
	if info.Size() != req.TotalSize {
		return written, false, errs.ResumableOffsetMismatch
	}
	if !req.Overwrite {
		if _, err = d.client.Stat(finalPath); err == nil {
			return written, false, errs.ObjectAlreadyExists
		} else if !errors.Is(err, os.ErrNotExist) {
			return written, false, err
		}
	}
	if req.VerifySha256 != "" {
		vf, verr := d.client.Open(tempPath)
		if verr != nil {
			return written, false, verr
		}
		verr = driver.VerifyReaderSha256(vf, req.VerifySha256)
		_ = vf.Close()
		if verr != nil {
			if errors.Is(verr, errs.ErrHashMismatch) {
				_ = d.client.Remove(tempPath)
			}
			return written, false, verr
		}
	}
	if mtime := file.ModTime(); !mtime.IsZero() {
		if cerr := d.client.Chtimes(tempPath, mtime, mtime); cerr != nil {
			log.Errorf("[sftp] failed to change time of %s: %s", tempPath, cerr)
		}
	}
	if req.Overwrite {
		if err = d.client.PosixRename(tempPath, finalPath); err != nil {
			_ = d.client.Remove(finalPath)
			err = d.client.Rename(tempPath, finalPath)
		}
	} else {
		err = d.client.Rename(tempPath, finalPath)
	}
	if err != nil {
		return written, false, err
	}
	return written, true, nil
}

func (d *SFTP) GetDetails(ctx context.Context) (*model.StorageDetails, error) {
	stat, err := d.client.StatVFS(d.RootFolderPath)
	if err != nil {
		if strings.Contains(err.Error(), "unimplemented") {
			return nil, errs.NotImplement
		}
		return nil, err
	}
	total := int64(stat.Blocks * stat.Bsize)
	free := int64(stat.Bfree * stat.Bsize)
	return &model.StorageDetails{
		DiskUsage: model.DiskUsage{
			TotalSpace: total,
			UsedSpace:  total - free,
		},
	}, nil
}

var _ driver.Driver = (*SFTP)(nil)
var _ driver.ResumablePut = (*SFTP)(nil)
var _ driver.ResumableSessionProvider = (*SFTP)(nil)

type sftpSessionFS struct {
	d      *SFTP
	dirObj string
}

func (d *SFTP) OpenResumableSessionFS(ctx context.Context, dstDir model.Obj) (driver.ResumableSessionFS, error) {
	if err := d.clientReconnectOnConnectionError(); err != nil {
		return nil, err
	}
	return &sftpSessionFS{d: d, dirObj: dstDir.GetPath()}, nil
}

func (s *sftpSessionFS) full(rel string) string {
	return path.Join(s.dirObj, rel)
}

func (s *sftpSessionFS) MkdirAll(ctx context.Context, relDir string) error {
	if err := s.d.clientReconnectOnConnectionError(); err != nil {
		return err
	}
	return s.d.client.MkdirAll(s.full(relDir))
}

func (s *sftpSessionFS) ReadFile(ctx context.Context, relPath string) ([]byte, error) {
	if err := s.d.clientReconnectOnConnectionError(); err != nil {
		return nil, err
	}
	f, err := s.d.client.Open(s.full(relPath))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(f)
}

func (s *sftpSessionFS) WriteFile(ctx context.Context, relPath string, data []byte) error {
	if err := s.d.clientReconnectOnConnectionError(); err != nil {
		return err
	}
	f, err := s.d.client.OpenFile(s.full(relPath), os.O_CREATE|os.O_WRONLY|os.O_TRUNC)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func (s *sftpSessionFS) WriteStream(ctx context.Context, relPath string, r io.Reader, size int64) (int64, error) {
	if err := s.d.clientReconnectOnConnectionError(); err != nil {
		return 0, err
	}
	f, err := s.d.client.OpenFile(s.full(relPath), os.O_CREATE|os.O_WRONLY|os.O_TRUNC)
	if err != nil {
		return 0, err
	}
	written, copyErr := utils.CopyWithCtxN(ctx, f, driver.NewLimitedUploadStream(ctx, r), size, nil)
	closeErr := f.Close()
	if copyErr != nil {
		return written, copyErr
	}
	if closeErr != nil {
		return written, closeErr
	}
	return written, nil
}

func (s *sftpSessionFS) Open(ctx context.Context, relPath string) (io.ReadCloser, error) {
	if err := s.d.clientReconnectOnConnectionError(); err != nil {
		return nil, err
	}
	return s.d.client.Open(s.full(relPath))
}

func (s *sftpSessionFS) StatSize(ctx context.Context, relPath string) (int64, bool, error) {
	if err := s.d.clientReconnectOnConnectionError(); err != nil {
		return 0, false, err
	}
	info, err := s.d.client.Stat(s.full(relPath))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	if info.IsDir() {
		return 0, false, errs.NotFile
	}
	return info.Size(), true, nil
}

func (s *sftpSessionFS) RemoveAll(ctx context.Context, relPath string) error {
	if err := s.d.clientReconnectOnConnectionError(); err != nil {
		return err
	}
	target := s.full(relPath)
	if _, err := s.d.client.Stat(target); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return s.d.remove(target)
}

func (s *sftpSessionFS) FinalizeFromTemp(ctx context.Context, tempRelPath, finalName string, mtime time.Time, overwrite bool) error {
	if err := s.d.clientReconnectOnConnectionError(); err != nil {
		return err
	}
	tempPath := s.full(tempRelPath)
	finalPath := s.full(finalName)
	if !overwrite {
		if _, err := s.d.client.Stat(finalPath); err == nil {
			return errs.ObjectAlreadyExists
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if !mtime.IsZero() {
		if cerr := s.d.client.Chtimes(tempPath, mtime, mtime); cerr != nil {
			log.Errorf("[sftp] failed to change time of %s: %s", tempPath, cerr)
		}
	}
	if overwrite {
		if err := s.d.client.PosixRename(tempPath, finalPath); err != nil {
			_ = s.d.client.Remove(finalPath)
			return s.d.client.Rename(tempPath, finalPath)
		}
		return nil
	}
	return s.d.client.Rename(tempPath, finalPath)
}
