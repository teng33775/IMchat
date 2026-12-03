package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"chat-app/internal/repository"
	"chat-app/pkg/websocket"

	"github.com/go-redis/redis/v8"
)

type userPresence struct {
	connections int
	status      string
}

type Presence struct {
	mu    sync.RWMutex
	users map[uint]userPresence
	// Keep writes for a user ordered without holding the map lock during I/O.
	userLocks [64]sync.Mutex
	store     *repository.Store
	cache     *redis.Client
	hub       *websocket.Hub
	ttl       time.Duration
}

func NewPresence(store *repository.Store, cache *redis.Client, hub *websocket.Hub, ttl time.Duration) *Presence {
	return &Presence{store: store, cache: cache, hub: hub, ttl: ttl, users: make(map[uint]userPresence)}
}

func (s *Presence) Connect(ctx context.Context, user uint) error {
	defer s.lockUser(user)()
	state := s.state(user)
	state.connections++
	if state.connections > 1 {
		s.saveState(user, state)
		return nil
	}
	state.status = "online"
	return s.persist(ctx, user, state)
}

func (s *Presence) Disconnect(ctx context.Context, user uint) error {
	defer s.lockUser(user)()
	state := s.state(user)
	if state.connections == 0 {
		return nil
	}
	state.connections--
	if state.connections > 0 {
		s.saveState(user, state)
		return nil
	}
	state.status = "offline"
	return s.persist(ctx, user, state)
}

func (s *Presence) SetStatus(ctx context.Context, user uint, status string) error {
	if status != "online" && status != "away" {
		return ErrInvalid
	}
	defer s.lockUser(user)()
	state := s.state(user)
	if state.connections == 0 {
		return ErrForbidden
	}
	state.status = status
	return s.persist(ctx, user, state)
}

func (s *Presence) GetStatus(_ context.Context, user uint) (string, error) {
	state := s.state(user)
	if state.connections == 0 {
		return "offline", nil
	}
	return state.status, nil
}

func (s *Presence) GetOnlineUsers() []uint {
	s.mu.RLock()
	users := make([]uint, 0, len(s.users))
	for id := range s.users {
		users = append(users, id)
	}
	s.mu.RUnlock()
	sort.Slice(users, func(i, j int) bool { return users[i] < users[j] })
	return users
}

func (s *Presence) UpdateLastSeen(ctx context.Context, user uint) error {
	defer s.lockUser(user)()
	state := s.state(user)
	if state.connections == 0 {
		return nil
	}
	dbErr := s.store.SetPresence(ctx, user, state.status, time.Now())
	cacheErr := s.cache.Set(ctx, statusKey(user), state.status, s.ttl).Err()
	return errors.Join(dbErr, cacheErr)
}

func (s *Presence) lockUser(user uint) func() {
	lock := &s.userLocks[user%uint(len(s.userLocks))]
	lock.Lock()
	return lock.Unlock
}

func (s *Presence) state(user uint) userPresence {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.users[user]
}

func (s *Presence) saveState(user uint, state userPresence) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if state.connections == 0 {
		delete(s.users, user)
		return
	}
	s.users[user] = state
}

func statusKey(user uint) string {
	return fmt.Sprintf("user:status:%d", user)
}

func (s *Presence) persist(ctx context.Context, user uint, state userPresence) error {
	dbErr := s.store.SetPresence(ctx, user, state.status, time.Now())
	var cacheErr error
	if state.connections == 0 {
		cacheErr = s.cache.Del(ctx, statusKey(user)).Err()
	} else {
		cacheErr = s.cache.Set(ctx, statusKey(user), state.status, s.ttl).Err()
	}
	s.saveState(user, state)
	s.hub.SendToUser(user, map[string]any{"type": "presence", "user_id": user, "status": state.status})
	return errors.Join(dbErr, cacheErr)
}
