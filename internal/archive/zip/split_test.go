package zip

import (
	stdzip "archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/archive/tool"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/stretchr/testify/require"
)

func TestExtractFromLaterZIPDisk(t *testing.T) {
	setNonEFSZipEncoding("IBM437")
	var archive bytes.Buffer
	writer := stdzip.NewWriter(&archive)
	for _, name := range []string{"first.txt", "second.txt"} {
		file, err := writer.CreateHeader(&stdzip.FileHeader{Name: name, Method: stdzip.Store})
		require.NoError(t, err)
		_, err = io.WriteString(file, "contents of "+name)
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())

	// Split eight bytes before the second local header and make the central
	// directory and second entry offsets relative to disk two.
	data := archive.Bytes()
	second := bytes.Index(data[4:], []byte("PK\x03\x04")) + 4
	require.Greater(t, second, 4)
	end := bytes.LastIndex(data, []byte("PK\x05\x06"))
	directory := int(binary.LittleEndian.Uint32(data[end+16:]))
	require.Greater(t, directory, second)
	secondRecord := directory + 46 + len("first.txt")
	require.Equal(t, uint32(second), binary.LittleEndian.Uint32(data[secondRecord+42:]))
	binary.LittleEndian.PutUint16(data[secondRecord+34:], 1)
	binary.LittleEndian.PutUint32(data[secondRecord+42:], 8)
	binary.LittleEndian.PutUint16(data[end+4:], 1)
	binary.LittleEndian.PutUint16(data[end+6:], 1)
	binary.LittleEndian.PutUint32(data[end+16:], uint32(directory-(second-8)))

	var streams []*stream.SeekableStream
	for i, part := range [][]byte{data[second-8:], data[:second-8]} {
		name := []string{"sample.zip", "sample.z01"}[i]
		ss, err := stream.NewSeekableStream(&stream.FileStream{
			Ctx: context.Background(), Obj: &model.Object{Name: name, Size: int64(len(part))},
			Reader: bytes.NewReader(part),
		}, &model.Link{})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, ss.Close()) })
		streams = append(streams, ss)
	}
	zipTool := tool.Tools[".zip"]
	meta, err := zipTool.GetMeta(streams, model.ArchiveArgs{})
	require.NoError(t, err)
	require.Len(t, meta.GetTree(), 2)
	for _, name := range []string{"first.txt", "second.txt"} {
		rc, _, err := zipTool.Extract(streams, model.ArchiveInnerArgs{InnerPath: "/" + name})
		require.NoError(t, err)
		content, err := io.ReadAll(rc)
		require.NoError(t, err)
		require.NoError(t, rc.Close())
		require.Equal(t, "contents of "+name, string(content))
	}
}
