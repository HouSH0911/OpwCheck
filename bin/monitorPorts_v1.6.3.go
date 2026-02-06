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
func monitorPorts() {
	for {
		// ★ v1.6.1修改点：在循环开始时，加锁获取最新的全局配置副本
		configMutex.RLock()
		cfg := config // 发生值拷贝，cfg 成为当前时刻最新配置的快照
		configMutex.RUnlock()
		log.Println("开始检查端口状态...")

		var wg sync.WaitGroup
		sem := make(chan struct{}, 10) // 限制并发数
		results := make(map[string]PortStatusResponse)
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
						PortAlerts:        make(map[string]bool),
						PortUtilAlerts:    make(map[string]bool),
						PortRxErrorAlerts: make(map[string]bool),
						PortTxErrorAlerts: make(map[string]bool),
						PpsZeroAlertSent:  make(map[string]bool),
						PortDetails:       make(map[string]*PortDetail),
					}
				}
				boardStatus := statuses[key]
				// 🧱 防御性初始化，防止并发创建未完成
				if boardStatus.BoardAlerts == nil {
					boardStatus.BoardAlerts = make(map[string]bool)
				}
				if boardStatus.PortAlerts == nil {
					boardStatus.PortAlerts = make(map[string]bool)
				}
				if boardStatus.PortUtilAlerts == nil {
					boardStatus.PortUtilAlerts = make(map[string]bool)
				}
				if boardStatus.PortRxErrorAlerts == nil {
					boardStatus.PortRxErrorAlerts = make(map[string]bool)
				}
				if boardStatus.PortTxErrorAlerts == nil {
					boardStatus.PortTxErrorAlerts = make(map[string]bool)
				}
				if boardStatus.PpsZeroAlertSent == nil {
					boardStatus.PpsZeroAlertSent = make(map[string]bool)
				}
				if boardStatus.PortDetails == nil {
					boardStatus.PortDetails = make(map[string]*PortDetail)
				}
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
								if cfg.AlertSwitches.PortLink {
									message := "接口link状态为down，请立即排查！"
									data := EmailTemplateData{
										Subject:       "端口DOWN",
										AlertTitle:    "端口链路中断",
										IP:            ip,
										HouseLocation: board.HouseLocation,
										Slot:          slot,
										Port:          portName,
										Message:       message,
									}
									sendAlert("severe", data)
									log.Printf("设备 %s 的 %s 号槽位端口 %s 状态 down, 请确认告警已发送", ip, slot, portName)
								}
								boardStatus.PortAlerts[portName] = true
							}
						} else if boardStatus.PortAlerts[portName] {
							if cfg.AlertSwitches.PortLink {
								message := "接口状态已恢复为up，端口已恢复工作。"
								data := EmailTemplateData{
									Subject:       "端口恢复",
									AlertTitle:    "端口link状态恢复",
									IP:            ip,
									HouseLocation: board.HouseLocation,
									Slot:          slot,
									Port:          portName,
									Message:       message,
								}
								sendAlert("success", data)
								log.Printf("设备 %s 的 %s 号槽位端口 %s 状态已 UP, 请确认恢复已发送", ip, slot, portName)
							}
							boardStatus.PortAlerts[portName] = false
						}

						// 如果端口down，跳过利用率和错误检查
						if portData.Link == "down" {
							continue
						}
						// ===========================================================================================================
						// 利用率过高告警逻辑
						// ===========================================================================================================
						// 处理端口利用率告警
						if counter, ok := counterMap[portName]; ok {

							// 获取当前速率和带宽
							rxBps, _ := strconv.ParseFloat(counter.RxBps, 64)
							txBps, _ := strconv.ParseFloat(counter.TxBps, 64)
							rxPps, _ := strconv.ParseFloat(counter.RxPps, 64)
							txPps, _ := strconv.ParseFloat(counter.TxPps, 64)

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
							log.Printf("分流 %s 端口 %s 状态:接收速率 %.2f kbps, 发送速率 %.2f kbps, 接收PPS %.f pps, 发送PPS %.f pps, 接收错误 %d, 发送错误 %d, 接收丢包 %d, 接收利用率 %.2f%%, 发送利用率 %.2f%%",
								ip, portName, rxBps, txBps, rxPps, txPps, currentRxFcsError, currentTxFcsError, currentRxDrop, rxUtil, txUtil)

							utilThreshold := cfg.PortUtilizationThreshold
							if utilThreshold == 0 {
								utilThreshold = 80.0 // 默认值
							}
							// 获取连续告警次数配置，默认为1（即立即告警）
							configMutex.RLock()
							alertCountThreshold := cfg.UtilHighThresholdCount
							silencePeriod := cfg.UtilAlertSilencePeriod // 获取静默时间
							recoveryCountThreshold := cfg.UtilRecoveryCount
							configMutex.RUnlock()
							if alertCountThreshold <= 0 {
								alertCountThreshold = 2 // 默认连续2次
							}
							if silencePeriod <= 0 {
								silencePeriod = 60
							} // 默认静默30分钟

							if rxUtil > utilThreshold || txUtil > utilThreshold {

								// A1. 只要出现异常，立即打断“连续正常”的计数
								boardStatus.PortDetails[portName].NormalUtilCount = 0

								// 增加连续计数
								boardStatus.PortDetails[portName].HighUtilCount++
								currentHighCount := boardStatus.PortDetails[portName].HighUtilCount

								// 只有当 连续次数 >= 设定阈值 时，才考虑告警
								if currentHighCount >= alertCountThreshold {
									// 获取上次告警时间
									lastAlertTime := boardStatus.PortDetails[portName].LastUtilAlertTime

									// 检查是否处于静默期 (配置单位为分钟，这里转换为Duration)
									// 注意：如果 LastUtilAlertTime 是零值(从未告警过)，time.Since 会很大，条件自然满足
									inSilencePeriod := !lastAlertTime.IsZero() && time.Since(lastAlertTime) < time.Duration(silencePeriod)*time.Minute

									// 如果不在静默期，或者尚未标记为告警状态，则处理
									if !boardStatus.PortUtilAlerts[portName] || !inSilencePeriod {

										// 这里加一个双重检查：如果是已经在告警状态但过了静默期，也应该允许重发(作为提醒)
										// 或者严格按照您的需求：在静默期内绝对不发。

										if !inSilencePeriod {

											//message := fmt.Sprintf("IP地址：%s \n槽位/端口号：%s \n告警信息：端口利用率超过阈值%.2f%%！接收利用率: %.2f%%，发送利用率: %.2f%%",
											//ip, portName, utilThreshold, rxUtil, txUtil)
											if cfg.AlertSwitches.PortUtilization {
												message := "端口利用率超过阈值！"
												// 如果是重复告警，修改一下措辞
												if boardStatus.PortUtilAlerts[portName] {
													message = fmt.Sprintf("端口利用率持续过高 (已持续超过%d分钟)", silencePeriod)
												}
												data := EmailTemplateData{
													Subject:       "利用率过高",
													AlertTitle:    "端口利用率超过阈值",
													IP:            ip,
													HouseLocation: board.HouseLocation,
													Port:          portName,
													Message:       message,
													Value:         fmt.Sprintf("接收: %.2f%%，发送: %.2f%% (已连续 %d 次超标)", rxUtil, txUtil, currentHighCount),
													Threshold:     fmt.Sprintf("%.2f%%", utilThreshold),
												}
												sendAlert("warning", data)
												log.Printf("设备 %s 的 %s 号槽位端口 %s 利用率过高: 接收: %.2f%%，发送: %.2f%%, 请确认告警已发送", ip, slot, portName, rxUtil, txUtil)
											}
											// ★关键修改：更新告警时间
											boardStatus.PortDetails[portName].LastUtilAlertTime = time.Now()
											boardStatus.PortUtilAlerts[portName] = true
											boardStatus.PortDetails[portName].IsUtilSilenced = false // 重置静默标记
										} else {
											// 处于静默期，仅记录日志，不发邮件
											// 但我们需要更新状态以确保不会因为逻辑漏洞漏掉状态标记
											if !boardStatus.PortUtilAlerts[portName] {
												boardStatus.PortUtilAlerts[portName] = true
												boardStatus.PortDetails[portName].IsUtilSilenced = true // 标记为静默告警
												log.Printf("设备 %s 端口 %s 触发静默告警 (静默期剩余 %.1f 分钟)",
													ip, portName, float64(silencePeriod)-time.Since(lastAlertTime).Minutes())
											}
										}
									}
								}
							} else {
								// 3. 恢复逻辑
								// >>>>>>>>>>>> 分支 B: 正常状态 (Normal Utilization) <<<<<<<<<<<<

								// B1. 只要出现正常值，立即打断“连续异常”计数
								boardStatus.PortDetails[portName].HighUtilCount = 0

								// 只有当当前处于 "告警状态" 时才处理恢复
								if boardStatus.PortUtilAlerts[portName] {
									// 利用率恢复正常，重置计数器
									// B3. 增加“连续正常”计数 (延迟恢复机制)
									boardStatus.PortDetails[portName].NormalUtilCount++
									currentNormalCount := boardStatus.PortDetails[portName].NormalUtilCount

									// B4. 判断是否达到"恢复阈值" (例如连续3次正常)
									if currentNormalCount >= recoveryCountThreshold {
										if !boardStatus.PortDetails[portName].IsUtilSilenced {
											//message := fmt.Sprintf("恢复: %s\n信息：%s 端口利用率已恢复正常\n接收利用率: %.2f%%，发送利用率: %.2f%%",
											//ip, portName, rxUtil, txUtil)
											if cfg.AlertSwitches.PortUtilization {
												message := "端口利用率已降低！"
												data := EmailTemplateData{
													Subject:       "利用率恢复",
													AlertTitle:    "端口利用率恢复正常",
													IP:            ip,
													HouseLocation: board.HouseLocation,
													Port:          portName,
													Message:       message,
													Value:         fmt.Sprintf("接收: %.2f%%，发送: %.2f%%", rxUtil, txUtil),
												}
												sendAlert("success", data)
												log.Printf("设备 %s 的 %s 号槽位端口 %s 利用率已降低: 接收: %.2f%%，发送: %.2f%%, 请确认恢复已发送", ip, slot, portName, rxUtil, txUtil)
											}
										} else {
											log.Printf("设备 %s 端口 %s 利用率隐式恢复 (此前告警被静默)", ip, portName)
										}
										// B5. 彻底重置所有状态
										boardStatus.PortUtilAlerts[portName] = false
										boardStatus.PortDetails[portName].IsUtilSilenced = false
										boardStatus.PortDetails[portName].NormalUtilCount = 0

									} else {
										// B6. 还在观察期 (正常了但还没达到次数)
										log.Printf("设备 %s 端口 %s 数值已回落 (连续正常 %d/%d 次)，等待确认恢复...",
											ip, portName, currentNormalCount, recoveryCountThreshold)
									}
								} else {
									// 平时正常状态，确保计数器清零
									boardStatus.PortDetails[portName].NormalUtilCount = 0
								}

							}

						}
						// ===========================================================================================================
						// 端口错误增长告警逻辑
						// ===========================================================================================================
						// 处理错误增长告警
						if counter, ok := counterMap[portName]; ok {
							currentRxFcsError, _ := strconv.ParseUint(counter.RxFcsError, 10, 64)
							currentTxFcsError, _ := strconv.ParseUint(counter.TxFcsError, 10, 64)
							currentRxDrop, _ := strconv.ParseUint(counter.RxDrop, 10, 64)
							portDetail := boardStatus.PortDetails[portName]
							lastRxFcsError := boardStatus.PortDetails[portName].LastRxFcsError
							lastTxFcsError := boardStatus.PortDetails[portName].LastTxFcsError
							lastRxDrop := boardStatus.PortDetails[portName].LastRxDrop

							currentRxPps, _ := strconv.ParseUint(counter.RxPps, 10, 64)
							currentTxPps, _ := strconv.ParseUint(counter.TxPps, 10, 64)
							// 如果是初始状态，只记录当前值，不进行告警判断
							if !portDetail.Initialized {
								// 设置初始值并标记为已初始化
								portDetail.LastRxFcsError = currentRxFcsError
								portDetail.LastTxFcsError = currentTxFcsError
								portDetail.LastRxDrop = currentRxDrop

								// ★ 修复点 2：在这里初始化 PPS 的 "Last" 值
								portDetail.LastRxPps = currentRxPps
								portDetail.LastTxPps = currentTxPps
								portDetail.Initialized = true
								continue
							}
							// 检查接收错误增长
							// 处理接收错误
							// 接收错误处理
							// 从配置中获取FCS错包增长阈值，如果未配置则使用默认值120
							fcsThreshold := cfg.FcsPacketnumThreshold
							if fcsThreshold == 0 {
								fcsThreshold = 100 // 默认值
							}
							if currentRxFcsError < lastRxFcsError {
								// 计数器重置，仅更新值不告警
								portDetail.LastRxFcsError = currentRxFcsError
							} else {
								rxIncrement := currentRxFcsError - lastRxFcsError
								// 检查接收错误增长
								if rxIncrement > fcsThreshold {
									if !boardStatus.PortRxErrorAlerts[portName] {
										if cfg.AlertSwitches.PortRxError {
											message := "接收端口错误计数增加！"
											data := EmailTemplateData{
												Subject:       "接收错包增长",
												AlertTitle:    "端口接收错误包计数增长",
												IP:            ip,
												HouseLocation: board.HouseLocation,
												Port:          portName,
												Message:       message,
												Value:         fmt.Sprintf("当前值：%d，增量：%d，当前设置为5分钟增长100个错包告警。", currentRxFcsError, rxIncrement),
											}
											sendAlert("severe", data)
											log.Printf("设备 %s 的 %s 号槽位端口 %s 接收错包增长了 %d, 请确认告警已发送", ip, slot, portName, rxIncrement)
										}
										boardStatus.PortRxErrorAlerts[portName] = true
									}
								} else if boardStatus.PortRxErrorAlerts[portName] {
									if cfg.AlertSwitches.PortRxError {
										message := "接收端口错误计数稳定！"
										data := EmailTemplateData{
											Subject:       "接收错包稳定",
											AlertTitle:    "端口接收错误包计数稳定",
											IP:            ip,
											HouseLocation: board.HouseLocation,
											Port:          portName,
											Message:       message,
											Value:         fmt.Sprintf("当前值：%d，增量：%d", currentRxFcsError, rxIncrement),
										}
										sendAlert("success", data)
										log.Printf("设备 %s 的 %s 号槽位端口 %s 接收错包无增长, 请确认恢复已发送", ip, slot, portName)
									}
									boardStatus.PortRxErrorAlerts[portName] = false
								}
							}
							if currentTxFcsError < lastTxFcsError {
								portDetail.LastTxFcsError = currentTxFcsError
							} else {
								// 处理发送错误（独立逻辑）
								txIncrement := currentTxFcsError - lastTxFcsError

								// 检查发送错误增长
								if txIncrement > fcsThreshold {
									if !boardStatus.PortTxErrorAlerts[portName] {
										if cfg.AlertSwitches.PortTxError {
											message := "发送端口错误计数增加！"
											data := EmailTemplateData{
												Subject:       "发送错包增长",
												AlertTitle:    "端口发送错误包计数增长",
												IP:            ip,
												HouseLocation: board.HouseLocation,
												Port:          portName,
												Message:       message,
												Value:         fmt.Sprintf("当前值：%d，增量：%d，设置为5分钟增长100告警。", currentTxFcsError, txIncrement),
											}
											sendAlert("severe", data)
											log.Printf("设备 %s 的 %s 号槽位端口 %s 发送错包增长了 %d, 请确认告警已发送", ip, slot, portName, txIncrement)
										}
										boardStatus.PortTxErrorAlerts[portName] = true
									}
								} else if boardStatus.PortTxErrorAlerts[portName] {
									if cfg.AlertSwitches.PortTxError {
										message := "发送端口错误计数已稳定"
										data := EmailTemplateData{
											Subject:       "发送错包稳定",
											AlertTitle:    "端口发送错误包计数稳定",
											IP:            ip,
											HouseLocation: board.HouseLocation,
											Port:          portName,
											Message:       message,
											Value:         fmt.Sprintf("当前值：%d，增量：%d", currentTxFcsError, txIncrement),
										}
										sendAlert("success", data)
										log.Printf("设备 %s 的 %s 号槽位端口 %s 发送错包无增长, 请确认恢复已发送", ip, slot, portName)
									}
									boardStatus.PortTxErrorAlerts[portName] = false
								}

							}

							// 更新错误计数
							boardStatus.PortDetails[portName].LastRxFcsError = currentRxFcsError
							boardStatus.PortDetails[portName].LastTxFcsError = currentTxFcsError

							// 端口丢包上涨告警===========================================================================================================
							// 新增丢包监控逻辑
							// 从配置中获取丢包增长阈值，如果未配置则使用默认值200
							dropThreshold := cfg.DropPacketnumThreshold
							if dropThreshold == 0 {
								dropThreshold = 10000 // 默认值
							}
							// 接收丢包检查
							if currentRxDrop < lastRxDrop {
								lastRxDrop = currentRxDrop // 计数器重置
							} else {
								rxDropIncrement := currentRxDrop - lastRxDrop
								if rxDropIncrement > dropThreshold { // 超过丢包阈值数量
									if !boardStatus.PortRxDropAlerts[portName] {
										if cfg.AlertSwitches.PortRxDrop {
											message := "接收端口丢包计数增加！"
											data := EmailTemplateData{
												Subject:       "接收丢包增长",
												AlertTitle:    "端口接收丢包计数增长",
												IP:            ip,
												HouseLocation: board.HouseLocation,
												Port:          portName,
												Message:       message,
												Value:         fmt.Sprintf("当前值：%d，增量：%d，设置为5分钟增长120个包告警。", currentRxDrop, rxDropIncrement),
											}
											sendAlert("warning", data)
											log.Printf("设备 %s 的 %s 号槽位端口 %s 接收丢包增长了 %d, 请确认告警已发送", ip, slot, portName, rxDropIncrement)
										}
										boardStatus.PortRxDropAlerts[portName] = true
									}
								} else if boardStatus.PortRxDropAlerts[portName] {
									if cfg.AlertSwitches.PortRxDrop {
										message := "接收端口丢包计数已稳定"
										data := EmailTemplateData{
											Subject:       "接收丢包稳定",
											AlertTitle:    "端口接收丢包计数稳定",
											IP:            ip,
											HouseLocation: board.HouseLocation,
											Port:          portName,
											Message:       message,
											Value:         fmt.Sprintf("当前值：%d，增量：%d", currentRxDrop, rxDropIncrement),
										}
										sendAlert("success", data)
										log.Printf("设备 %s 的 %s 号槽位端口 %s 接收丢包无增长, 请确认恢复已发送", ip, slot, portName)
									}
									boardStatus.PortRxDropAlerts[portName] = false
								}
							}
							// 更新丢包计数
							boardStatus.PortDetails[portName].LastRxDrop = currentRxDrop

						}
						// 端口陡降到0告警===========================================================================================================
						if counter, ok := counterMap[portName]; ok {
							// 跳过DOWN状态的端口
							if portData.Link == "down" {
								continue
							}
							if boardStatus.PortDetails[portName] == nil {
								boardStatus.PortDetails[portName] = &PortDetail{}
							}
							if _, exists := boardStatus.PpsZeroAlertSent[portName]; !exists {
								boardStatus.PpsZeroAlertSent[portName] = false
							}
							// 处理PPS为0告警逻辑
							currentRxPps, _ := strconv.ParseUint(counter.RxPps, 10, 64)
							currentTxPps, _ := strconv.ParseUint(counter.TxPps, 10, 64)
							configMutex.RLock()
							ppsDropThreshold := cfg.PpsDropThreshold
							configMutex.RUnlock()
							if ppsDropThreshold == 0 {
								ppsDropThreshold = 50 // 设置一个合理的默认值，例如50 pps
							}
							portDetail := boardStatus.PortDetails[portName]
							lastRxPps := boardStatus.PortDetails[portName].LastRxPps
							lastTxPps := boardStatus.PortDetails[portName].LastTxPps

							/*// 如果是初始状态，只记录当前值，不进行告警判断
							if !portDetail.Initialized {
								// 设置初始值并标记为已初始化
								boardStatus.PortDetails[portName].LastRxPps = currentRxPps
								boardStatus.PortDetails[portName].LastTxPps = currentTxPps
								portDetail.Initialized = true
								continue
							}*/
							now := time.Now()
							// 检查是否从非零掉到零

							// ★ 修复点 4：重构PPS告警逻辑

							// Case 1: 流量非0 (正常或恢复)
							if currentRxPps > 0 || currentTxPps > 0 {
								// 检查是否是从告警状态恢复的
								if boardStatus.PpsZeroAlertSent[portName] {
									if cfg.AlertSwitches.PortPpsZero {
										message := "端口PPS速率已恢复至非0状态。"
										data := EmailTemplateData{
											Subject:       "端口PPS恢复",
											AlertTitle:    "端口PPS恢复",
											IP:            ip,
											HouseLocation: board.HouseLocation,
											Port:          portName,
											Message:       message,
											Value:         fmt.Sprintf("当前RxPps/TxPps: %d / %d, 上一轮RxPps/TxPps: %d / %d", currentRxPps, currentTxPps, lastRxPps, lastTxPps),
										}
										sendAlert("success", data)
										log.Printf("设备 %s 的端口 %s PPS恢复正常，请确认恢复已发送", ip, portName)
									}
									boardStatus.PpsZeroAlertSent[portName] = false
								}
								// 无论是否发送过告警，只要流量恢复，就清除计时器
								portDetail.PpsZeroSince = time.Time{}

								// Case 2: 流量为0 (可能触发告警)
							} else {
								// 检查这是不是一次 *新* 的掉零 (上一轮还有流量)
								if lastRxPps > ppsDropThreshold || lastTxPps > ppsDropThreshold {
									// 只有在计时器未启动时才启动它 (防止重复记录)
									if portDetail.PpsZeroSince.IsZero() {
										portDetail.PpsZeroSince = now
										log.Printf("设备 %s 的端口 %s PPS检测到为0 (上一轮 Rx/Tx: %d/%d, 阈值: %d)，开始计时...", ip, portName, lastRxPps, lastTxPps, ppsDropThreshold)
									}
								}

								// 获取配置的持续时间阈值
								configMutex.RLock()
								zeroDurationConf := cfg.PpsZeroDuration
								configMutex.RUnlock()
								if zeroDurationConf <= 0 {
									zeroDurationConf = 180 // 默认为 180秒 (3分钟)，增加此值可减少频率
								}

								// 检查是否需要发送告警
								// 条件：计时器已启动 且 持续时间已超阈值 且 尚未发送告警
								if !portDetail.PpsZeroSince.IsZero() && now.Sub(portDetail.PpsZeroSince) >= time.Duration(zeroDurationConf)*time.Second && !boardStatus.PpsZeroAlertSent[portName] {
									if cfg.AlertSwitches.PortPpsZero {
										message := "端口PPS速率降为0并持续超过统计周期！"
										data := EmailTemplateData{
											Subject:       "端口PPS为0告警",
											AlertTitle:    "端口PPS异常",
											IP:            ip,
											HouseLocation: board.HouseLocation,
											Port:          portName,
											Message:       message,
											Value:         fmt.Sprintf("接收PPS: %d，发送PPS: %d", currentRxPps, currentTxPps),
										}
										sendAlert("warning", data)
										log.Printf("设备 %s 的端口 %s PPS为0超过周期，请确认告警已发送", ip, portName)
									}
									boardStatus.PpsZeroAlertSent[portName] = true
								}
							}

							// 更新历史值
							boardStatus.PortDetails[portName].LastRxPps = currentRxPps
							boardStatus.PortDetails[portName].LastTxPps = currentTxPps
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
		// 从全局配置读取间隔时间 (支持热加载)
		configMutex.RLock()
		portInterval := cfg.MonitorPortInterval
		configMutex.RUnlock()
		if portInterval == 0 {
			portInterval = 180 // 默认值 180 秒
		}

		time.Sleep(time.Duration(portInterval) * time.Second)
		//time.Sleep(180 * time.Second)
	}
}
