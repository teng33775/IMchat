package handler

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
)

func (a *API) createRoom(c *gin.Context) {
	var req struct {
		Name string `json:"name" binding:"required"`
		Description string `json:"description"`
	}
	if !bind(c, &req) {
		return
	}
	room, err := a.Rooms.CreateRoom(c.Request.Context(), c.GetUint("user_id"), req.Name, req.Description)
	respond(c, http.StatusCreated, room, err)
}

func (a *API) getRoom(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	room, err := a.Rooms.GetRoom(c.Request.Context(), id, c.GetUint("user_id"))
	respond(c, http.StatusOK, room, err)
}

func (a *API) userRooms(c *gin.Context) {
	rooms, err := a.Rooms.GetUserRooms(c.Request.Context(), c.GetUint("user_id"))
	respond(c, http.StatusOK, rooms, err)
}

func (a *API) changeMembership(change func(context.Context, uint, uint) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c)
		if !ok {
			return
		}
		respond(c, http.StatusOK, nil, change(c.Request.Context(), id, c.GetUint("user_id")))
	}
}

func (a *API) getStatus(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	status, err := a.Presence.GetStatus(c.Request.Context(), id)
	respond(c, http.StatusOK, gin.H{"user_id": id, "status": status}, err)
}

func (a *API) onlineUsers(c *gin.Context) {
	respond(c, http.StatusOK, a.Presence.GetOnlineUsers(), nil)
}

func (a *API) setStatus(c *gin.Context) {
	var req struct {
		Status string `json:"status" binding:"required"`
	}
	if !bind(c, &req) {
		return
	}
	err := a.Presence.SetStatus(c.Request.Context(), c.GetUint("user_id"), req.Status)
	respond(c, http.StatusOK, nil, err)
}
