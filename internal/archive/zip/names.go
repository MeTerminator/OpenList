package zip

import (
	"encoding/binary"
	"hash/crc32"
	"io/fs"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/KirCute/zip"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/ianaindex"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// Normalize the central directory once so FileInfo, browsing and extraction
// all use the same path, including implicit parent directories.
func normalizeNames(files []*zip.File) {
	enc := legacyEncoding()
	for _, f := range files {
		if isEFS(f.Flags) {
			continue
		}
		if name := unicodePath(f.Name, f.Extra); name != "" {
			f.Name = name
		} else if !utf8.ValidString(f.Name) {
			parts := strings.Split(f.Name, "/")
			for i, part := range parts {
				parts[i] = decodeComponent(part, enc)
			}
			f.Name = strings.Join(parts, "/")
		}
	}
}

// Info-ZIP Unicode Path (0x7075) is authoritative only for the matching
// original filename. Reject malformed paths and file/directory type changes.
func unicodePath(raw string, extra []byte) string {
	for len(extra) >= 4 {
		id, n := binary.LittleEndian.Uint16(extra), int(binary.LittleEndian.Uint16(extra[2:]))
		extra = extra[4:]
		if n > len(extra) {
			break
		}
		field := extra[:n]
		extra = extra[n:]
		if id != 0x7075 || n <= 5 || field[0] != 1 || binary.LittleEndian.Uint32(field[1:]) != crc32.ChecksumIEEE([]byte(raw)) {
			continue
		}
		name := string(field[5:])
		path := strings.TrimSuffix(name, "/")
		if path != "." && fs.ValidPath(path) && !strings.ContainsAny(name, "\\:\x00") && strings.HasSuffix(raw, "/") == strings.HasSuffix(name, "/") {
			return name
		}
	}
	return ""
}

func legacyEncoding() encoding.Encoding {
	enc, err := ianaindex.IANA.Encoding(setting.GetStr(conf.NonEFSZipEncoding))
	if err != nil || enc == nil {
		return charmap.CodePage437
	}
	return enc
}

func decodeName(name string, efs bool) string {
	if efs || utf8.ValidString(name) {
		return name
	}
	return decodeComponent(name, legacyEncoding())
}

func decodeComponent(raw string, enc encoding.Encoding) string {
	if utf8.ValidString(raw) {
		return raw
	}
	fallback, err := enc.NewDecoder().String(raw)
	if err != nil {
		return raw
	}
	// CP437 accepts every byte sequence. Only override this default when
	// GB18030 yields Chinese text and exactly reproduces the original bytes.
	if enc == charmap.CodePage437 && hasMultibyteEvidence(raw) {
		gb := simplifiedchinese.GB18030
		decoded, err := gb.NewDecoder().String(raw)
		if err == nil && !strings.ContainsRune(decoded, utf8.RuneError) && strings.IndexFunc(decoded, func(r rune) bool { return unicode.Is(unicode.Han, r) }) >= 0 {
			if back, err := gb.NewEncoder().String(decoded); err == nil && back == raw {
				return decoded
			}
		}
	}
	return fallback
}

// A lone CP437 accent followed by an ASCII letter can also form a
// legal GBK pair. Require more evidence before changing the encoding.
func hasMultibyteEvidence(raw string) bool {
	count := 0
	for i := 0; i < len(raw); i++ {
		if raw[i] >= 0x80 {
			count++
			if count >= 2 || (raw[i] >= 0xb0 && raw[i] <= 0xdf) {
				return true
			}
		}
	}
	return false
}
