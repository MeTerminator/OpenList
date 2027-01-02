package _123

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/go-resty/resty/v2"
	log "github.com/sirupsen/logrus"
)

// do others that not defined in Driver interface

const (
	// API routes and client profiles track 123panNextGen/123pan @ 8db61f0.
	Host             = "https://www.123pan.cn"
	FallbackHost     = "https://api.123278.com"
	Api              = Host + "/api"
	AApi             = Host + "/a/api"
	BApi             = Host + "/b/api"
	CopyAPI          = BApi + "/restful/goapi/v1/file/copy"
	MainApi          = BApi
	SignIn           = BApi + "/user/sign_in"
	Logout           = MainApi + "/user/logout"
	UserInfo         = MainApi + "/user/info"
	FileList         = Api + "/file/list/new"
	DownloadInfo     = AApi + "/file/download_info"
	Mkdir            = AApi + "/file/upload_request"
	Move             = MainApi + "/file/mod_pid"
	Rename           = AApi + "/file/rename"
	Trash            = AApi + "/file/trash"
	UploadRequest    = MainApi + "/file/upload_request"
	UploadComplete   = MainApi + "/file/upload_complete"
	S3PreSignedUrls  = MainApi + "/file/s3_repare_upload_parts_batch"
	S3Auth           = MainApi + "/file/s3_upload_object/auth"
	UploadCompleteV2 = MainApi + "/file/upload_complete/v2"
	S3Complete       = MainApi + "/file/s3_complete_multipart_upload"

	OfflineResolve    = FallbackHost + "/b/api/v2/offline_download/task/resolve"
	OfflineSubmit     = FallbackHost + "/b/api/v2/offline_download/task/submit"
	OfflineTaskList   = MainApi + "/offline_download/task/list"
	OfflineTaskDelete = MainApi + "/offline_download/task/delete"
)

var ErrOfflineTaskNotFound = errors.New("offline task not found")

func (d *Pan123) effectiveDeviceName(regenerate bool) (string, string) {
	d.deviceMu.Lock()
	defer d.deviceMu.Unlock()
	if regenerate || d.loginUUID == "" {
		var ubuf [16]byte
		if _, err := rand.Read(ubuf[:]); err == nil {
			d.loginUUID = hex.EncodeToString(ubuf[:])
		} else {
			d.loginUUID = fmt.Sprintf("%032x", time.Now().UnixNano())
		}
	}
	if name := strings.TrimSpace(d.DeviceName); name != "" {
		return name, d.loginUUID
	}
	if regenerate || d.randomDeviceName == "" {
		var buf [4]byte
		if _, err := rand.Read(buf[:]); err == nil {
			d.randomDeviceName = "OpenList-" + hex.EncodeToString(buf[:])
		} else {
			d.randomDeviceName = fmt.Sprintf("OpenList-%d", time.Now().UnixNano()%1000000)
		}
	}
	return d.randomDeviceName, d.loginUUID
}

func (d *Pan123) headers() map[string]string {
	dev, uuid := d.effectiveDeviceName(false)
	if d.Platform == "web" {
		return map[string]string{
			"platform":    "web",
			"app-version": "3",
			"devicename":  dev,
			"loginuuid":   uuid,
			"user-agent":  base.UserAgentNT,
			"origin":      Host,
			"referer":     Host + "/",
		}
	}
	return map[string]string{
		"platform":      "android",
		"devicename":    dev,
		"devicetype":    dev,
		"devicemodel":   dev,
		"osversion":     "Android14",
		"loginuuid":     uuid,
		"app-version":   "61",
		"x-app-version": "3.4.1",
		"user-agent":    fmt.Sprintf("123pan/v3.4.1(Android;%s)", dev),
	}
}

// Retry a connection failure on the alternate API host. Never replay a
// mutation on an ambiguous read timeout or after an HTTP response.
func (d *Pan123) execute(client *resty.Client, endpoint, method string, callback base.ReqCallback, token string) ([]byte, error) {
	if d.fallback.Load() && strings.HasPrefix(endpoint, Host+"/") {
		endpoint = FallbackHost + strings.TrimPrefix(endpoint, Host)
	}
	if method != http.MethodGet {
		client = client.Clone().SetRetryCount(0)
	}
	for {
		req := client.R().SetHeaders(d.headers())
		if token != "" {
			req.SetAuthToken(token)
		}
		if callback != nil {
			callback(req)
		}
		res, err := req.Execute(method, endpoint)
		if err == nil {
			if strings.HasPrefix(endpoint, FallbackHost+"/") && !strings.Contains(endpoint, "/offline_download/") {
				d.fallback.Store(true)
			}
			if res.StatusCode() != 401 && !res.IsSuccess() {
				return nil, fmt.Errorf("123Pan HTTP %d", res.StatusCode())
			}
			if res.StatusCode() == 401 {
				return []byte(`{"code":401}`), nil
			}
			return res.Body(), nil
		}
		var op *net.OpError
		if req.Context().Err() != nil || !strings.HasPrefix(endpoint, Host+"/") || !errors.As(err, &op) || op.Op != "dial" {
			return nil, err
		}
		endpoint = FallbackHost + strings.TrimPrefix(endpoint, Host)
	}
}

func (d *Pan123) login(ctx context.Context) error {
	d.effectiveDeviceName(true)
	body := base.Json{"type": 1, "passport": d.Username, "password": d.Password}
	if utils.IsEmailFormat(d.Username) {
		body = base.Json{"type": 2, "mail": d.Username, "password": d.Password}
	}
	raw, err := d.execute(base.For(d).RestyClient, SignIn, http.MethodPost, func(r *resty.Request) { r.SetContext(ctx).SetBody(body) }, "")
	if err != nil {
		return err
	}
	var reply struct {
		Code    int
		Message string
		Data    struct{ Token string }
	}
	if err = json.Unmarshal(raw, &reply); err != nil {
		return err
	}
	if reply.Code != 200 || reply.Data.Token == "" {
		return fmt.Errorf("123Pan login (%d): %s", reply.Code, reply.Message)
	}
	d.AccessToken = reply.Data.Token
	return nil
}

func (d *Pan123) Request(endpoint, method string, callback base.ReqCallback, resp interface{}) ([]byte, error) {
	return d.RequestWithClient(base.For(d).RestyClient, endpoint, method, callback, resp)
}
func (d *Pan123) RequestWithClient(client *resty.Client, endpoint, method string, callback base.ReqCallback, resp interface{}) ([]byte, error) {
	var ctx context.Context
	for attempt := 0; ; attempt++ {
		d.authMu.Lock()
		token := d.AccessToken
		d.authMu.Unlock()
		body, err := d.execute(client, endpoint, method, func(r *resty.Request) {
			if callback != nil {
				callback(r)
			}
			ctx = r.Context()
		}, token)
		if err != nil {
			return nil, err
		}
		var reply struct {
			Code    *int
			Message string
		}
		if err = json.Unmarshal(body, &reply); err != nil {
			return nil, err
		}
		if reply.Code == nil {
			return nil, errors.New("123Pan response missing code")
		}
		code := *reply.Code
		if code == 0 {
			if resp != nil {
				err = utils.Json.Unmarshal(body, resp)
			}
			return body, err
		}
		if attempt > 0 || (code != 401 && code != 2) {
			return nil, fmt.Errorf("123Pan API (%d): %s", code, reply.Message)
		}
		d.authMu.Lock()
		if d.AccessToken == token {
			err = d.login(ctx)
		}
		d.authMu.Unlock()
		if err != nil {
			return nil, err
		}
	}
}

func (d *Pan123) OfflineDownload(ctx context.Context, uri string, dstDir model.Obj) (int64, error) {
	var resolveResp offlineResolveResp
	_, err := d.Request(OfflineResolve, http.MethodPost, func(req *resty.Request) {
		req.SetContext(ctx).SetBody(base.Json{
			"urls": uri,
		})
	}, &resolveResp)
	if err != nil {
		return 0, err
	}
	if len(resolveResp.Data.List) == 0 {
		return 0, fmt.Errorf("offline resolve failed: empty response")
	}
	if resolveResp.Data.List[0].Result != 0 {
		msg := resolveResp.Data.List[0].ErrMsg
		if msg == "" {
			msg = "offline resolve failed"
		}
		return 0, fmt.Errorf("%s", msg)
	}
	resourceID := resolveResp.Data.List[0].ID
	if resourceID == 0 {
		return 0, fmt.Errorf("offline resolve failed: empty resource id")
	}
	selectFileIDs := make([]int64, 0, len(resolveResp.Data.List[0].Files))
	for _, f := range resolveResp.Data.List[0].Files {
		if f.ID > 0 {
			selectFileIDs = append(selectFileIDs, f.ID)
		}
	}
	if len(selectFileIDs) == 0 {
		return 0, fmt.Errorf("offline resolve failed: empty file list")
	}
	uploadDir, err := strconv.ParseInt(dstDir.GetID(), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid destination dir id: %s", dstDir.GetID())
	}

	var submitResp offlineSubmitResp
	_, err = d.Request(OfflineSubmit, http.MethodPost, func(req *resty.Request) {
		req.SetContext(ctx).SetBody(base.Json{
			"resource_list": []base.Json{
				{
					"resource_id":    resourceID,
					"select_file_id": selectFileIDs,
				},
			},
			"upload_dir": uploadDir,
		})
	}, &submitResp)
	if err != nil {
		return 0, err
	}
	if len(submitResp.Data.TaskList) == 0 {
		return 0, fmt.Errorf("offline submit failed: empty task list")
	}
	if submitResp.Data.TaskList[0].Result != 0 {
		return 0, fmt.Errorf("offline submit failed")
	}
	if submitResp.Data.TaskList[0].TaskID == 0 {
		return 0, fmt.Errorf("offline submit failed: empty task id")
	}
	return submitResp.Data.TaskList[0].TaskID, nil
}

func (d *Pan123) GetOfflineTask(ctx context.Context, taskID int64) (*offlineTask, error) {
	if taskID == 0 {
		return nil, fmt.Errorf("invalid task id")
	}
	page := 1
	pageSize := 100
	statusArr := []int{0, 1, 2, 3}
	for {
		var listResp offlineTaskListResp
		_, err := d.Request(OfflineTaskList, http.MethodPost, func(req *resty.Request) {
			req.SetContext(ctx).SetBody(base.Json{
				"current_page": page,
				"page_size":    pageSize,
				"status_arr":   statusArr,
			})
		}, &listResp)
		if err != nil {
			return nil, err
		}
		for i := range listResp.Data.List {
			if listResp.Data.List[i].TaskID == taskID {
				return &listResp.Data.List[i], nil
			}
		}
		if len(listResp.Data.List) == 0 || page*pageSize >= listResp.Data.Total {
			break
		}
		page++
	}
	return nil, ErrOfflineTaskNotFound
}

func (d *Pan123) DeleteOfflineTasks(ctx context.Context, taskIDs []int64) error {
	if len(taskIDs) == 0 {
		return nil
	}
	_, err := d.Request(OfflineTaskDelete, http.MethodPost, func(req *resty.Request) {
		req.SetContext(ctx).SetBody(base.Json{
			"task_ids": taskIDs,
		})
	}, nil)
	return err
}

func (d *Pan123) getFiles(ctx context.Context, parentId string, name string) ([]File, error) {
	page := 1
	total := 0
	res := make([]File, 0)
	// 2024-02-06 fix concurrency by 123pan
	for {
		if err := d.APIRateLimit(ctx, FileList); err != nil {
			return nil, err
		}
		var resp Files
		query := map[string]string{
			"driveId":              "0",
			"limit":                "100",
			"next":                 "0",
			"orderBy":              "file_id",
			"orderDirection":       "desc",
			"parentFileId":         parentId,
			"trashed":              "false",
			"SearchData":           "",
			"Page":                 strconv.Itoa(page),
			"OnlyLookAbnormalFile": "0",
		}
		_, err := d.Request(FileList, http.MethodGet, func(req *resty.Request) {
			req.SetContext(ctx).SetQueryParams(query)
		}, &resp)
		if err != nil {
			return nil, err
		}

		page++
		res = append(res, resp.Data.InfoList...)
		total = resp.Data.Total
		if len(resp.Data.InfoList) == 0 || resp.Data.Next == "-1" {
			break
		}
	}
	if len(res) != total {
		log.Warnf("incorrect file count from remote at %s: expected %d, got %d", name, total, len(res))
	}
	return res, nil
}

func (d *Pan123) getUserInfo(ctx context.Context) (*UserInfoResp, error) {
	var resp UserInfoResp
	_, err := d.Request(UserInfo, http.MethodGet, func(req *resty.Request) {
		req.SetContext(ctx)
	}, &resp)
	if err != nil {
		return nil, err
	}
	return &resp, nil
}
