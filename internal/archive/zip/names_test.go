package zip

import (
	stdzip "archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"io"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/archive/tool"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestLegacyNames(t *testing.T) {
	setNonEFSZipEncoding("IBM437")
	for _, name := range []string{"中文.txt", "MeT个人数据", "备份2019年", "Windows系统安装包", "𠀀文.txt"} {
		raw, err := simplifiedchinese.GB18030.NewEncoder().String(name)
		require.NoError(t, err)
		require.Equal(t, name, decodeName(raw, false))
	}
	require.Equal(t, "café.txt", decodeName("caf\x82.txt", false))
	require.Equal(t, "élan.txt", decodeName("\x82lan.txt", false))
	setNonEFSZipEncoding("ISO-8859-1")
	require.Equal(t, "ÖÐÎÄ.txt", decodeName("\xd6\xd0\xce\xc4.txt", false))
}

func pathExtra(raw, name string) []byte {
	buf := []byte{0x75, 0x70, 0, 0, 1, 0, 0, 0, 0}
	binary.LittleEndian.PutUint16(buf[2:], uint16(5+len(name)))
	binary.LittleEndian.PutUint32(buf[5:], crc32.ChecksumIEEE([]byte(raw)))
	return append(buf, name...)
}

func TestUnicodePath(t *testing.T) {
	raw := "old.txt"
	extra := pathExtra(raw, "新文件2020.txt")
	require.Equal(t, "新文件2020.txt", unicodePath(raw, extra))
	require.Empty(t, unicodePath("other.txt", extra))
	require.Empty(t, unicodePath(raw, extra[:8]))
	for _, bad := range []string{"../outside", "/absolute", "a\\b", "folder/", "a\x00b", "\xff"} {
		require.Empty(t, unicodePath(raw, pathExtra(raw, bad)))
	}
}

func TestBrowseAndExtractChineseZIP(t *testing.T) {
	setNonEFSZipEncoding("IBM437")
	folder, err := simplifiedchinese.GBK.NewEncoder().String("数据备份")
	require.NoError(t, err)
	leaf, err := simplifiedchinese.GBK.NewEncoder().String("中文.txt")
	require.NoError(t, err)
	var buf bytes.Buffer
	zw := stdzip.NewWriter(&buf)
	for _, name := range []string{folder + "/", folder + "/" + leaf, folder + "/照片🌟.jpg", "old.txt"} {
		h := &stdzip.FileHeader{Name: name, NonUTF8: true}
		if name == "old.txt" {
			h.Extra = pathExtra(name, "新文件2020.txt")
		}
		w, err := zw.CreateHeader(h)
		require.NoError(t, err)
		if name != folder+"/" {
			_, err = io.WriteString(w, "payload")
			require.NoError(t, err)
		}
	}
	require.NoError(t, zw.Close())
	data := buf.Bytes()
	for _, split := range []bool{false, true} {
		chunks := [][]byte{data}
		if split {
			chunks = [][]byte{data[:len(data)/2], data[len(data)/2:]}
		}
		var ss []*stream.SeekableStream
		for _, chunk := range chunks {
			s, err := stream.NewSeekableStream(&stream.FileStream{Ctx: context.Background(), Obj: &model.Object{Name: "sample.zip", Size: int64(len(chunk))}, Reader: bytes.NewReader(chunk)}, &model.Link{})
			require.NoError(t, err)
			ss = append(ss, s)
		}
		z := tool.Tools[".zip"]
		meta, err := z.GetMeta(ss, model.ArchiveArgs{})
		require.NoError(t, err)
		require.Equal(t, "数据备份", meta.GetTree()[0].GetName())
		list, err := z.List(ss, model.ArchiveInnerArgs{InnerPath: "/数据备份"})
		require.NoError(t, err)
		require.Len(t, list, 2)
		require.Equal(t, "中文.txt", list[0].GetName())
		require.Equal(t, "照片🌟.jpg", list[1].GetName())
		for _, path := range []string{"/数据备份/中文.txt", "/数据备份/照片🌟.jpg", "/新文件2020.txt"} {
			r, _, err := z.Extract(ss, model.ArchiveInnerArgs{InnerPath: path})
			require.NoError(t, err)
			b, err := io.ReadAll(r)
			require.NoError(t, err)
			require.NoError(t, r.Close())
			require.Equal(t, "payload", string(b))
		}
	}
}
