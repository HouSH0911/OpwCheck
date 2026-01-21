package main

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

// 监控板卡状态

func monitorBoards(config Config) {
	for {
		log.Println("开始检查板卡状态...")

		var wg sync.WaitGroup
		sem := make(chan struct{}, 10) // 限制并发数
		results := make(map[string]BoardStatusResponse)
		var resultsMutex sync.Mutex

		for _, board := range config.Boards {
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

								// 初始状态为abnormal且类型为unknown时不需要告警
								// if currentStatus == "abnormal" && currentType == "unknown" {
								// 	if !boardStatus.BoardAlerts[boardNo] {
								// 		message := "上述槽位分流展示状态异常，请及时登录设备排查故障，确认板卡状态！"
								// 		data := EmailTemplateData{
								// 			Subject:    "板卡异常",
								// 			AlertTitle: "板卡状态异常",
								// 			IP:         ip,
								// 			Slot:       boardNo,
								// 			Message:    message,
								// 			Value:      fmt.Sprintf("当前状态：%s", currentStatus),
								// 		}
								// 		sendEmail(config.Email, "severe", data)
								// 		boardStatus.BoardAlerts[boardNo] = true
								// 		log.Printf("设备 %s 的 %s 号槽位板卡状态异常：%s,请确认告警邮件已发送", ip, boardNo, currentStatus)
								// 	}
								// }
								continue // 跳过后续比较逻辑
							}

							// 忽略初始状态为offline且类型为空的板卡
							if lastStatus == "offline" && currentType == "" {
								continue
							}

							// 状态从normal变为其他状态时告警
							if lastStatus == "normal" && currentStatus != "normal" {
								if !boardStatus.BoardAlerts[boardNo] {
									message := "槽位状态发生变化，请及时确认板卡状态是否正常"
									data := EmailTemplateData{
										Subject:    "板卡异常",
										AlertTitle: "板卡状态异常变化",
										IP:         ip,
										Slot:       boardNo,
										Message:    message,
										Value:      fmt.Sprintf("状态变化 %s → %s", lastStatus, currentStatus),
									}
									sendEmail(config.Email, "severe", data)
									boardStatus.BoardAlerts[boardNo] = true
									log.Printf("设备 %s 的 %s 号槽位板卡状态发生变化：%s -> %s,请确认告警邮件已发送", ip, boardNo, lastStatus, currentStatus)
								}
							} else if lastStatus != "normal" && currentStatus == "normal" {
								if boardStatus.BoardAlerts[boardNo] {
									message := "槽位状态已恢复正常 normal，板卡已恢复工作。"
									data := EmailTemplateData{
										Subject:    "板卡恢复",
										AlertTitle: "板卡状态恢复",
										IP:         ip,
										Slot:       boardNo,
										Message:    message,
										Value:      fmt.Sprintf("当前状态：%s", currentStatus),
									}

									sendEmail(config.Email, "success", data)
									boardStatus.BoardAlerts[boardNo] = false
									log.Printf("设备 %s 的 %s 号槽位板卡状态恢复正常：%s,请确认恢复邮件已发送", ip, boardNo, currentStatus)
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
		time.Sleep(300 * time.Second)
	}
}
