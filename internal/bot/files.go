package bot

import (
	"context"
	"fmt"
	"io"

	"github.com/kjkondratuk/slack-mirror/internal/model"
	"github.com/slack-go/slack"
)

// BlobReader is the subset of blobstore.Blobstore used here.
type BlobReader interface {
	Get(ctx context.Context, uri string) (io.ReadCloser, error)
}

// SlackUploadParams is our narrow view of Slack's file upload parameters.
type SlackUploadParams struct {
	Filename string
	FileSize int64
	Channel  string
	Reader   io.Reader
}

// SlackUploader wraps the Slack client's file-upload call.
type SlackUploader interface {
	UploadFileV2Context(ctx context.Context, params SlackUploadParams) error
}

// ReuploadFiles pulls each stored file's bytes from the blob store and uploads
// them to the given Slack channel. Files with DownloadState != "stored" or an
// empty StorageURI (e.g. external/skipped files) are silently skipped.
func ReuploadFiles(ctx context.Context, up SlackUploader, blobs BlobReader, channelID string, files []model.FileRow) error {
	if blobs == nil {
		// FILE_STORAGE is off; nothing to fetch. Skip rather than NPE. Historical
		// "stored" rows from an earlier FILE_STORAGE=gcs run would otherwise
		// dereference a nil BlobReader.
		return nil
	}
	for _, f := range files {
		if f.DownloadState != "stored" || f.StorageURI == "" {
			continue
		}
		rc, err := blobs.Get(ctx, f.StorageURI)
		if err != nil {
			return fmt.Errorf("get %s: %w", f.StorageURI, err)
		}
		if err := up.UploadFileV2Context(ctx, SlackUploadParams{
			Filename: f.Name, FileSize: f.Size, Channel: channelID, Reader: rc,
		}); err != nil {
			rc.Close()
			return fmt.Errorf("upload %s: %w", f.Name, err)
		}
		rc.Close()
	}
	return nil
}

// SlackClientAdapter adapts *slack.Client into our SlackUploader interface.
// The SDK (v0.26.0) doesn't expose UploadFileV2*, so we delegate to
// UploadFileContext with UploadFileParameters.
type SlackClientAdapter struct{ Client *slack.Client }

func (a SlackClientAdapter) UploadFileV2Context(ctx context.Context, p SlackUploadParams) error {
	_, err := a.Client.UploadFileContext(ctx, slack.UploadFileParameters{
		Filename: p.Filename,
		FileSize: int(p.FileSize),
		Channel:  p.Channel,
		Reader:   p.Reader,
	})
	return err
}
