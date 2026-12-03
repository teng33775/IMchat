package handler

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"chat-app/internal/service"
	"github.com/gin-gonic/gin"
)

func (a *API) uploadAttachment(c *gin.Context) {
	kind := c.Query("kind")
	limit := service.MaxImageBytes
	duration := 0
	if kind == "voice" {
		limit = service.MaxVoiceBytes
		var err error
		duration, err = strconv.Atoi(c.Query("duration_ms"))
		if err != nil {
			fail(c, service.ErrInvalid)
			return
		}
	} else if kind != "image" {
		fail(c, service.ErrInvalid)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, int64(limit))
	data, err := io.ReadAll(c.Request.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			fail(c, service.ErrUploadSize)
		} else {
			fail(c, service.ErrInvalid)
		}
		return
	}
	attachment, err := a.Attachments.Upload(c.Request.Context(), c.GetUint("user_id"),
		c.Param("key"), kind, c.GetHeader("Content-Type"), duration, data)
	respond(c, http.StatusOK, attachment, err)
}

func (a *API) downloadAttachment(preview bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		attachment, data, err := a.Attachments.Open(c.Request.Context(), id, c.GetUint("user_id"), preview)
		if err != nil {
			fail(c, err)
			return
		}
		contentType := attachment.MIME
		if preview {
			contentType = "image/png"
		}
		c.Header("Cache-Control", "private, no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Content-Type", contentType)
		http.ServeContent(c.Writer, c.Request, "", time.Time{}, bytes.NewReader(data))
	}
}
