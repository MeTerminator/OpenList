package op

import (
	"context"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

type rapidTestDriver struct {
	listErrDriver
	calls int
	miss  bool
}

func (*rapidTestDriver) RapidHashAlgos() []utils.HashType { return []utils.HashType{*utils.MD5} }
func (*rapidTestDriver) RapidHashNeedsPieces() bool       { return false }
func (d *rapidTestDriver) RapidUploadByHashes(_ context.Context, _ model.Obj, req *driver.SeedRapidUploadRequest, _ bool) (model.Obj, error) {
	d.calls++
	if d.miss {
		return nil, errs.ErrHashMismatch
	}
	return &model.Object{Name: req.Name}, nil
}

func TestRapidUploadConflictAndMiss(t *testing.T) {
	d := &rapidTestDriver{}
	d.storage.MountPath = "/" + t.Name()
	d.files = []model.Obj{&model.Object{Name: "existing"}}
	req := &driver.SeedRapidUploadRequest{Name: "existing", Size: 1024}
	if hit, err := TryRapidUpload(t.Context(), d, "/", req, false); hit || !errs.IsObjectAlreadyExists(err) || d.calls != 0 {
		t.Fatalf("existing: %v %v", hit, err)
	}
	req.Name = "new"
	d.miss = true
	if hit, err := TryRapidUpload(t.Context(), d, "/", req, false); hit || err != nil || d.calls != 1 {
		t.Fatalf("miss: %v %v", hit, err)
	}
	d.miss = false
	if hit, err := TryRapidUpload(t.Context(), d, "/", req, false); !hit || err != nil || d.calls != 2 {
		t.Fatalf("hit: %v %v", hit, err)
	}
}
