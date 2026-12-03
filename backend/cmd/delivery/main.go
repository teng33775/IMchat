package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"

	"chat-app/internal/deliveryrpc"
	"chat-app/internal/repository"
	"chat-app/internal/service"
	"chat-app/pkg/config"
)

func main() {
	path := flag.String("config", "config/config.yaml", "配置文件路径")
	addr := flag.String("listen", "127.0.0.1:9090", "本地 gRPC 监听地址")
	flag.Parse()
	if err := run(*path, *addr); err != nil {
		log.Fatal(err)
	}
}

func run(path, addr string) error {
	if err := deliveryrpc.LoopbackAddress(addr); err != nil {
		return err
	}
	cfg, err := config.LoadConfig(path)
	if err != nil {
		return err
	}
	db, pool, err := repository.InitDB(cfg.Database)
	if err != nil {
		return fmt.Errorf("初始化 MySQL: %w", err)
	}
	defer pool.Close()
	if err := repository.AutoMigrate(db); err != nil {
		return fmt.Errorf("迁移数据库: %w", err)
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	store := repository.NewStore(db)
	server := deliveryrpc.NewServer(store, cfg.JWT.Secret)
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.RunDispatcher(ctx, store)
	}()
	go func() {
		<-ctx.Done()
		server.Stop()
	}()
	defer func() {
		cancel()
		<-done
	}()
	log.Printf("IMchat gRPC 投递服务监听 %s", listener.Addr())
	return server.Serve(listener)
}
