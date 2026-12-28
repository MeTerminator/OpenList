package tool_test

import (
	"slices"
	"strings"
	"testing"

	_ "github.com/OpenListTeam/OpenList/v4/internal/archive"
	"github.com/OpenListTeam/OpenList/v4/internal/archive/tool"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

func TestArchiveParts(t *testing.T) {
	for _, tc := range []struct {
		first         string
		entries, want []string
		problem       string
	}{
		{"A.b.7Z.001", []string{"A.b.7z.003", "A.b.7Z.002", "a.b.7z.002", "A.b.other.7z.002", "A.b.zip.002"}, []string{"A.b.7Z.002", "A.b.7z.003"}, ""},
		{"a.ZIP", []string{"a.Z02", "a.z01", "a.zip.002", "b.z01"}, []string{"a.z01", "a.Z02"}, ""},
		{"a.zip.001", []string{"a.ZIP.002", "a.z01"}, []string{"a.ZIP.002"}, ""},
		{"a.PART001.RAR", []string{"a.part002.RAR", "a.PART003.rar", "b.part002.rar"}, []string{"a.part002.RAR", "a.PART003.rar"}, ""},
		{"a.part01.rar", []string{"a.PART02.rar"}, []string{"a.PART02.rar"}, ""},
		{"a.part1.rar", []string{"a.part2.rar"}, []string{"a.part2.rar"}, ""},
		{"a.RAR", []string{"a.R01", "a.r00", "b.r00", "a.part2.rar"}, []string{"a.r00", "a.R01"}, ""},
		{"a.zip", []string{"b.z01"}, nil, ""},
		{"a.rar", []string{"b.r00"}, nil, ""},
		{"a.rar", []string{"a.r01"}, nil, "a.r00"},
		{"a.zip.001", []string{"a.zip.003"}, nil, "a.zip.002"},
		{"a.part01.rar", []string{"a.PART03.RAR"}, nil, "a.PART02.RAR"},
		{"a.part01.rar", []string{"a.part02.rar", "a.part002.rar"}, nil, "duplicate"},
		{"a.7z.001", []string{"a.7z.999999999"}, nil, "missing"},
	} {
		t.Run(tc.first, func(t *testing.T) {
			stem, p, _, err := tool.MatchName(tc.first)
			if err != nil || p == nil {
				t.Fatalf("match failed: %v", err)
			}
			entries := []model.Obj{&model.Object{Name: tc.first}, &model.Object{Name: "a.z01", IsFolder: true}}
			for _, n := range tc.entries {
				entries = append(entries, &model.Object{Name: n})
			}
			got, err := p.Parts(stem, entries)
			if tc.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tc.problem) {
					t.Fatalf("expected %q, got %v", tc.problem, err)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}
