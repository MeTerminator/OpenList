package _123

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/credentials"
	"github.com/aws/aws-sdk-go/aws/session"
	"github.com/aws/aws-sdk-go/service/s3/s3manager"
	"github.com/go-resty/resty/v2"
	"golang.org/x/time/rate"
)

type Pan123 struct {
	model.Storage
	Addition
	apiRateLimit     sync.Map
	authMu           sync.Mutex
	fallback         atomic.Bool
	deviceMu         sync.Mutex
	randomDeviceName string
	loginUUID        string
}

func (d *Pan123) Config() driver.Config {
	return config
}

func (d *Pan123) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *Pan123) Init(ctx context.Context) error {
	if d.AccessToken == "" {
		if err := d.login(ctx); err != nil {
			return err
		}
	}
	_, err := d.Request(UserInfo, http.MethodGet, func(req *resty.Request) {
		req.SetContext(ctx)
	}, nil)
	return err
}

func (d *Pan123) Drop(ctx context.Context) error {
	_, _ = d.Request(Logout, http.MethodPost, func(req *resty.Request) {
		req.SetContext(ctx).SetBody(base.Json{})
	}, nil)
	return nil
}

func (d *Pan123) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	files, err := d.getFiles(ctx, dir.GetID(), dir.GetName())
	if err != nil {
		return nil, err
	}
	return utils.SliceConvert(files, func(src File) (model.Obj, error) {
		return src, nil
	})
}

func (d *Pan123) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if f, ok := file.(File); ok {
		data := base.Json{
			"driveId":   0,
			"etag":      f.Etag,
			"fileId":    f.FileId,
			"fileName":  f.FileName,
			"s3keyFlag": f.S3KeyFlag,
			"size":      f.Size,
			"type":      f.Type,
		}
		resp, err := d.Request(DownloadInfo, http.MethodPost, func(req *resty.Request) {
			req.SetContext(ctx).SetBody(data)
		}, nil)
		if err != nil {
			return nil, err
		}
		return downloadLink(resp)
	} else {
		return nil, fmt.Errorf("can't convert obj")
	}
}

func (d *Pan123) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) error {
	parentDirID, err := strconv.ParseInt(parentDir.GetID(), 10, 64)
	if err != nil {
		return err
	}
	data := base.Json{
		"driveId":      0,
		"etag":         "",
		"fileName":     dirName,
		"parentFileId": parentDirID,
		"size":         0,
		"type":         1,
		"duplicate":    1,
		"NotReuse":     true,
		"event":        "newCreateFolder",
		"operateType":  1,
	}
	_, err = d.Request(Mkdir, http.MethodPost, func(req *resty.Request) {
		req.SetContext(ctx).SetBody(data)
	}, nil)
	return err
}

func (d *Pan123) Move(ctx context.Context, srcObj, dstDir model.Obj) error {
	srcObjID, err := strconv.ParseInt(srcObj.GetID(), 10, 64)
	if err != nil {
		return err
	}
	dstDirID, err := strconv.ParseInt(dstDir.GetID(), 10, 64)
	if err != nil {
		return err
	}
	data := base.Json{
		"fileIdList":   []base.Json{{"FileId": srcObjID}},
		"parentFileId": dstDirID,
	}
	_, err = d.Request(Move, http.MethodPost, func(req *resty.Request) {
		req.SetContext(ctx).SetBody(data)
	}, nil)
	return err
}

func (d *Pan123) Rename(ctx context.Context, srcObj model.Obj, newName string) error {
	srcObjID, err := strconv.ParseInt(srcObj.GetID(), 10, 64)
	if err != nil {
		return err
	}
	data := base.Json{
		"driveId":  0,
		"fileId":   srcObjID,
		"fileName": newName,
	}
	_, err = d.Request(Rename, http.MethodPost, func(req *resty.Request) {
		req.SetContext(ctx).SetBody(data)
	}, nil)
	return err
}

func (d *Pan123) Copy(ctx context.Context, srcObj, dstDir model.Obj) error {
	src, err := strconv.ParseInt(srcObj.GetID(), 10, 64)
	if err != nil {
		return err
	}
	dst, err := strconv.ParseInt(dstDir.GetID(), 10, 64)
	if err != nil {
		return err
	}
	var task struct{ Data struct{ TaskID json.Number } }
	_, err = d.Request(CopyAPI+"/async", http.MethodPost, func(r *resty.Request) {
		r.SetContext(ctx).SetBody(base.Json{"fileList": []base.Json{{"FileId": src}}, "targetFileId": dst})
	}, &task)
	if err != nil {
		return err
	}
	if task.Data.TaskID == "" {
		return fmt.Errorf("123Pan copy response missing task ID")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	for {
		if err = d.APIRateLimit(ctx, CopyAPI); err != nil {
			return err
		}
		var state struct{ Data struct{ Status int } }
		_, err = d.Request(CopyAPI+"/task", http.MethodGet, func(r *resty.Request) { r.SetContext(ctx).SetQueryParam("taskId", task.Data.TaskID.String()) }, &state)
		if err != nil {
			return err
		}
		switch state.Data.Status {
		case 2:
			return nil
		case 1, 4:
			continue
		default:
			return fmt.Errorf("123Pan copy task %s failed (status %d)", task.Data.TaskID, state.Data.Status)
		}
	}
}

func (d *Pan123) Remove(ctx context.Context, obj model.Obj) error {
	if f, ok := obj.(File); ok {
		data := base.Json{
			"driveId":           0,
			"operation":         true,
			"fileTrashInfoList": []base.Json{{"FileId": f.FileId}},
		}
		_, err := d.Request(Trash, http.MethodPost, func(req *resty.Request) {
			req.SetContext(ctx).SetBody(data)
		}, nil)
		return err
	} else {
		return fmt.Errorf("can't convert obj")
	}
}

func (d *Pan123) Put(ctx context.Context, dstDir model.Obj, file model.FileStreamer, up driver.UpdateProgress) error {
	etag := file.GetHash().GetHash(utils.MD5)
	var err error
	if len(etag) < utils.MD5.Width {
		_, etag, err = stream.CacheFullAndHash(file, &up, utils.MD5)
		if err != nil {
			return err
		}
	}
	data := base.Json{
		"driveId":      0,
		"duplicate":    2, // 2->覆盖 1->重命名 0->默认
		"etag":         strings.ToLower(etag),
		"fileName":     file.GetName(),
		"parentFileId": dstDir.GetID(),
		"size":         file.GetSize(),
		"type":         0,
	}
	var resp UploadResp
	_, err = d.Request(UploadRequest, http.MethodPost, func(req *resty.Request) {
		req.SetContext(ctx).SetBody(data)
	}, &resp)
	if err != nil {
		return err
	}

	if resp.Data.Reuse {
		return nil
	}
	if resp.Data.Key == "" {
		return fmt.Errorf("123Pan upload response missing upload key")
	}
	if resp.Data.AccessKeyId == "" || resp.Data.SecretAccessKey == "" || resp.Data.SessionToken == "" {
		err = d.newUpload(ctx, &resp, file, up)
		return err
	} else {
		cfg := &aws.Config{
			HTTPClient:       base.For(d).HttpClient,
			Credentials:      credentials.NewStaticCredentials(resp.Data.AccessKeyId, resp.Data.SecretAccessKey, resp.Data.SessionToken),
			Region:           aws.String("123pan"),
			Endpoint:         aws.String(resp.Data.EndPoint),
			S3ForcePathStyle: aws.Bool(true),
		}
		s, err := session.NewSession(cfg)
		if err != nil {
			return err
		}
		uploader := s3manager.NewUploader(s)
		if file.GetSize() > s3manager.MaxUploadParts*s3manager.DefaultUploadPartSize {
			uploader.PartSize = file.GetSize() / (s3manager.MaxUploadParts - 1)
		}
		input := &s3manager.UploadInput{
			Bucket: &resp.Data.Bucket,
			Key:    &resp.Data.Key,
			Body: driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
				Reader:         file,
				UpdateProgress: up,
			}),
		}
		_, err = uploader.UploadWithContext(ctx, input)
		if err != nil {
			return err
		}
	}
	_, err = d.Request(UploadComplete, http.MethodPost, func(req *resty.Request) {
		req.SetBody(base.Json{
			"fileId": resp.Data.FileId,
		}).SetContext(ctx)
	}, nil)
	return err
}

func (d *Pan123) APIRateLimit(ctx context.Context, api string) error {
	value, _ := d.apiRateLimit.LoadOrStore(api,
		rate.NewLimiter(rate.Every(700*time.Millisecond), 1))
	limiter := value.(*rate.Limiter)

	return limiter.Wait(ctx)
}

func (d *Pan123) GetDetails(ctx context.Context) (*model.StorageDetails, error) {
	userInfo, err := d.getUserInfo(ctx)
	if err != nil {
		return nil, err
	}
	return &model.StorageDetails{
		DiskUsage: model.DiskUsage{
			TotalSpace: userInfo.Data.SpacePermanent + userInfo.Data.SpaceTemp,
			UsedSpace:  userInfo.Data.SpaceUsed,
		},
	}, nil
}

var _ driver.Driver = (*Pan123)(nil)
