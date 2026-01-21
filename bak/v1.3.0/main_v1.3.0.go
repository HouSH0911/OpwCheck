package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io/ioutil"
	"log"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/smtp"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 邮件配置
type EmailConfig struct {
	From       string   `json:"from"`
	Password   string   `json:"password"`
	SMTPHost   string   `json:"smtpHost"`
	SMTPPort   string   `json:"smtpPort"`
	Recipients []string `json:"recipients"`
}

// 板卡配置
type BoardConfig struct {
	IP      string `json:"ip"` // 修正此处
	APIPort string `json:"apiPort"`
}

// 配置文件结构
type Config struct {
	Email                    EmailConfig   `json:"email"`
	Boards                   []BoardConfig `json:"boards"`
	PortUtilizationThreshold float64       `json:"portUtilizationThreshold"` // 添加端口利用率阈值配置
}

// 板卡状态结构
type BoardStatus struct {
	BoardNo string `json:"board_no"`
	Status  string `json:"status"`
	Type    string `json:"type"`
}

// 接口状态结构
type PortStatus struct {
	Port   string `json:"port"`
	Link   string `json:"link"`
	Speed  string `json:"speed"`
	Duplex string `json:"duplex"`
}

type PortCounter struct {
	Port       string `json:"port"`
	Type       string `json:"type"`
	RxDrop     string `json:"rx_drop,omitempty"` // 新增接收丢包计数
	RxPkts     string `json:"rx_pkts,omitempty"`
	RxPps      string `json:"rx_pps,omitempty"`
	RxFcsError string `json:"rx_fcs_error,omitempty"`
	RxBytes    string `json:"rx_bytes,omitempty"`
	RxBps      string `json:"rx_bps,omitempty"`
	TxPkts     string `json:"tx_pkts,omitempty"`
	TxPps      string `json:"tx_pps,omitempty"`
	TxFcsError string `json:"tx_fcs_error,omitempty"`
	TxBytes    string `json:"tx_bytes,omitempty"`
	TxBps      string `json:"tx_bps,omitempty"`
}

// 健康检查响应结构
type HealthStatus struct {
	Target  string `json:"target"`
	Alive   bool   `json:"alive"`
	Latency string `json:"latency"`
}

// 板卡状态响应结构
type BoardStatusResponse [][]BoardStatus

// 端口状态响应结构
type PortStatusResponse [][]PortStatus

type PortCounterResponse [][]PortCounter

type HealthResponse []HealthStatus

// 端口详情结构
type PortDetail struct {
	Speed          string // 端口带宽
	LastRxFcsError uint64 // 上次接收错误计数
	LastTxFcsError uint64 // 上次发送错误计数
	LastRxDrop     uint64 // 上次接收丢包计数
	Initialized    bool   // 是否已经初始化（非初始状态）
}

// 板卡监控状态
type BoardMonitorStatus struct {
	IP                string
	BoardAlerts       map[string]bool        // 板卡号 -> 是否发送告警
	LastBoardStatus   map[string]string      // 板卡号 -> 上次状态
	PortAlerts        map[string]bool        // 端口名 -> 是否发送link告警
	PortUtilAlerts    map[string]bool        // 极速端口名 -> 是否发送利用率告警
	PortRxErrorAlerts map[string]bool        // 接收错误告警标识
	PortRxDropAlerts  map[string]bool        // 接收丢包告警标识
	PortTxErrorAlerts map[string]bool        // 发送错误告警标识
	PortDetails       map[string]*PortDetail // 端口详情
	LastBoardTime     time.Time              // 上次检查板卡状态时间
	LastPortTime      time.Time              // 上次检查端口状态时间
}

// 健康监控状态
type HealthMonitorStatus struct {
	Alerts map[string]bool // 目标IP -> 是否发送告警
}

// 全局状态
var (
	statuses          = make(map[string]*BoardMonitorStatus)
	statusesMutex     sync.Mutex
	healthStatuses    = make(map[string]*HealthMonitorStatus)
	healthStatusMutex sync.Mutex
)

// 获取项目根目录
func getProjectRoot() (string, error) {
	exePath, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Dir(filepath.Dir(exePath)), nil
}

// 加载配置文件
func loadConfig(filename string) (Config, error) {
	var config Config
	file, err := os.Open(filename)
	if err != nil {
		return config, err
	}
	defer file.Close()

	bytes, err := ioutil.ReadAll(file)
	if err != nil {
		return config, fmt.Errorf("failed to read config file: %w", err)
	}

	err = json.Unmarshal(bytes, &config)
	if err != nil {
		return config, fmt.Errorf("failed to unmarshal JSON: %w", err)
	}

	return config, nil
}

func sendEmail(emailConfig EmailConfig, subject, body string) {
	from := emailConfig.From
	to := strings.Join(emailConfig.Recipients, ",")
	smtpHost := emailConfig.SMTPHost
	smtpPort := emailConfig.SMTPPort

	// 使用mime/multipart包创建邮件体
	var bodyBuffer bytes.Buffer
	writer := multipart.NewWriter(&bodyBuffer)

	// 创建文本部分
	part, err := writer.CreatePart(textproto.MIMEHeader{
		"Content-Type":              []string{"text/plain; charset=utf-8"},
		"Content-Transfer-Encoding": []string{"quoted-printable"},
	})
	if err != nil {
		log.Printf("创建邮件部分失败: %v", err)
		return
	}

	// 使用quoted-printable编码器写入内容
	qw := quotedprintable.NewWriter(part)
	if _, err := qw.Write([]byte(body)); err != nil {
		log.Printf("写入邮件内容失败: %v", err)
		return
	}
	if err := qw.Close(); err != nil {
		log.Printf("关闭quoted-printable写入器失败: %v", err)
		return
	}

	if err := writer.Close(); err != nil {
		log.Printf("关闭multipart写入器失败: %v", err)
		return
	}

	// 邮件头
	headers := map[string]string{
		"From":         from,
		"To":           to,
		"Subject":      mime.QEncoding.Encode("UTF-8", subject),
		"MIME-Version": "1.0",
		"Content-Type": fmt.Sprintf("multipart/alternative; boundary=%s", writer.Boundary()),
	}

	var headerBuffer bytes.Buffer
	for k, v := range headers {
		fmt.Fprintf(&headerBuffer, "%s: %s\r\n", k, v)
	}
	fmt.Fprintf(&headerBuffer, "\r\n") // 空行分隔头和体

	// 合并邮件头和邮件体
	fullEmail := append(headerBuffer.Bytes(), bodyBuffer.Bytes()...)

	// 创建TLS配置
	tlsConfig := &tls.Config{
		InsecureSkipVerify: true,
	}

	// 建立TLS连接
	conn, err := tls.Dial("tcp", smtpHost+":"+smtpPort, tlsConfig)
	if err != nil {
		log.Printf("无法连接到SMTP服务器: %v", err)
		return
	}
	defer conn.Close()

	client, err := smtp.NewClient(conn, smtpHost)
	if err != nil {
		log.Printf("创建SMTP客户端失败: %v", err)
		return
	}

	// 身份验证
	auth := smtp.PlainAuth("", from, emailConfig.Password, smtpHost)
	if err := client.Auth(auth); err != nil {
		log.Printf("身份验证失败: %v", err)
		return
	}

	// 设置发件人和收件人
	if err := client.Mail(from); err != nil {
		log.Printf("设置发件人失败: %v", err)
		return
	}
	for _, recipient := range emailConfig.Recipients {
		if err := client.Rcpt(recipient); err != nil {
			log.Printf("设置收件人失败: %v", err)
			return
		}
	}

	// 发送邮件内容
	wc, err := client.Data()
	if err != nil {
		log.Printf("获取邮件数据流失败: %v", err)
		return
	}
	defer wc.Close()

	if _, err := wc.Write(fullEmail); err != nil {
		log.Printf("写入邮件数据失败: %v", err)
		return
	}

	log.Println("邮件发送成功")
}

// 带重试机制的API请求函数
func requestWithRetry(url string, retries int, delay time.Duration) (*http.Response, error) {
	client := &http.Client{
		Timeout: 60 * time.Second,
	}

	for i := 0; i < retries; i++ {
		resp, err := client.Get(url)
		if err == nil && resp.StatusCode == http.StatusOK {
			return resp, nil
		}

		if i < retries-1 {
			log.Printf("请求失败 (尝试 %d/%d)，%d 秒后重试: %v", i+1, retries, int(delay.Seconds()), err)
			time.Sleep(delay)
			// 指数退避增加延迟
			delay = time.Duration(float64(delay) * 1.5)
		}
	}
	return nil, fmt.Errorf("重试 %d 次后仍然失败", retries)
}

// 检查板卡状态
func checkBoardStatus(ip, port string) (BoardStatusResponse, error) {
	var response BoardStatusResponse
	url := fmt.Sprintf("http://%s:%s/board", ip, port)
	// 创建带超时的HTTP客户端

	resp, err := requestWithRetry(url, 3, 5*time.Second)
	if err != nil {
		return response, fmt.Errorf("无法连接到板卡: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := ioutil.ReadAll(resp.Body)
		errorMsg := string(body)
		if errorMsg == "" {
			errorMsg = "无错误详情"
		}
		log.Printf("板卡 %s API错误详情: 状态码 %d, 错误信息: %s", ip, resp.StatusCode, errorMsg)
		return response, fmt.Errorf("板卡状态API返回错误状态码: %d", resp.StatusCode)
	}

	body, err := ioutil.ReadAll(resp.Body)
	if err != nil {
		return response, fmt.Errorf("读取板卡状态响应失败: %v", err)
	}

	if err := json.Unmarshal(body, &response); err != nil {
		return response, fmt.Errorf("解析板卡状态JSON失败: %v", err)
	}

	return response, nil
}

func checkPortStatus(ip, port string) (PortStatusResponse, error) {
	var response PortStatusResponse
	url := fmt.Sprintf("http://%s:%s/interface", ip, port)

	resp, err := requestWithRetry(url, 3, 5*time.Second)

	if err != nil {
		return response, fmt.Errorf("无法连接到端口状态API: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := ioutil.ReadAll(resp.Body)
		errorMsg := string(body)
		if errorMsg == "" {
			errorMsg = "无错误详情"
		}
		log.Printf("端口状态检查设备 %s API错误详情: 状态码 %d, 错误信息: %s", ip, resp.StatusCode, errorMsg)
		return response, fmt.Errorf("端口状态API返回错误状态码: %d", resp.StatusCode)
	}

	body, err := ioutil.ReadAll(resp.Body)
	if err != nil {
		return response, fmt.Errorf("读取端口状态响应失败: %v", err)
	}

	if err := json.Unmarshal(body, &response); err != nil {
		return response, fmt.Errorf("解析端口状态JSON失败: %v", err)
	}

	return response, nil
}

// 检查健康状态
func checkHealth(ip, port string) (HealthResponse, error) {
	var response HealthResponse
	url := fmt.Sprintf("http://%s:%s/health", ip, port)

	resp, err := requestWithRetry(url, 3, 5*time.Second)
	if err != nil {
		return response, fmt.Errorf("无法连接到健康检查API: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := ioutil.ReadAll(resp.Body)
		errorMsg := string(body)
		if errorMsg == "" {
			errorMsg = "无错误详情"
		}
		log.Printf("健康检查设备 %s API错误详情: 状态码 %d, 错误信息: %s", ip, resp.StatusCode, errorMsg)
		return response, fmt.Errorf("健康检查API返回错误状态码: %d", resp.StatusCode)
	}

	body, err := ioutil.ReadAll(resp.Body)
	if err != nil {
		return response, fmt.Errorf("读取健康检查响应失败: %v", err)
	}

	if err := json.Unmarshal(body, &response); err != nil {
		return response, fmt.Errorf("解析健康检查JSON失败: %v", err)
	}

	return response, nil
}

func checkPortRatio(ip, port string) (PortCounterResponse, error) {
	var response PortCounterResponse
	url := fmt.Sprintf("http://%s:%s/counter", ip, port)

	resp, err := requestWithRetry(url, 3, 5*time.Second)

	if err != nil {
		return response, fmt.Errorf("无法连接到端口计数器API: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := ioutil.ReadAll(resp.Body)
		errorMsg := string(body)
		if errorMsg == "" {
			errorMsg = "无错误详情"
		}
		log.Printf("端口计数检查 %s API错误详情: 状态码 %d, 错误信息: %s", ip, resp.StatusCode, errorMsg)
		return response, fmt.Errorf("端口计数器API返回错误状态码: %d", resp.StatusCode)
	}

	body, err := ioutil.ReadAll(resp.Body)
	if err != nil {
		return response, fmt.Errorf("读取端口计数器响应失败: %v", err)
	}

	if err := json.Unmarshal(body, &response); err != nil {
		return response, fmt.Errorf("解析端口计数器JSON失败: %v", err)
	}

	return response, nil
}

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

								// 初始状态为abnormal且类型为unknown时需要告警
								if currentStatus == "abnormal" && currentType == "unknown" {
									if !boardStatus.BoardAlerts[boardNo] {
										message := fmt.Sprintf("告警: %s\n槽位：%s槽位 %s（类型：%s）\nPS: 请及时排查故障，影响流量输出！",
											ip, boardNo, boardData.Status, boardData.Type)
										sendEmail(config.Email, "🚨🚨🚨🚨🚨 紧急告警：板卡异常 🚨🚨🚨🚨🚨", message)
										boardStatus.BoardAlerts[boardNo] = true
										log.Println(message)
									}
								}
								continue // 跳过后续比较逻辑
							}

							// 忽略初始状态为offline且类型为空的板卡
							if lastStatus == "offline" && currentType == "" {
								continue
							}

							// 状态从normal变为其他状态时告警
							if lastStatus == "normal" && currentStatus != "normal" {
								if !boardStatus.BoardAlerts[boardNo] {
									message := fmt.Sprintf("告警: %s\n槽位：%s槽位 状态变化 (%s → %s)，请及时排查！",
										ip, boardNo, lastStatus, currentStatus)
									sendEmail(config.Email, "🚨🚨🚨🚨🚨 紧急告警：板卡状态变化 🚨🚨🚨🚨🚨", message)
									boardStatus.BoardAlerts[boardNo] = true
									log.Println(message)
								}
							} else if lastStatus != "normal" && currentStatus == "normal" {
								if boardStatus.BoardAlerts[boardNo] {
									message := fmt.Sprintf("恢复: %s 的 %s槽位 状态已恢复正常 (%s → %s)",
										ip, boardNo, lastStatus, currentStatus)
									sendEmail(config.Email, "✅✅✅ 板卡恢复通知 ✅✅✅", message)
									boardStatus.BoardAlerts[boardNo] = false
									log.Println(message)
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
								message := fmt.Sprintf("IP地址：%s \n槽位/端口号：%s 槽位端口 %s\n告警信息：接口link状态为down，请排查！", ip, slot, portName)
								// 使用更醒目的主题
								sendEmail(config.Email, "🚨🚨🚨 紧急告警：端口DOWN 🚨🚨🚨", message)
								boardStatus.PortAlerts[portName] = true
								log.Println(message)
							}
						} else if boardStatus.PortAlerts[portName] {
							message := fmt.Sprintf("IP地址: %s\n信息：%s槽位端口 %s 接口已恢复", ip, slot, portName)
							// 使用醒目的恢复主题
							sendEmail(config.Email, "✅✅✅ 分流端口恢复通知 ✅✅✅", message)
							boardStatus.PortAlerts[portName] = false
							log.Println(message)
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
									message := fmt.Sprintf("IP地址：%s \n槽位/端口号：%s \n告警信息：端口利用率超过阈值%.2f%%！接收利用率: %.2f%%，发送利用率: %.2f%%",
										ip, portName, utilThreshold, rxUtil, txUtil)
									// 使用醒目的主题
									sendEmail(config.Email, "⚠️⚠️⚠️ 利用率告警：超过阈值 ⚠️⚠️⚠️", message)
									boardStatus.PortUtilAlerts[portName] = true
									log.Println(message)
								}
							} else if boardStatus.PortUtilAlerts[portName] {
								message := fmt.Sprintf("恢复: %s\n信息：%s 端口利用率已恢复正常\n接收利用率: %.2f%%，发送利用率: %.2f%%",
									ip, portName, rxUtil, txUtil)
								// 使用醒目的恢复主题
								sendEmail(config.Email, "🟢🟢🟢 利用率恢复通知 🟢🟢🟢", message)
								boardStatus.PortUtilAlerts[portName] = false
								log.Println(message)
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
								//log.Printf("端口 %s 计数器初始化: RxFcsError=%d, TxFcsError=%d",
								//portName, currentRxFcsError, currentTxFcsError)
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
								if rxIncrement > 100 {
									if !boardStatus.PortRxErrorAlerts[portName] {
										message := fmt.Sprintf("IP地址：%s \n槽位/端口号：%s \n告警信息：接收错误增长！当前值：%d，上次值：%d",
											ip, portName, currentRxFcsError, lastRxFcsError)
										// 使用醒目的主题
										sendEmail(config.Email, "❗❗❗ 错包告警：接收错误增长 ❗❗❗", message)
										boardStatus.PortRxErrorAlerts[portName] = true
										log.Println(message)
									}
								} else if boardStatus.PortRxErrorAlerts[portName] {
									message := fmt.Sprintf("IP地址: %s\n端口：%s \n信息：接收错误未增长   当前值：%d",
										ip, portName, currentRxFcsError)
									// 使用醒目的恢复主题
									sendEmail(config.Email, "🔵🔵🔵 错包恢复通知 🔵🔵🔵", message)
									boardStatus.PortRxErrorAlerts[portName] = false
									log.Println(message)
								}
							}
							if currentTxFcsError < lastTxFcsError {
								portDetail.LastTxFcsError = currentTxFcsError
							} else {
								// 处理发送错误（独立逻辑）
								txIncrement := currentTxFcsError - lastTxFcsError

								// 检查发送错误增长
								if txIncrement > 100 {
									if !boardStatus.PortTxErrorAlerts[portName] {
										message := fmt.Sprintf("IP地址：%s \n槽位/端口号：%s \n告警信息：发送错误增长！当前值：%d，上次值：%d",
											ip, portName, currentTxFcsError, lastTxFcsError)
										sendEmail(config.Email, "❗❗❗ 错包告警：发送错误增长 ❗❗❗", message)
										boardStatus.PortTxErrorAlerts[portName] = true
										log.Println(message)
									}
								} else if boardStatus.PortTxErrorAlerts[portName] {
									message := fmt.Sprintf("IP地址: %s\n端口：%s \n信息：发送错误未增长   当前值：%d",
										ip, portName, currentTxFcsError)
									sendEmail(config.Email, "🔵🔵🔵 错包恢复通知 🔵🔵🔵", message)
									boardStatus.PortTxErrorAlerts[portName] = false
									log.Println(message)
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
								if rxDropIncrement > 120 { // 超过120个丢包
									if !boardStatus.PortRxDropAlerts[portName] {
										message := fmt.Sprintf("IP地址：%s \n槽位/端口号：%s \n告警信息：接收丢包增长！当前值：%d，上次值：%d",
											ip, portName, currentRxDrop, lastRxDrop)
										sendEmail(config.Email, "🛑🛑🛑 丢包告警：接收丢包增长 🛑🛑🛑", message)
										boardStatus.PortRxDropAlerts[portName] = true
										log.Println(message)
									}
								} else if boardStatus.PortRxDropAlerts[portName] {
									message := fmt.Sprintf("IP地址: %s\n端口：%s \n信息：接收丢包未增长 当前值：%d",
										ip, portName, currentRxDrop)
									sendEmail(config.Email, "🟢🟢 丢包恢复：接收丢包稳定 🟢🟢", message)
									boardStatus.PortRxDropAlerts[portName] = false
									log.Println(message)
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
		time.Sleep(180 * time.Second)
	}
}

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
						message := fmt.Sprintf("设备IP：%s\n信息：%s 子板失联", ip, target)
						sendEmail(config.Email, "🚨🚨🚨 子板通信告警：目标节点失联 🚨🚨🚨", message)
						healthStatus.Alerts[target] = true
						log.Println(message)
					}
				} else if healthStatus.Alerts[target] {
					message := fmt.Sprintf("设备IP：%s\n信息：%s 子板通信已恢复", ip, target)
					sendEmail(config.Email, "✅✅✅ 子板通信恢复：目标节点恢复 ✅✅✅", message)
					healthStatus.Alerts[target] = false
					log.Println(message)
				}
			}
		}

		log.Println("健康检查完成")
		time.Sleep(300 * time.Second) // 5分钟
	}
}

func main() {
	// 获取项目根目录
	projectRoot, err := getProjectRoot()
	if err != nil {
		log.Fatalf("获取项目根目录失败: %v", err)
	}

	// 加载配置文件
	configPath := filepath.Join(projectRoot, "conf", "config.json")
	config, err := loadConfig(configPath)
	if err != nil {
		log.Fatalf("加载配置文件失败: %v", err)
	}
	// 如果未配置利用率阈值，设置默认值
	if config.PortUtilizationThreshold == 0 {
		config.PortUtilizationThreshold = 80.0
		log.Printf("未配置端口利用率阈值，使用默认值: %.2f%%", config.PortUtilizationThreshold)
	} else {
		log.Printf("配置端口利用率阈值: %.2f%%", config.PortUtilizationThreshold)
	}

	// 初始化状态
	for _, board := range config.Boards {
		statuses[board.IP] = &BoardMonitorStatus{
			IP:                board.IP,
			BoardAlerts:       make(map[string]bool),
			LastBoardStatus:   make(map[string]string),
			PortAlerts:        make(map[string]bool),
			PortUtilAlerts:    make(map[string]bool),
			PortRxErrorAlerts: make(map[string]bool),
			PortRxDropAlerts:  make(map[string]bool),
			PortTxErrorAlerts: make(map[string]bool),
			PortDetails:       make(map[string]*PortDetail),
			LastBoardTime:     time.Now().Add(-10 * time.Second),
			LastPortTime:      time.Now().Add(-20 * time.Second),
		}
	}

	// 启动监控goroutines
	go monitorBoards(config)
	go monitorPorts(config)
	go monitorHealth(config)

	// 保持程序运行
	log.Println("板卡和端口监控系统已启动...")
	log.Printf("板卡状态检查频率: 每5分钟一次")
	log.Printf("端口状态检查频率: 每3分钟一次")
	log.Printf("业务板和分流板通信检查频率: 每5分钟一次")
	select {}
}
