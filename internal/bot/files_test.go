package bot

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/kjkondratuk/slack-mirror/internal/model"
)

type stubBlobs struct {
	body string
}

func (s stubBlobs) Get(ctx context.Context, uri string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(s.body)), nil
}

type recSlack struct {
	uploaded []struct {
		Name    string
		Channel string
		Bytes   int64
	}
}

func (r *recSlack) UploadFileV2Context(ctx context.Context, params SlackUploadParams) error {
	r.uploaded = append(r.uploaded, struct {
		Name    string
		Channel string
		Bytes   int64
	}{params.Filename, params.Channel, params.FileSize})
	// drain reader so callers can close
	_, _ = io.Copy(io.Discard, params.Reader)
	return nil
}

func TestReuploadFilesSkipsExternal(t *testing.T) {
	sl := &recSlack{}
	bs := stubBlobs{body: "hello"}
	files := []model.FileRow{
		{FileRef: model.FileRef{ID: "F1", Name: "a.txt", Size: 5}, StorageURI: "gs://b/F1", DownloadState: "stored"},
		{FileRef: model.FileRef{ID: "F2", Name: "b.txt"}, DownloadState: "skipped"}, // external
	}
	if err := ReuploadFiles(context.Background(), sl, bs, "C1", files); err != nil {
		t.Fatal(err)
	}
	if len(sl.uploaded) != 1 || sl.uploaded[0].Name != "a.txt" {
		t.Fatalf("uploads: %+v", sl.uploaded)
	}
}
