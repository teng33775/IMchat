package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"time"

	"chat-app/internal/handler"
	"chat-app/internal/repository"
	"chat-app/internal/service"
	"chat-app/pkg/config"
	"chat-app/pkg/websocket"

	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
)

func main() {
	configPath := flag.String("config", "config/config.yaml", "配置文件路径")
	dispatch := flag.Bool("dispatch", true, "运行消息分发任务")
	deliveryAddr := flag.String("delivery-grpc", "", "订阅本地 gRPC 投递服务，例如 127.0.0.1:9090")
	flag.Parse()
	if err := run(*configPath, *dispatch, *deliveryAddr); err != nil {
		log.Fatal(err)
	}
}

func run(path string, dispatch bool, deliveryAddr string) error {
	cfg, err := config.LoadConfig(path)
	if err != nil {
		return fmt.Errorf("加载配置: %w", err)
	}
	db, pool, err := repository.InitDB(cfg.Database)
	if err != nil {
		return fmt.Errorf("初始化 MySQL: %w", err)
	}
	defer pool.Close()
	if err := repository.AutoMigrate(db); err != nil {
		return fmt.Errorf("迁移数据库: %w", err)
	}
	cache := redis.NewClient(&redis.Options{
		Addr:     net.JoinHostPort(cfg.Redis.Host, strconv.Itoa(cfg.Redis.Port)),
		Password: cfg.Redis.Password, DB: cfg.Redis.DB,
		DialTimeout: 3 * time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second,
	})
	defer cache.Close()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	err = cache.Ping(ctx).Err()
	stop()
	if err != nil {
		return fmt.Errorf("连接 Redis: %w", err)
	}
	store := repository.NewStore(db)
	attachments := service.NewAttachments(store)
	hub := websocket.NewHub()
	defer hub.Close()
	api := &handler.API{
		Auth:          service.NewAuth(store, cfg.JWT.Secret, cfg.JWT.Expire),
		Chat:          service.NewChat(store),
		Rooms:         service.NewRooms(store),
		Notifications: service.NewNotifications(store),
		Presence:      service.NewPresence(store, cache, hub, 5*cfg.WebSocket.PongWait),
		Attachments:   attachments,
	}
	gin.SetMode(cfg.Server.Mode)
	r := gin.Default()
	if err := r.SetTrustedProxies(nil); err != nil {
		return err
	}
	r.GET("/health", health(pool, cache))
	api.RegisterRoutes(r)
	r.GET("/ws", api.RequireAuth, api.HandleWebSocket(hub, cfg.WebSocket))

	server := &http.Server{
		Addr:    net.JoinHostPort(cfg.Server.Host, strconv.Itoa(cfg.Server.Port)),
		Handler: r, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 20 * time.Second, IdleTimeout: 60 * time.Second,
	}
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	signalCtx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	waitDelivery, err := service.StartDelivery(signalCtx, store, hub, dispatch, deliveryAddr, cfg.JWT.Secret)
	if err != nil {
		cancel()
		return err
	}
	cleanupDone := make(chan struct{})
	go func() {
		defer close(cleanupDone)
		attachments.Cleanup(signalCtx)
	}()
	defer func() {
		cancel()
		waitDelivery()
		<-cleanupDone
	}()
	log.Printf("IMchat 监听 %s", listener.Addr())
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-signalCtx.Done()
		hub.Close()
		shutdownCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
		}
	}()
	err = server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		<-shutdownDone
		return nil
	}
	return err
}

func health(db *sql.DB, cache *redis.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if db.PingContext(ctx) != nil || cache.Ping(ctx).Err() != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unavailable"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok", "message": "服务运行正常"})
	}
}
