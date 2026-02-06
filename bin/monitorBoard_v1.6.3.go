package main

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

// 监控板卡状态

func monitorBoards() {
	for {
		configMutex.RLock()
		cfg := config // 发生值拷贝，cfg 成为当前时刻最新配置的快照
		configMutex.RUnlock()
		log.Println("开始检查板卡状态...")

		var wg sync.WaitGroup
		sem := make(chan struct{}, 10) // 限制并发数
		results := make(map[string]BoardStatusResponse)
		var resultsMutex sync.Mutex

		for _, board := range cfg.Boards {
			wg.Add(1)
			sem <- struct{}{}

			go func(board BoardConfig) {
				defer wg.Done()
				defer func() { <-sem }()

				ip := board.IP
				port := board.APIPort
				key := ip

				// 确保状态存在
				statusesMutex.Lock()
				if statuses[key] == nil {
					statuses[key] = &BoardMonitorStatus{
						IP:                ip,
						BoardAlerts:       make(map[string]bool),
						LastBoardStatus:   make(map[string]string),
						PortAlerts:        make(map[string]bool),
						PortUtilAlerts:    make(map[string]bool),
						PortRxErrorAlerts: make(map[string]bool),
						PortTxErrorAlerts: make(map[string]bool),
						PortDetails:       make(map[string]*PortDetail),
					}
				}
				boardStatus := statuses[key]
				statusesMutex.Unlock()

				// 距离上次检查至少10秒
				if time.Since(boardStatus.LastBoardTime) < 10*time.Second {
					return
				}

				response, err := checkBoardStatus(ip, port)
				if err != nil {
					log.Printf("板卡 %s 状态检查失败: %v", ip, err)
					return
				}

				statusesMutex.Lock()
				defer statusesMutex.Unlock()

				// 更新检查时间
				boardStatus.LastBoardTime = time.Now()

				// 保存结果用于后续打印
				resultsMutex.Lock()
				results[ip] = response
				resultsMutex.Unlock()

				// 检查所有板卡状态
				if len(response) > 0 {
					for _, boardArray := range response {
						for _, boardData := range boardArray {
							boardNo := boardData.BoardNo
							currentStatus := boardData.Status
							currentType := boardData.Type

							// 获取上次状态（如果不存在则初始化）
							lastStatus, exists := boardStatus.LastBoardStatus[boardNo]
							if !exists {
								boardStatus.LastBoardStatus[boardNo] = currentStatus
								lastStatus = currentStatus

								continue // 跳过后续比较逻辑
							}

							// 忽略初始状态为offline且类型为空的板卡
							if lastStatus == "offline" && currentType == "" {
								continue
							}

							// 状态从normal变为其他状态时告警
							if lastStatus == "normal" && currentStatus != "normal" {
								if !boardStatus.BoardAlerts[boardNo] {
									if cfg.AlertSwitches.BoardStatus {
										message := "槽位状态发生变化，请及时确认板卡状态是否正常"
										data := EmailTemplateData{
											Subject:       "板卡异常",
											AlertTitle:    "板卡状态异常变化",
											IP:            ip,
											HouseLocation: board.HouseLocation,
											Slot:          boardNo,
											Message:       message,
											Value:         fmt.Sprintf("状态变化 %s → %s", lastStatus, currentStatus),
										}
										sendAlert("severe", data)
										log.Printf("设备 %s 的 %s 号槽位板卡状态发生变化：%s -> %s,请确认告警已发送", ip, boardNo, lastStatus, currentStatus)
									}
									boardStatus.BoardAlerts[boardNo] = true
								}
							} else if lastStatus != "normal" && currentStatus == "normal" {
								if boardStatus.BoardAlerts[boardNo] {
									if cfg.AlertSwitches.BoardStatus {
										message := "槽位状态已恢复正常 normal，板卡已恢复工作。"
										data := EmailTemplateData{
											Subject:       "板卡恢复",
											AlertTitle:    "板卡状态恢复",
											IP:            ip,
											HouseLocation: board.HouseLocation,
											Slot:          boardNo,
											Message:       message,
											Value:         fmt.Sprintf("当前状态：%s", currentStatus),
										}
										sendAlert("success", data)
										log.Printf("设备 %s 的 %s 号槽位板卡状态恢复正常：%s,请确认恢复已发送", ip, boardNo, currentStatus)
									}
									boardStatus.BoardAlerts[boardNo] = false
								}
							}

							// 更新当前状态记录
							boardStatus.LastBoardStatus[boardNo] = currentStatus
						}
					}
				}
			}(board)
		}

		wg.Wait()

		// 打印所有板卡状态（等待所有结果完成）
		log.Println("所有板卡状态检查完成，开始打印汇总信息...")
		for ip, response := range results {
			if len(response) > 0 {
				statusInfo := []string{}
				for _, boardArray := range response {
					for _, boardData := range boardArray {
						statusInfo = append(statusInfo, fmt.Sprintf("%s槽位:%s", boardData.BoardNo, boardData.Status))
					}
				}
				log.Printf("设备 %s 状态: %s", ip, strings.Join(statusInfo, ", "))
			}
		}

		log.Println("板卡状态检查完成")
		// 从全局配置读取间隔时间 (支持热加载)
		configMutex.RLock()
		boardInterval := cfg.MonitorBoardInterval
		configMutex.RUnlock()
		if boardInterval == 0 {
			boardInterval = 300 // 默认值 300 秒
		}

		time.Sleep(time.Duration(boardInterval) * time.Second)
	}
}

// 监控健康状态
func monitorHealth() {
	for {
		configMutex.RLock()
		cfg := config // 发生值拷贝，cfg 成为当前时刻最新配置的快照
		configMutex.RUnlock()
		log.Println("开始健康检查...")

		// 遍历所有板卡
		for _, board := range cfg.Boards {
			ip := board.IP
			port := board.APIPort

			// 确保健康状态存在
			healthStatusMutex.Lock()
			if healthStatuses[ip] == nil {
				healthStatuses[ip] = &HealthMonitorStatus{
					Alerts: make(map[string]bool),
				}
			}
			healthStatus := healthStatuses[ip]
			healthStatusMutex.Unlock()

			response, err := checkHealth(ip, port)
			if err != nil {
				log.Printf("板卡 %s 健康检查失败: %v", ip, err)
				continue
			}

			// 检查所有目标状态
			for _, health := range response {
				target := health.Target
				alive := health.Alive

				// 确保目标的状态存在
				if _, exists := healthStatus.Alerts[target]; !exists {
					healthStatus.Alerts[target] = false
				}

				if !alive {
					if !healthStatus.Alerts[target] {
						if cfg.AlertSwitches.HealthCheck {
							message := "子板通信异常，请立即排查！"
							data := EmailTemplateData{
								Subject:       "子板异常",
								AlertTitle:    "子板通信异常",
								IP:            ip,
								HouseLocation: board.HouseLocation,
								Slot:          target,
								Message:       message,
								Value:         "子板通信失联,请检查子板是否在线，是否可以ping通！",
							}
							sendAlert("severe", data)
							log.Printf("设备 %s 的 %s 号槽位通信异常, 请确认告警已发送", ip, target)
						}
						healthStatus.Alerts[target] = true
					}
				} else if healthStatus.Alerts[target] {
					if cfg.AlertSwitches.HealthCheck {
						message := "子板通信已恢复，子板已恢复工作。"
						data := EmailTemplateData{
							Subject:       "子板恢复",
							AlertTitle:    "子板通信恢复",
							IP:            ip,
							HouseLocation: board.HouseLocation,
							Slot:          target,
							Message:       message,
						}
						sendAlert("success", data)
						log.Printf("设备 %s 的 %s 号槽位通信已恢复, 请确认恢复已发送", ip, target)
					}
					healthStatus.Alerts[target] = false
				}
			}
		}

		log.Println("健康检查完成")
		// 从全局配置读取间隔时间 (支持热加载)
		configMutex.RLock()
		healthInterval := cfg.MonitorHealthInterval
		configMutex.RUnlock()
		if healthInterval == 0 {
			healthInterval = 300 // 默认值 300 秒
		}

		time.Sleep(time.Duration(healthInterval) * time.Second)
	}
}
