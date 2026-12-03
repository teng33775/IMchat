package repository

import (
	"database/sql"
	"net"
	"strconv"
	"time"

	"chat-app/internal/model"
	"chat-app/pkg/config"

	mysqlconfig "github.com/go-sql-driver/mysql"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

func InitDB(cfg config.Database) (*gorm.DB, *sql.DB, error) {
	dsn := mysqlconfig.NewConfig()
	dsn.Net = "tcp"
	dsn.Addr = net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	dsn.User, dsn.Passwd, dsn.DBName = cfg.User, cfg.Password, cfg.DBName
	dsn.Params = map[string]string{"charset": cfg.Charset}
	dsn.ParseTime = true
	dsn.Timeout, dsn.ReadTimeout, dsn.WriteTimeout = 5*time.Second, 5*time.Second, 5*time.Second
	pool, err := sql.Open("mysql", dsn.FormatDSN())
	if err != nil {
		return nil, nil, err
	}
	pool.SetMaxOpenConns(20)
	pool.SetMaxIdleConns(10)
	pool.SetConnMaxLifetime(5 * time.Minute)
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: pool}), &gorm.Config{
		TranslateError: true,
		Logger:         logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		pool.Close()
		return nil, nil, err
	}
	return db, pool, nil
}

func AutoMigrate(db *gorm.DB) error {
	if err := db.AutoMigrate(&model.User{}, &model.Room{}, &model.RoomMember{}, &model.Attachment{}, &model.AttachmentBlob{},
		&model.Message{}, &model.UserSession{}, &model.Notification{},
		&model.DeliveryOutbox{}, &model.DeliverySequence{}); err != nil {
		return err
	}
	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.DeliverySequence{ID: 1}).Error
}
