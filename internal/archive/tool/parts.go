package tool

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

var rarFirst = regexp.MustCompile(`(?i)^\.part0*1\.rar$`)

// MatchName prefers compound extensions and keeps the original case of the stem.
func MatchName(name string) (string, *MultipartExtension, Tool, error) {
	for i := range name {
		if name[i] != '.' {
			continue
		}
		ext := strings.ToLower(name[i:])
		if rarFirst.MatchString(ext) {
			ext = ".part1.rar"
		}
		if part, t, err := GetArchiveTool(ext); err == nil {
			return name[:i], part, t, nil
		}
	}
	return "", nil, nil, errs.UnknownArchiveFormat
}

// Parts returns only the continuation volumes. Validate the entire sequence before
// opening any links, without allocating a slice based on an untrusted part number.
func (p MultipartExtension) Parts(stem string, entries []model.Obj) ([]string, error) {
	byIndex := make(map[int]string)
	for _, entry := range entries {
		name := entry.GetName()
		suffix, ok := strings.CutPrefix(name, stem)
		if !ok || entry.IsDir() {
			continue
		}
		match := p.PartFileFormat.FindStringSubmatch(suffix)
		if match == nil {
			continue
		}
		n, err := strconv.Atoi(match[1])
		if err != nil {
			return nil, fmt.Errorf("invalid archive part number in %q", name)
		}
		if n < p.SecondPartIndex {
			continue
		}
		if prev, ok := byIndex[n]; ok {
			return nil, fmt.Errorf("duplicate archive parts %q and %q", prev, name)
		}
		byIndex[n] = name
	}
	names := make([]string, 0, len(byIndex))
	for i, n := range slices.Sorted(maps.Keys(byIndex)) {
		name := byIndex[n]
		if expected := i + p.SecondPartIndex; n != expected {
			// Use the next volume's spelling and padding in the diagnostic.
			suffix := name[len(stem):]
			pos := p.PartFileFormat.FindStringSubmatchIndex(suffix)
			digits := strconv.Itoa(expected)
			if suffix[pos[2]] == '0' {
				digits = fmt.Sprintf("%0*d", pos[3]-pos[2], expected)
			}
			missing := stem + suffix[:pos[2]] + digits + suffix[pos[3]:]
			return nil, fmt.Errorf("missing archive part %q before %q", missing, name)
		}
		names = append(names, name)
	}
	return names, nil
}
