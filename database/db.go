package database

import (
	"fmt"
	"log"
	"time"

	"video-feed/config"
	"video-feed/models"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// DB 全局数据库句柄
var DB *gorm.DB

// InitMySQL 连接 MySQL 并自动建表
func InitMySQL(cfg *config.MySQLConfig) error {
	if err := openMySQL(cfg, logger.Info); err != nil {
		return err
	}
	if err := DB.AutoMigrate(
		&models.User{},
		&models.Follow{},
		&models.Video{},
		&models.Like{},
		&models.Comment{},
		&models.OutboxEvent{},
	); err != nil {
		CloseMySQL()
		return fmt.Errorf("自动建表失败: %w", err)
	}
	log.Println("✅ 数据表自动迁移完成")
	return nil
}

// OpenMySQL 打开连接池。Worker 复用 API 创建的表结构。
func OpenMySQL(cfg *config.MySQLConfig) error {
	return openMySQL(cfg, logger.Warn)
}

func openMySQL(cfg *config.MySQLConfig, logMode logger.LogLevel) error {
	dsn := fmt.Sprintf("%s:%s@tcp(%s:%s)/%s?charset=utf8mb4&parseTime=True&loc=Local",
		cfg.User, cfg.Password, cfg.Host, cfg.Port, cfg.DBName)

	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{
		Logger:         logger.Default.LogMode(logMode),
		TranslateError: true, // 把 MySQL 1062 翻译成 gorm.ErrDuplicatedKey
	})
	if err != nil {
		return fmt.Errorf("连接 MySQL 失败: %w", err)
	}

	DB = db
	log.Println("✅ MySQL 连接成功:", cfg.DBName)

	// 连接池：不设上限时高并发会把 MySQL 连接数打满。
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("获取底层连接池失败: %w", err)
	}
	sqlDB.SetMaxOpenConns(25)
	sqlDB.SetMaxIdleConns(10)
	sqlDB.SetConnMaxLifetime(time.Hour)

	return nil
}

// CloseMySQL 关闭底层连接池。
func CloseMySQL() {
	if DB == nil {
		return
	}
	if sqlDB, err := DB.DB(); err == nil {
		_ = sqlDB.Close()
	}
}
