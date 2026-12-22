package op_test

import (
	"testing"

	_ "github.com/OpenListTeam/OpenList/v4/drivers"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

func TestDriverItemsMap(t *testing.T) {
	itemsMap := op.GetDriverInfoMap()
	if len(itemsMap) != 0 {
		t.Logf("driverInfoMap: %v", itemsMap)
	} else {
		t.Errorf("expected driverInfoMap not empty, but got empty")
	}
}

func TestRequestProxyAvailableForEveryDriver(t *testing.T) {
	for name, info := range op.GetDriverInfoMap() {
		count := 0
		for _, item := range info.Common {
			if item.Name == "request_proxy" {
				count++
				if item.Required || item.Default != "" {
					t.Errorf("%s: proxy must be optional", name)
				}
			}
		}
		if count != 1 {
			t.Errorf("%s: got %d request proxy fields", name, count)
		}
	}
}
