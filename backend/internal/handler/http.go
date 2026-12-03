package handler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"chat-app/internal/service"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type API struct {
	Auth          *service.Auth
	Chat          *service.Chat
	Rooms         *service.Rooms
	Notifications *service.Notifications
	Presence      *service.Presence
	Attachments   *service.Attachments
}

func (a *API) RegisterRoutes(r *gin.Engine) {
	r.POST("/api/register", a.register)
	r.POST("/api/login", a.login)
	api := r.Group("/api", a.RequireAuth)
	api.POST("/messages", a.sendMessage)
	api.GET("/messages", a.getMessages)
	api.GET("/messages/:id", a.getMessage)
	api.GET("/messages/:id/timeline", a.messageTimeline)
	api.POST("/messages/receipts", a.acknowledgeDelivery)
	api.PATCH("/messages/:id/read", a.markRead(true))
	api.PUT("/attachments/:key", a.uploadAttachment)
	api.GET("/attachments/:id", a.downloadAttachment(false))
	api.GET("/attachments/:id/thumbnail", a.downloadAttachment(true))
	api.POST("/rooms", a.createRoom)
	api.GET("/rooms", a.userRooms)
	api.GET("/rooms/:id", a.getRoom)
	api.POST("/rooms/:id/join", a.changeMembership(a.Rooms.JoinRoom))
	api.DELETE("/rooms/:id/leave", a.changeMembership(a.Rooms.LeaveRoom))
	api.GET("/notifications", a.listNotifications)
	api.GET("/notifications/unread", a.unreadCount)
	api.PATCH("/notifications/:id/read", a.markRead(false))
	api.GET("/presence/online", a.onlineUsers)
	api.GET("/presence/:id", a.getStatus)
	api.PUT("/presence", a.setStatus)
}

func (a *API) RequireAuth(c *gin.Context) {
	parts := strings.Fields(c.GetHeader("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		c.Abort()
		fail(c, service.ErrUnauthorized)
		return
	}
	id, expires, err := a.Auth.Verify(c.Request.Context(), parts[1])
	if err != nil {
		c.Abort()
		fail(c, err)
		return
	}
	c.Set("user_id", id)
	c.Set("expires_at", expires)
	c.Next()
}

func fail(c *gin.Context, err error) {
	status, message := errorResponse(err)
	if status == http.StatusInternalServerError {
		_ = c.Error(err)
	}
	c.JSON(status, gin.H{"success": false, "message": message})
}

func errorResponse(err error) (int, string) {
	switch {
	case errors.Is(err, service.ErrUnauthorized):
		return http.StatusUnauthorized, err.Error()
	case errors.Is(err, service.ErrForbidden):
		return http.StatusForbidden, err.Error()
	case errors.Is(err, service.ErrInvalid):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, service.ErrQuoteTarget), errors.Is(err, service.ErrQuoteAnchor):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, service.ErrMessageKeyConflict):
		return http.StatusConflict, err.Error()
	case errors.Is(err, service.ErrUploadConflict):
		return http.StatusConflict, err.Error()
	case errors.Is(err, service.ErrUploadSize):
		return http.StatusRequestEntityTooLarge, err.Error()
	case errors.Is(err, service.ErrUploadFormat):
		return http.StatusUnsupportedMediaType, err.Error()
	case errors.Is(err, service.ErrAttachmentUnavailable):
		return http.StatusUnprocessableEntity, err.Error()
	case errors.Is(err, gorm.ErrRecordNotFound):
		return http.StatusNotFound, "资源不存在"
	case errors.Is(err, gorm.ErrDuplicatedKey):
		return http.StatusConflict, "资源已存在"
	default:
		return http.StatusInternalServerError, "服务暂时无法处理请求"
	}
}

func (a *API) getMessage(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	msg, err := a.Chat.GetMessage(c.Request.Context(), c.GetUint("user_id"), id)
	respond(c, http.StatusOK, msg, err)
}

func (a *API) messageTimeline(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	timeline, err := a.Chat.Timeline(c.Request.Context(), c.GetUint("user_id"), id)
	respond(c, http.StatusOK, timeline, err)
}

func (a *API) acknowledgeDelivery(c *gin.Context) {
	var req struct {
		IDs []uint `json:"message_ids"`
	}
	if !bind(c, &req) {
		return
	}
	err := a.Chat.AcknowledgeDelivery(c.Request.Context(), c.GetUint("user_id"), req.IDs)
	respond(c, http.StatusOK, nil, err)
}

func respond(c *gin.Context, status int, data any, err error) {
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(status, gin.H{"success": true, "data": data})
}

func bind(c *gin.Context, req any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32768)
	if c.ShouldBindJSON(req) != nil {
		fail(c, service.ErrInvalid)
		return false
	}
	return true
}

func (a *API) register(c *gin.Context) {
	var req struct {
		Username string `json:"username" binding:"required,min=3,max=50,alphanum"`
		Email    string `json:"email" binding:"required,email,max=100"`
		Password string `json:"password" binding:"required"`
	}
	if !bind(c, &req) {
		return
	}
	user, err := a.Auth.Register(c.Request.Context(), req.Username, req.Email, req.Password)
	respond(c, http.StatusCreated, user, err)
}

func (a *API) login(c *gin.Context) {
	var req struct {
		Username string `json:"username" binding:"required,max=50"`
		Password string `json:"password" binding:"required,max=72"`
	}
	if !bind(c, &req) {
		return
	}
	token, user, err := a.Auth.Login(c.Request.Context(), req.Username, req.Password, c.ClientIP(), c.Request.UserAgent())
	respond(c, http.StatusOK, gin.H{"token": token, "user": user}, err)
}

func parseID(raw string) (uint, error) {
	id, err := strconv.ParseUint(raw, 10, strconv.IntSize)
	if err != nil || id == 0 {
		return 0, service.ErrInvalid
	}
	return uint(id), nil
}

func pathID(c *gin.Context) (uint, bool) {
	id, err := parseID(c.Param("id"))
	if err != nil {
		fail(c, err)
	}
	return id, err == nil
}

func queryID(c *gin.Context, name string) (*uint, error) {
	raw, present := c.GetQuery(name)
	if !present {
		// Gin 对空值的处理由 URL 查询参数决定，显式空值也视为无效。
		if c.Request.URL.Query().Has(name) {
			return nil, service.ErrInvalid
		}
		return nil, nil
	}
	id, err := parseID(raw)
	return &id, err
}

func pagination(c *gin.Context) (int, int, bool) {
	page, pageErr := strconv.Atoi(c.DefaultQuery("page", "1"))
	size, sizeErr := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if pageErr != nil || sizeErr != nil || page < 1 || page > 1000000 || size < 1 || size > 100 {
		fail(c, service.ErrInvalid)
		return 0, 0, false
	}
	return page, size, true
}

func (a *API) sendMessage(c *gin.Context) {
	var req service.MessageRequest
	if !bind(c, &req) {
		return
	}
	msg, err := a.Chat.SendMessage(c.Request.Context(), c.GetUint("user_id"), req)
	respond(c, http.StatusOK, msg, err)
}

func (a *API) getMessages(c *gin.Context) {
	page, size, ok := pagination(c)
	if !ok {
		return
	}
	target, targetErr := queryID(c, "target_id")
	room, roomErr := queryID(c, "room_id")
	if targetErr != nil || roomErr != nil {
		fail(c, service.ErrInvalid)
		return
	}
	var before *uint
	if raw, present := c.GetQuery("before_id"); present {
		cursor := uint(0)
		if raw != "0" {
			var parseErr error
			cursor, parseErr = parseID(raw)
			if parseErr != nil {
				fail(c, parseErr)
				return
			}
		}
		before = &cursor
	}
	items, total, err := a.Chat.GetMessages(c.Request.Context(), c.GetUint("user_id"), target, room, before, page, size)
	if before != nil && err == nil {
		var next *uint
		if len(items) > size {
			items = items[:size]
			next = &items[size-1].ID
		}
		respond(c, http.StatusOK, gin.H{"items": items, "next_before_id": next, "page_size": size}, nil)
		return
	}
	respond(c, http.StatusOK, gin.H{"items": items, "total": total, "page": page, "page_size": size}, err)
}

func (a *API) listNotifications(c *gin.Context) {
	page, size, ok := pagination(c)
	if !ok {
		return
	}
	items, total, err := a.Notifications.List(c.Request.Context(), c.GetUint("user_id"), page, size)
	respond(c, http.StatusOK, gin.H{"items": items, "total": total, "page": page, "page_size": size}, err)
}

func (a *API) unreadCount(c *gin.Context) {
	count, err := a.Notifications.GetUnreadCount(c.Request.Context(), c.GetUint("user_id"))
	respond(c, http.StatusOK, gin.H{"count": count}, err)
}

func (a *API) markRead(byMessage bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		err := a.Notifications.MarkAsRead(c.Request.Context(), c.GetUint("user_id"), id, byMessage)
		respond(c, http.StatusOK, nil, err)
	}
}
