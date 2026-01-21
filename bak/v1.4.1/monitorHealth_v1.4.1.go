package main

import (
	"log"
	"time"
)

// 监控健康状态
func monitorHealth(config Config) {
	for {
		log.Println("开始健康检查...")

		// 遍历所有板卡
		for _, board := range config.Boards {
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

						message := "子板通信异常，请立即排查！"
						data := EmailTemplateData{
							Subject:    "子板异常",
							AlertTitle: "子板通信异常",
							IP:         ip,
							Slot:       target,
							Message:    message,
							Value:      "子板通信失联,请检查子板是否在线，是否可以ping通！",
						}
						sendEmail(config.Email, "severe", data)
						healthStatus.Alerts[target] = true
						log.Printf("设备 %s 的 %s 号槽位通信异常, 请确认告警邮件已发送", ip, target)
					}
				} else if healthStatus.Alerts[target] {
					message := "子板通信已恢复，子板已恢复工作。"
					data := EmailTemplateData{
						Subject:    "子板恢复",
						AlertTitle: "子板通信恢复",
						IP:         ip,
						Slot:       target,
						Message:    message,
					}
					sendEmail(config.Email, "success", data)
					healthStatus.Alerts[target] = false
					log.Printf("设备 %s 的 %s 号槽位通信已恢复, 请确认恢复邮件已发送", ip, target)
				}
			}
		}

		log.Println("健康检查完成")
		time.Sleep(300 * time.Second) // 5分钟
	}
}
