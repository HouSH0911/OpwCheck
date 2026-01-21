package main

import (
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 监控端口状态
func monitorPorts(config Config) {
	for {
		log.Println("开始检查端口状态...")

		var wg sync.WaitGroup
		sem := make(chan struct{}, 10) // 限制并发数
		results := make(map[string]PortStatusResponse)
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
						PortAlerts:        make(map[string]bool),
						PortUtilAlerts:    make(map[string]bool),
						PortRxErrorAlerts: make(map[string]bool),
						PortTxErrorAlerts: make(map[string]bool),
						PortDetails:       make(map[string]*PortDetail),
					}
				}
				boardStatus := statuses[key]
				statusesMutex.Unlock()

				// 距离上次检查至少20秒
				if time.Since(boardStatus.LastPortTime) < 20*time.Second {
					return
				}

				ports, err := checkPortStatus(ip, port)
				if err != nil {
					log.Printf("板卡 %s 端口状态检查失败: %v", ip, err)
					return
				}

				// 获取所有端口的计数器数据
				counters, err := checkPortRatio(ip, port)
				if err != nil {
					log.Printf("板卡 %s 端口计数器获取失败: %v", ip, err)
					// 继续处理，使用之前的数据
				}

				statusesMutex.Lock()
				defer statusesMutex.Unlock()

				// 更新检查时间
				boardStatus.LastPortTime = time.Now()

				// 保存结果用于后续打印
				resultsMutex.Lock()
				results[ip] = ports
				resultsMutex.Unlock()

				// 创建端口计数器映射
				counterMap := make(map[string]PortCounter)
				for _, counterArray := range counters {
					for _, counter := range counterArray {
						counterMap[counter.Port] = counter
					}
				}

				// 检查所有端口状态
				for _, portArray := range ports {
					for _, portData := range portArray {
						portName := portData.Port
						slot := strings.Split(portName, "/")[0]

						// 确保端口状态存在
						if _, exists := boardStatus.PortAlerts[portName]; !exists {
							boardStatus.PortAlerts[portName] = false
						}
						if _, exists := boardStatus.PortUtilAlerts[portName]; !exists {
							boardStatus.PortUtilAlerts[portName] = false
						}
						if _, exists := boardStatus.PortTxErrorAlerts[portName]; !exists {
							boardStatus.PortTxErrorAlerts[portName] = false
						}
						if _, exists := boardStatus.PortRxErrorAlerts[portName]; !exists {
							boardStatus.PortRxErrorAlerts[portName] = false
						}

						// 初始化端口详情
						if _, exists := boardStatus.PortDetails[portName]; !exists {
							boardStatus.PortDetails[portName] = &PortDetail{
								Speed:       portData.Speed,
								Initialized: false, // 初始状态
							}
						}

						// 处理端口状态
						if portData.Link == "down" {
							if !boardStatus.PortAlerts[portName] {
								message := "接口link状态为down，请立即排查！"
								data := EmailTemplateData{
									Subject:    "端口DOWN",
									AlertTitle: "端口链路中断",
									IP:         ip,
									Slot:       slot,
									Port:       portName,
									Message:    message,
								}
								sendEmail(config.Email, "severe", data)
								boardStatus.PortAlerts[portName] = true
								log.Printf("设备 %s 的 %s 号槽位端口 %s 状态 down, 请确认告警邮件已发送", ip, slot, portName)
							}
						} else if boardStatus.PortAlerts[portName] {
							message := "接口状态已恢复为up，端口已恢复工作。"
							data := EmailTemplateData{
								Subject:    "端口恢复",
								AlertTitle: "端口link状态恢复",
								IP:         ip,
								Slot:       slot,
								Port:       portName,
								Message:    message,
							}
							sendEmail(config.Email, "success", data)
							boardStatus.PortAlerts[portName] = false
							log.Printf("设备 %s 的 %s 号槽位端口 %s 状态已 UP, 请确认恢复邮件已发送", ip, slot, portName)
						}

						// 如果端口down，跳过利用率和错误检查
						if portData.Link == "down" {
							continue
						}

						// 处理端口利用率告警
						if counter, ok := counterMap[portName]; ok {

							// 获取当前速率和带宽
							rxBps, _ := strconv.ParseFloat(counter.RxBps, 64)
							txBps, _ := strconv.ParseFloat(counter.TxBps, 64)

							// 解析带宽（例如"100G" -> 100 * 1000 * 1000 * 1000 bps）
							speedStr := boardStatus.PortDetails[portName].Speed
							speed := 0.0
							if strings.HasSuffix(speedStr, "G") {
								speedValue, _ := strconv.ParseFloat(strings.TrimSuffix(speedStr, "G"), 64)
								speed = speedValue * 1e9 // 转换为bps
							} else if strings.HasSuffix(speedStr, "M") {
								speedValue, _ := strconv.ParseFloat(strings.TrimSuffix(speedStr, "M"), 64)
								speed = speedValue * 1e6 // 转换为bps
							}

							// 计算利用率（速率是kbps，需要转换为bps）
							rxUtil := 0.0
							txUtil := 0.0
							if speed > 0 {
								rxUtil = (rxBps * 1000) / speed * 100 // 转换为百分比
								txUtil = (txBps * 1000) / speed * 100
							}
							// 获取错误计数
							currentRxFcsError, _ := strconv.ParseUint(counter.RxFcsError, 10, 64)
							currentTxFcsError, _ := strconv.ParseUint(counter.TxFcsError, 10, 64)
							currentRxDrop, _ := strconv.ParseUint(counter.RxDrop, 10, 64)
							log.Printf("分流 %s 端口 %s 状态: 接收速率 %.2f kbps, 发送速率 %.2f kbps, 接收错误 %d, 发送错误 %d, 接收丢包 %d, 接收利用率 %.2f%%, 发送利用率 %.2f%%",
								ip, portName, rxBps, txBps, currentRxFcsError, currentTxFcsError, currentRxDrop, rxUtil, txUtil)

							utilThreshold := config.PortUtilizationThreshold
							if utilThreshold == 0 {
								utilThreshold = 80.0 // 默认值
							}

							if rxUtil > utilThreshold || txUtil > utilThreshold {
								if !boardStatus.PortUtilAlerts[portName] {
									//message := fmt.Sprintf("IP地址：%s \n槽位/端口号：%s \n告警信息：端口利用率超过阈值%.2f%%！接收利用率: %.2f%%，发送利用率: %.2f%%",
									//ip, portName, utilThreshold, rxUtil, txUtil)
									message := "端口利用率超过阈值！"
									data := EmailTemplateData{
										Subject:    "利用率过高",
										AlertTitle: "端口利用率超过阈值",
										IP:         ip,
										Port:       portName,
										Message:    message,
										Value:      fmt.Sprintf("接收: %.2f%%，发送: %.2f%%", rxUtil, txUtil),
										Threshold:  fmt.Sprintf("%.2f%%", utilThreshold),
									}
									sendEmail(config.Email, "warning", data)
									boardStatus.PortUtilAlerts[portName] = true
									log.Printf("设备 %s 的 %s 号槽位端口 %s 利用率过高: 接收: %.2f%%，发送: %.2f%%, 请确认告警邮件已发送", ip, slot, portName, rxUtil, txUtil)
								}
							} else if boardStatus.PortUtilAlerts[portName] {
								//message := fmt.Sprintf("恢复: %s\n信息：%s 端口利用率已恢复正常\n接收利用率: %.2f%%，发送利用率: %.2f%%",
								//ip, portName, rxUtil, txUtil)
								message := "端口利用率已降低！"
								data := EmailTemplateData{
									Subject:    "利用率恢复",
									AlertTitle: "端口利用率恢复正常",
									IP:         ip,
									Port:       portName,
									Message:    message,
									Value:      fmt.Sprintf("接收: %.2f%%，发送: %.2f%%", rxUtil, txUtil),
								}
								sendEmail(config.Email, "success", data)
								boardStatus.PortUtilAlerts[portName] = false
								log.Printf("设备 %s 的 %s 号槽位端口 %s 利用率已降低: 接收: %.2f%%，发送: %.2f%%, 请确认恢复邮件已发送", ip, slot, portName, rxUtil, txUtil)
							}

						}

						// 处理错误增长告警
						if counter, ok := counterMap[portName]; ok {
							currentRxFcsError, _ := strconv.ParseUint(counter.RxFcsError, 10, 64)
							currentTxFcsError, _ := strconv.ParseUint(counter.TxFcsError, 10, 64)
							currentRxDrop, _ := strconv.ParseUint(counter.RxDrop, 10, 64)
							portDetail := boardStatus.PortDetails[portName]
							lastRxFcsError := boardStatus.PortDetails[portName].LastRxFcsError
							lastTxFcsError := boardStatus.PortDetails[portName].LastTxFcsError
							lastRxDrop := boardStatus.PortDetails[portName].LastRxDrop
							// 如果是初始状态，只记录当前值，不进行告警判断
							if !portDetail.Initialized {
								// 设置初始值并标记为已初始化
								portDetail.LastRxFcsError = currentRxFcsError
								portDetail.LastTxFcsError = currentTxFcsError
								portDetail.LastRxDrop = currentRxDrop
								portDetail.Initialized = true
								continue
							}
							// 检查接收错误增长
							// 处理接收错误
							// 接收错误处理
							if currentRxFcsError < lastRxFcsError {
								// 计数器重置，仅更新值不告警
								portDetail.LastRxFcsError = currentRxFcsError
							} else {
								rxIncrement := currentRxFcsError - lastRxFcsError
								// 检查接收错误增长
								if rxIncrement > 80 {
									if !boardStatus.PortRxErrorAlerts[portName] {
										message := "接收端口错误计数增加！"
										data := EmailTemplateData{
											Subject:    "接收错包增长",
											AlertTitle: "端口接收错误包计数增长",
											IP:         ip,
											Port:       portName,
											Message:    message,
											Value:      fmt.Sprintf("当前值：%d，增量：%d，当前设置为5分钟增长100个错包告警。", currentRxFcsError, rxIncrement),
										}
										sendEmail(config.Email, "severe", data)
										boardStatus.PortRxErrorAlerts[portName] = true
										log.Printf("设备 %s 的 %s 号槽位端口 %s 接收错包增长了 %d, 请确认告警邮件已发送", ip, slot, portName, rxIncrement)
									}
								} else if boardStatus.PortRxErrorAlerts[portName] {
									message := "接收端口错误计数稳定！"
									data := EmailTemplateData{
										Subject:    "接收错包稳定",
										AlertTitle: "端口接收错误包计数稳定",
										IP:         ip,
										Port:       portName,
										Message:    message,
										Value:      fmt.Sprintf("当前值：%d，增量：%d", currentRxFcsError, rxIncrement),
									}
									sendEmail(config.Email, "success", data)
									boardStatus.PortRxErrorAlerts[portName] = false
									log.Printf("设备 %s 的 %s 号槽位端口 %s 接收错包无增长, 请确认恢复邮件已发送", ip, slot, portName)
								}
							}
							if currentTxFcsError < lastTxFcsError {
								portDetail.LastTxFcsError = currentTxFcsError
							} else {
								// 处理发送错误（独立逻辑）
								txIncrement := currentTxFcsError - lastTxFcsError

								// 检查发送错误增长
								if txIncrement > 80 {
									if !boardStatus.PortTxErrorAlerts[portName] {
										message := "发送端口错误计数增加！"
										data := EmailTemplateData{
											Subject:    "发送错包增长",
											AlertTitle: "端口发送错误包计数增长",
											IP:         ip,
											Port:       portName,
											Message:    message,
											Value:      fmt.Sprintf("当前值：%d，增量：%d，设置为5分钟增长100告警。", currentTxFcsError, txIncrement),
										}
										sendEmail(config.Email, "severe", data)
										boardStatus.PortTxErrorAlerts[portName] = true
										log.Printf("设备 %s 的 %s 号槽位端口 %s 发送错包增长了 %d, 请确认告警邮件已发送", ip, slot, portName, txIncrement)
									}
								} else if boardStatus.PortTxErrorAlerts[portName] {
									message := "发送端口错误计数已稳定"
									data := EmailTemplateData{
										Subject:    "发送错包稳定",
										AlertTitle: "端口发送错误包计数稳定",
										IP:         ip,
										Port:       portName,
										Message:    message,
										Value:      fmt.Sprintf("当前值：%d，增量：%d", currentTxFcsError, txIncrement),
									}
									sendEmail(config.Email, "success", data)
									boardStatus.PortTxErrorAlerts[portName] = false
									log.Printf("设备 %s 的 %s 号槽位端口 %s 发送错包无增长, 请确认恢复邮件已发送", ip, slot, portName)
								}

							}

							// 更新错误计数
							boardStatus.PortDetails[portName].LastRxFcsError = currentRxFcsError
							boardStatus.PortDetails[portName].LastTxFcsError = currentTxFcsError

							// 新增丢包监控逻辑

							// 接收丢包检查
							if currentRxDrop < lastRxDrop {
								lastRxDrop = currentRxDrop // 计数器重置
							} else {
								rxDropIncrement := currentRxDrop - lastRxDrop
								if rxDropIncrement > 150 { // 超过150个丢包
									if !boardStatus.PortRxDropAlerts[portName] {
										message := "接收端口丢包计数增加！"
										data := EmailTemplateData{
											Subject:    "接收丢包增长",
											AlertTitle: "端口接收丢包计数增长",
											IP:         ip,
											Port:       portName,
											Message:    message,
											Value:      fmt.Sprintf("当前值：%d，增量：%d，设置为5分钟增长120个包告警。", currentRxDrop, rxDropIncrement),
										}
										sendEmail(config.Email, "warning", data)
										boardStatus.PortRxDropAlerts[portName] = true
										log.Printf("设备 %s 的 %s 号槽位端口 %s 接收丢包增长了 %d, 请确认告警邮件已发送", ip, slot, portName, rxDropIncrement)
									}
								} else if boardStatus.PortRxDropAlerts[portName] {
									message := "接收端口丢包计数已稳定"
									data := EmailTemplateData{
										Subject:    "接收丢包稳定",
										AlertTitle: "端口接收丢包计数稳定",
										IP:         ip,
										Port:       portName,
										Message:    message,
										Value:      fmt.Sprintf("当前值：%d，增量：%d", currentRxDrop, rxDropIncrement),
									}
									sendEmail(config.Email, "success", data)
									boardStatus.PortRxDropAlerts[portName] = false
									log.Printf("设备 %s 的 %s 号槽位端口 %s 接收丢包无增长, 请确认恢复邮件已发送", ip, slot, portName)
								}
							}
							// 更新丢包计数
							boardStatus.PortDetails[portName].LastRxDrop = currentRxDrop
						}

					}
				}
			}(board)
		}

		wg.Wait()

		// 打印所有端口状态（等待所有结果完成）
		log.Println("所有端口状态检查完成，开始打印汇总信息...")
		for ip, ports := range results {
			statusInfo := []string{}
			for _, portArray := range ports {
				for _, portData := range portArray {
					statusInfo = append(statusInfo, fmt.Sprintf("%s:%s", portData.Port, portData.Link))
				}
			}
			log.Printf("设备 %s 端口状态: %s", ip, strings.Join(statusInfo, ", "))
		}

		log.Println("端口状态检查完成")
		time.Sleep(240 * time.Second)
	}
}
