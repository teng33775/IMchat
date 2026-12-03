package service

import (
	"context"
	"strings"
	"unicode/utf8"

	"chat-app/internal/model"
	"chat-app/internal/repository"
)

type Rooms struct {
	store *repository.Store
}

func NewRooms(store *repository.Store) *Rooms {
	return &Rooms{store: store}
}

func (s *Rooms) CreateRoom(ctx context.Context, owner uint, name, description string) (model.Room, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 100 || utf8.RuneCountInString(description) > 255 {
		return model.Room{}, ErrInvalid
	}
	room := model.Room{Name: name, Description: description, Type: "public", CreatedBy: owner}
	err := s.store.CreateRoom(ctx, &room)
	return room, err
}

func (s *Rooms) JoinRoom(ctx context.Context, room, user uint) error {
	return s.store.JoinRoom(ctx, room, user)
}

func (s *Rooms) LeaveRoom(ctx context.Context, room, user uint) error {
	left, err := s.store.LeaveRoom(ctx, room, user)
	if err == nil && !left {
		return ErrForbidden
	}
	return err
}

func (s *Rooms) GetRoom(ctx context.Context, room, user uint) (model.Room, error) {
	return s.store.GetRoom(ctx, room, user)
}

func (s *Rooms) GetUserRooms(ctx context.Context, user uint) ([]model.Room, error) {
	return s.store.GetUserRooms(ctx, user)
}
