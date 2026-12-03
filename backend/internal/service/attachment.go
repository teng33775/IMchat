package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	_ "image/jpeg"
	"image/png"
	"log"
	"mime"
	"net/http"
	"time"

	"chat-app/internal/model"
	"chat-app/internal/repository"
	"gorm.io/gorm"
)

const MaxImageBytes = 8 << 20
const MaxVoiceBytes = 5 << 20
const MaxVoiceDuration = 60000

var ErrAttachmentUnavailable = repository.ErrAttachmentUnavailable
var ErrUploadFormat = errors.New("附件类型不受支持或文件已损坏")
var ErrUploadConflict = errors.New("上传标识已用于不同的附件")
var ErrUploadSize = errors.New("图片最大 8 MiB，语音最大 5 MiB")

type Attachments struct {
	store *repository.Store
}

func NewAttachments(store *repository.Store) *Attachments {
	return &Attachments{store: store}
}

func (a *Attachments) Upload(ctx context.Context, user uint, key, kind, contentType string, duration int, data []byte) (model.Attachment, error) {
	if !clientMessageIDPattern.MatchString(key) || (kind != "image" && kind != "voice") {
		return model.Attachment{}, ErrInvalid
	}
	if len(data) == 0 {
		return model.Attachment{}, ErrUploadFormat
	}
	if len(data) > MaxImageBytes || (kind == "voice" && len(data) > MaxVoiceBytes) {
		return model.Attachment{}, ErrUploadSize
	}
	if (kind == "image" && duration != 0) || (kind == "voice" && (duration <= 0 || duration > MaxVoiceDuration)) {
		return model.Attachment{}, ErrInvalid
	}
	digest := sha256.Sum256(data)
	attachment := model.Attachment{
		OwnerID: user, UploadKey: key, Kind: kind, Size: len(data),
		DurationMS: duration, Digest: hex.EncodeToString(digest[:]),
	}
	blob := model.AttachmentBlob{Data: data}
	existing, err := a.store.FindUpload(ctx, user, key)
	if err == nil {
		return matchUpload(existing, attachment)
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return model.Attachment{}, err
	}
	if kind == "image" {
		attachment.MIME, blob.Thumbnail, err = thumbnail(data)
	} else {
		attachment.MIME, err = voiceMIME(contentType, data)
	}
	if err != nil {
		return model.Attachment{}, err
	}
	if err := a.store.SaveUpload(ctx, &attachment, &blob); err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			existing, lookupErr := a.store.FindUpload(ctx, user, key)
			if lookupErr == nil {
				return matchUpload(existing, attachment)
			}
		}
		return model.Attachment{}, err
	}
	return attachment, nil
}

func matchUpload(existing, incoming model.Attachment) (model.Attachment, error) {
	if existing.Digest != incoming.Digest || existing.Kind != incoming.Kind || existing.DurationMS != incoming.DurationMS {
		return model.Attachment{}, ErrUploadConflict
	}
	return existing, nil
}

func thumbnail(data []byte) (string, []byte, error) {
	conf, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "jpeg" && format != "png") ||
		conf.Width < 1 || conf.Height < 1 || conf.Width > 5000 || conf.Height > 5000 ||
		conf.Width*conf.Height > 16_000_000 {
		return "", nil, ErrUploadFormat
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", nil, ErrUploadFormat
	}
	w, h := conf.Width, conf.Height
	long := max(w, h)
	if long > 480 {
		w, h = max(1, w*480/long), max(1, h*480/long)
	}
	thumb := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			thumb.Set(x, y, img.At(img.Bounds().Min.X+x*conf.Width/w, img.Bounds().Min.Y+y*conf.Height/h))
		}
	}
	var out bytes.Buffer
	err = png.Encode(&out, thumb)
	return "image/" + format, out.Bytes(), err
}

func voiceMIME(header string, data []byte) (string, error) {
	declared, _, _ := mime.ParseMediaType(header)
	detected := http.DetectContentType(data)
	switch {
	case declared == "audio/webm" && detected == "video/webm":
	case declared == "audio/ogg" && detected == "application/ogg":
	case declared == "audio/mp4" && detected == "video/mp4":
	case declared == "audio/wav" && detected == "audio/wave":
	default:
		return "", ErrUploadFormat
	}
	return declared, nil
}

func (a *Attachments) Open(ctx context.Context, id, user uint, preview bool) (model.Attachment, []byte, error) {
	return a.store.OpenAttachment(ctx, id, user, preview)
}

func (a *Attachments) Cleanup(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for ctx.Err() == nil {
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		count, err := a.store.DeleteUnusedAttachments(call, time.Now().Add(-48*time.Hour))
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Printf("清理过期附件失败: %v", err)
		}
		if err == nil && count == 50 {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
