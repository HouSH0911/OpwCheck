package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"
)

func reloadConfig() error {
	configMutex.Lock() // 写锁
	defer configMutex.Unlock()

	log.Println("Reloading configuration...")

	// 检查配置文件是否存在
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		errorLogger.Printf("config.json not found in %s", filepath.Dir(configPath))
		return fmt.Errorf("config.json not found in %s", filepath.Dir(configPath))
	}

	// 读取配置文件
	configFile, err := os.ReadFile(configPath)
	if err != nil {
		errorLogger.Printf("failed to read config file: %v", err)
		return fmt.Errorf("error reading config file: %v", err)
	}

	// 解析JSON
	var newConfig Config
	if err := json.Unmarshal(configFile, &newConfig); err != nil {
		errorLogger.Printf("failed to parse config file: %v", err)
		return fmt.Errorf("error parsing config file: %v", err)
	}

	// 更新全局配置
	config = newConfig
	log.Printf("配置已重新加载 - 邮件发送: %v, 邮件接收：%v, 企业微信: %v, 告警方式(邮件/微信): %v/%v, 端口利用率阈值: %v, 邮件发送开关: %v, 错包数量阈值: %v, 丢包数量阈值: %v, 板卡状态监控间隔：%v秒, 端口状态监控间隔：%v秒, 板卡健康监控间隔：%v秒, 利用率超阈值次数告警: %v, 利用率静默期: %v分钟, 利用率难恢复次数: %v",
		config.Email.From, config.Email.Recipients, config.WechatWork.Enabled, config.AlertMethods.Email, config.AlertMethods.WechatWork, config.PortUtilizationThreshold, config.EnableEmail, config.FcsPacketnumThreshold,
		config.DropPacketnumThreshold, config.MonitorBoardInterval, config.MonitorPortInterval, config.MonitorHealthInterval, config.UtilHighThresholdCount,
		config.UtilAlertSilencePeriod, config.UtilRecoveryCount)
	return nil
}

// 监控配置文件
func startConfigWatcher() {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		log.Fatalf("Error creating watcher: %v", err)
	}
	defer watcher.Close()

	configDir := filepath.Dir(configPath)
	// 监控目录而不是单个文件
	if err := watcher.Add(configDir); err != nil {
		log.Fatalf("Error watching config directory: %v", err)
	}
	log.Printf("监控配置目录: %s", configDir)

	// 防抖计时器
	var debounceTimer *time.Timer
	debounceDelay := 500 * time.Millisecond

	for {
		select {
		case event, ok := <-watcher.Events:
			if !ok {
				return
			}

			// 只处理目标配置文件的事件
			if filepath.Base(event.Name) != "config.json" {
				continue
			}

			log.Printf("配置文件事件: %s", event)

			// 处理所有相关事件
			if event.Op&(fsnotify.Write|fsnotify.Rename|fsnotify.Create|fsnotify.Chmod) != 0 {
				// 取消之前的定时器
				if debounceTimer != nil {
					debounceTimer.Stop()
				}

				// 设置新的防抖定时器
				debounceTimer = time.AfterFunc(debounceDelay, func() {
					log.Println("配置文件变更，重新加载...")
					if err := reloadConfig(); err != nil {
						log.Printf("重新加载配置失败: %v", err)
					} else {
						log.Println("配置重新加载成功")
					}
				})
			}

		case err, ok := <-watcher.Errors:
			if !ok {
				return
			}
			log.Printf("监控错误: %v", err)
		}
	}
}
