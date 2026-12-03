package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/viper"
)

type Database struct {
	Driver, Host, User, Password, DBName, Charset string
	Port                                          int
}

type Redis struct {
	Host, Password string
	Port, DB       int
}

type WebSocket struct {
	ReadBufferSize int   `mapstructure:"read_buffer_size"`
	WriteBufferSize int  `mapstructure:"write_buffer_size"`
	HandshakeTimeout     time.Duration                      `mapstructure:"handshake_timeout"`
	PingPeriod           time.Duration                      `mapstructure:"ping_period"`
	PongWait             time.Duration                      `mapstructure:"pong_wait"`
	MaxMessageSize int64 `mapstructure:"max_message_size"`
}

type Config struct {
	Server struct {
		Host, Mode string
		Port int
	}
	Database Database
	Redis Redis
	WebSocket WebSocket
	JWT struct {
		Secret string
		Expire time.Duration
	}
}

func LoadConfig(path string) (Config, error) {
	var cfg Config
	v := viper.New()
	v.SetConfigFile(path)
	v.SetEnvPrefix("IMCHAT")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()
	if err := v.ReadInConfig(); err != nil {
		return cfg, err
	}
	if err := v.Unmarshal(&cfg); err != nil {
		return cfg, err
	}
	if cfg.Database.Driver != "mysql" || cfg.Database.DBName == "" {
		return cfg, fmt.Errorf("配置需要 MySQL 和非空数据库名")
	}
	if len(cfg.JWT.Secret) < 32 || cfg.JWT.Expire <= 0 {
		return cfg, fmt.Errorf("请设置至少 32 字节的 IMCHAT_JWT_SECRET 和正数 JWT 有效期")
	}
	w := cfg.WebSocket
	if w.ReadBufferSize <= 0 || w.WriteBufferSize <= 0 || w.HandshakeTimeout <= 0 ||
		w.PingPeriod <= 0 || w.PingPeriod >= w.PongWait || w.MaxMessageSize <= 0 {
		return cfg, fmt.Errorf("WebSocket 配置无效，心跳周期必须小于 Pong 等待时间")
	}
	switch cfg.Server.Mode {
	case "debug", "release", "test":
	default:
		return cfg, fmt.Errorf("Gin 运行模式无效")
	}
	return cfg, nil
}
