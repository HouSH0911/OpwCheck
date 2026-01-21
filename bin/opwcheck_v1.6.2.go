package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"mime"
	"net/http"
	"net/smtp"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"
)

// 邮件配置
type EmailConfig struct {
	From       string   `json:"from"`
	Password   string   `json:"password"`
	SMTPHost   string   `json:"smtpHost"`
	SMTPPort   string   `json:"smtpPort"`
	Recipients []string `json:"recipients"`
}

// 邮件模板数据
type EmailTemplateData struct {
	Subject    string // 邮件主题
	AlertTitle string // 告警标题
	IP         string // 设备IP
	Slot       string // 槽位
	Port       string // 端口
	Message    string // 告警信息
	Value      string // 当前值
	Threshold  string // 阈值
	Timestamp  string // 时间戳
}

// 板卡配置
type BoardConfig struct {
	IP      string `json:"ip"`      // 设备IP地址
	APIPort string `json:"apiPort"` // API端口号
}

// 配置文件结构
type Config struct {
	Email                    EmailConfig   `json:"email"`
	Boards                   []BoardConfig `json:"boards"`
	PortUtilizationThreshold float64       `json:"portUtilizationThreshold"` // 添加端口利用率阈值配置
	UtilHighThresholdCount   int           `json:"utilHighThresholdCount"`   // (v1.6.0新增) 连续几次超过利用率阈值才告警
	UtilAlertSilencePeriod   int           `json:"utilalertSilencePeriod"`   // (v1.6.1新增) 告警静默时间(分钟)，在该时间内不重复发送同类告警
	UtilRecoveryCount        int           `json:"utilRecoveryCount"`        // (新增) 连续几次正常才恢复 (难恢复)
	EmailRateLimit           int           `json:"emailRateLimit"`           // 新增邮件发送频率限制字段
	EnableEmail              bool          `json:"enableEmail"`              // 是否启用邮件发送
	FcsPacketnumThreshold    uint64        `json:"fcsPacketnumThreshold"`    // FCS错误包阈值
	DropPacketnumThreshold   uint64        `json:"dropPacketnumThreshold"`   // 丢包阈值
	PpsZeroDuration          int           `json:"ppsZeroDuration"`          // (新增) PPS为0持续多久才告警(秒)
	PpsDropThreshold         uint64        `json:"ppsDropThreshold"`         // (新增) PPS陡降告警的触发阈值
	MonitorBoardInterval     int           `json:"monitorBoardInterval"`     // (新增) 板卡检查间隔(秒)
	MonitorPortInterval      int           `json:"monitorPortInterval"`      // (新增) 端口检查间隔(秒)
	MonitorHealthInterval    int           `json:"monitorHealthInterval"`    // (新增) 健康检查间隔(秒)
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
	Speed             string // 端口带宽
	LastRxFcsError    uint64 // 上次接收错误计数
	LastTxFcsError    uint64 // 上次发送错误计数
	LastRxDrop        uint64 // 上次接收丢包计数
	Initialized       bool   // 是否已经初始化（非初始状态）
	LastRxPps         uint64
	LastTxPps         uint64
	PpsZeroSince      time.Time // 记录首次PPS为0的时间
	HighUtilCount     int       // (v1.6.0新增) 记录连续高利用率的次数
	LastUtilAlertTime time.Time // (v1.6.1新增) 上次发送利用率告警的时间，用于静默判断
	IsUtilSilenced    bool      // (v1.6.1新增) 标记当前是否处于静默告警状态（已触发但未发邮件）
	NormalUtilCount   int       // (v1.6.1新增) 连续正常利用率计数

}

// 板卡监控状态
type BoardMonitorStatus struct {
	IP                string
	BoardAlerts       map[string]bool        // 板卡号 -> 是否发送告警
	LastBoardStatus   map[string]string      // 板卡号 -> 上次状态
	PortAlerts        map[string]bool        // 端口名 -> 是否发送link告警
	PortUtilAlerts    map[string]bool        // 接收端口名 -> 是否发送利用率告警
	PortRxErrorAlerts map[string]bool        // 接收错误告警标识
	PortRxDropAlerts  map[string]bool        // 接收丢包告警标识
	PortTxErrorAlerts map[string]bool        // 发送错误告警标识
	PpsZeroAlertSent  map[string]bool        // 是否已发过PPS告警
	PortDetails       map[string]*PortDetail // 端口详情
	LastBoardTime     time.Time              // 上次检查板卡状态时间
	LastPortTime      time.Time              // 上次检查端口状态时间
}

// 健康监控状态
type HealthMonitorStatus struct {
	Alerts map[string]bool // 目标IP -> 是否发送告警
}

// 邮件队列结构
type EmailQueue struct {
	queue chan emailTask
	wg    sync.WaitGroup
}

type emailTask struct {
	emailConfig EmailConfig
	alertLevel  string
	data        EmailTemplateData
}

// 全局状态
var (
	statuses          = make(map[string]*BoardMonitorStatus)
	statusesMutex     sync.Mutex
	healthStatuses    = make(map[string]*HealthMonitorStatus)
	healthStatusMutex sync.Mutex
	templates         *template.Template
	funcMap           = template.FuncMap{
		"nl2br": func(s string) template.HTML {
			return template.HTML(strings.ReplaceAll(template.HTMLEscapeString(s), "\n", "<br>"))
		},
	}
	httpClient     *http.Client
	smtpClientPool chan *smtp.Client // SMTP连接池
	//smtpMutex      sync.Mutex        // SMTP连接池锁
	emailQueue  *EmailQueue
	config      Config
	configMutex sync.RWMutex
	configPath  string
	errorLogger *log.Logger
)

func main() {
	initErrorLogger()

	// 获取项目根目录
	projectRoot, err := getProjectRoot()
	if err != nil {
		log.Fatalf("获取项目根目录失败: %v", err)
	}

	// 加载配置文件
	configPath = filepath.Join(projectRoot, "conf", "config.json")
	if err := reloadConfig(); err != nil {

		log.Fatalf("Failed to load initial configuration: %v", err)
	}

	go startConfigWatcher()
	// 初始化模板
	if err := initTemplates(); err != nil {
		errorLogger.Printf("渲染邮件模板失败: %v", err)
	}
	// 如果未配置利用率阈值，设置默认值
	if config.PortUtilizationThreshold == 0 {
		config.PortUtilizationThreshold = 80.0
		log.Printf("未配置端口利用率阈值，使用默认值: %.2f%%", config.PortUtilizationThreshold)
	} else {
		log.Printf("配置端口利用率阈值: %.2f%%", config.PortUtilizationThreshold)
	}

	initSMTPPool(config.Email, 5)            // 连接池大小5
	initEmailQueue(3, config.EmailRateLimit) // 3个邮件发送协程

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
			PpsZeroAlertSent:  make(map[string]bool),
			PortDetails:       make(map[string]*PortDetail),
			LastBoardTime:     time.Now().Add(-10 * time.Second),
			LastPortTime:      time.Now().Add(-20 * time.Second),
		}
	}

	// 启动监控goroutines
	go monitorBoards()
	time.Sleep(3 * time.Second) // 确保板卡监控先启动，避免初始时端口监控过早运行
	go monitorPorts()
	time.Sleep(3 * time.Second)
	go monitorHealth()

	// 保持程序运行
	log.Println("板卡和端口监控系统已启动...")
	log.Printf("板卡状态检查频率: 每 %d 秒一次", config.MonitorBoardInterval)
	log.Printf("端口状态检查频率: 每 %d 秒一次", config.MonitorPortInterval)
	log.Printf("业务板和分流板通信检查频率: 每 %d 秒一次", config.MonitorHealthInterval)
	select {}
}

func init() {
	// 创建自定义Transport实现连接池
	transport := &http.Transport{
		MaxIdleConns:        200,                                   // 最大空闲连接
		MaxIdleConnsPerHost: 30,                                    // 每主机最大空闲连接
		IdleConnTimeout:     90 * time.Second,                      // 空闲连接超时
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: true}, // 跳过证书验证
	}

	httpClient = &http.Client{
		Transport: transport,
		Timeout:   45 * time.Second, // 全局请求超时
	}
}

// 获取项目根目录
func getProjectRoot() (string, error) {
	exePath, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Dir(filepath.Dir(exePath)), nil
}

// 初始化连接池 (在main函数中调用)
func initSMTPPool(emailConfig EmailConfig, poolSize int) {
	smtpClientPool = make(chan *smtp.Client, poolSize)

	for i := 0; i < poolSize; i++ {
		conn, err := createSMTPConnection(emailConfig)
		if err == nil {
			smtpClientPool <- conn
		}
	}
}

// 创建持久化连接
func createSMTPConnection(emailConfig EmailConfig) (*smtp.Client, error) {
	tlsConfig := &tls.Config{InsecureSkipVerify: true}
	conn, err := tls.Dial("tcp", emailConfig.SMTPHost+":"+emailConfig.SMTPPort, tlsConfig)
	if err != nil {
		errorLogger.Printf("SMTP 连接失败: %v", err)
		return nil, err
	}

	client, err := smtp.NewClient(conn, emailConfig.SMTPHost)
	if err != nil {
		errorLogger.Printf("SMTP Client 创建失败: %v", err)
		return nil, err
	}

	auth := smtp.PlainAuth("", emailConfig.From, emailConfig.Password, emailConfig.SMTPHost)
	if err := client.Auth(auth); err != nil {
		return nil, err
	}

	return client, nil
}

// 从连接池获取客户端
func getSMTPClient() (*smtp.Client, error) {
	select {
	case client := <-smtpClientPool:
		return client, nil
	default:
		return nil, fmt.Errorf("连接池耗尽")
	}
}

// 归还连接到连接池
func returnSMTPClient(client *smtp.Client) {
	smtpClientPool <- client
}

// 初始化邮件队列 (在main函数中调用)
func initEmailQueue(workers int, rateLimit int) {
	emailQueue = &EmailQueue{
		queue: make(chan emailTask, 1000), // 缓冲队列
	}

	// 限速器：产生令牌
	tokenBucket := make(chan struct{}, 1)
	go func() {
		ticker := time.NewTicker(time.Duration(rateLimit) * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			select {
			case tokenBucket <- struct{}{}: // 每隔 rateLimit 秒发一个令牌
			default:
			}
		}
	}()

	// 启动多个 worker
	for i := 0; i < workers; i++ {
		emailQueue.wg.Add(1)
		go func(id int) {
			defer emailQueue.wg.Done()
			for task := range emailQueue.queue {
				<-tokenBucket // ⏳ 等待令牌（保证全局限速）
				sendEmailInternal(task.emailConfig, task.alertLevel, task.data)
			}
		}(i)
	}
}

// 添加邮件任务到队列
func (q *EmailQueue) AddTask(emailConfig EmailConfig, alertLevel string, data EmailTemplateData) {
	q.queue <- emailTask{emailConfig, alertLevel, data}
}

// 关闭队列 (在main退出时调用)
func (q *EmailQueue) Close() {
	close(q.queue)
	q.wg.Wait()
}

// 外部调用接口 (替换原sendEmail)
func sendEmail(emailConfig EmailConfig, alertLevel string, data EmailTemplateData) {
	if !config.EnableEmail {
		log.Printf("邮件发送被禁用，告警内容仅记录日志: %s", data.Subject)
		return
	}
	// 添加任务到队列
	if emailQueue != nil {
		emailQueue.AddTask(emailConfig, alertLevel, data)
	} else {
		// 降级处理：直接发送（不推荐）
		sendEmailInternal(emailConfig, alertLevel, data)
	}
}

func sendEmailInternal(emailConfig EmailConfig, alertType string, data EmailTemplateData) {
	// 设置默认值
	if data.Timestamp == "" {
		data.Timestamp = time.Now().Format("2006-01-02 15:04:05")
	}

	// 根据告警类型选择模板
	templateName := ""
	switch alertType {
	case "severe":
		templateName = "severe_alert.html"
		data.Subject = "🚨 严重告警: " + data.Subject
	case "warning":
		templateName = "warning_alert.html"
		data.Subject = "⚠️ 警告: " + data.Subject
	case "success":
		templateName = "success_alert.html"
		data.Subject = "✅ 恢复: " + data.Subject
	default:
		log.Printf("未知告警类型: %s", alertType)
		return
	}

	// 渲染HTML
	var body bytes.Buffer
	if err := templates.ExecuteTemplate(&body, templateName, data); err != nil {
		log.Printf("渲染邮件模板失败: %v", err)
		return
	}

	// 发送邮件（保留原有发送逻辑，但修改内容为HTML）
	from := emailConfig.From
	to := strings.Join(emailConfig.Recipients, ",")

	// 创建邮件体
	headers := map[string]string{
		"From":         from,
		"To":           to,
		"Subject":      mime.QEncoding.Encode("UTF-8", data.Subject),
		"MIME-Version": "1.0",
		"Content-Type": "text/html; charset=UTF-8",
	}

	var msg bytes.Buffer
	for k, v := range headers {
		msg.WriteString(fmt.Sprintf("%s: %s\r\n", k, v))
	}
	msg.WriteString("\r\n")
	msg.Write(body.Bytes())

	// 获取SMTP客户端（优先池子）
	client, err := getSMTPClient()
	if err != nil {
		// 池子空了 → 新建一个
		client, err = createSMTPConnection(emailConfig)
		if err != nil {
			log.Printf("创建SMTP连接失败: %v", err)
			return
		}
		defer client.Close()
	} else {
		// 检查连接是否健康
		if err := client.Noop(); err != nil {
			log.Printf("SMTP连接失效，重建中: %v", err)
			client.Close()
			client, err = createSMTPConnection(emailConfig)
			if err != nil {
				log.Printf("重建SMTP连接失败: %v", err)
				return
			}
			defer client.Close()
		} else {
			// 连接是健康的 → 用完还回池子
			defer returnSMTPClient(client)
		}
	}

	// 设置发件人
	if err := client.Mail(emailConfig.From); err != nil {
		log.Printf("设置发件人失败: %v，尝试重建连接", err)
		client.Close()
		client, err = createSMTPConnection(emailConfig)
		if err != nil {
			log.Printf("重建SMTP连接失败: %v", err)
			return
		}
		defer client.Close()

		if err := client.Mail(emailConfig.From); err != nil {
			log.Printf("重建连接后仍设置发件人失败: %v", err)
			return
		}
	}

	// 设置收件人
	for _, recipient := range emailConfig.Recipients {
		if err := client.Rcpt(recipient); err != nil {
			log.Printf("设置收件人失败: %v", err)
			continue
		}
	}

	// 写入数据
	wc, err := client.Data()
	if err != nil {
		log.Printf("获取邮件数据流失败: %v", err)
		return
	}
	defer wc.Close()

	if _, err := wc.Write(msg.Bytes()); err != nil {
		log.Printf("写入邮件数据失败: %v", err)
		return
	}

	log.Printf("邮件发送成功: %s", data.Subject)
}

// 带重试机制的API请求函数
func requestWithRetry(url string, ip, port string, retries int, delay time.Duration) (*http.Response, error) {

	for i := 0; i < retries; i++ {
		resp, err := httpClient.Get(url)
		if err == nil && resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		if err != nil {
			errorLogger.Printf("请求失败 (设备 %s:%s, 尝试 %d/%d): %v", ip, port, i+1, retries, err)
		} else {
			errorLogger.Printf("请求失败 (设备 %s:%s, 尝试 %d/%d): 状态码 %d", ip, port, i+1, retries, resp.StatusCode)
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

	resp, err := requestWithRetry(url, ip, port, 3, 30*time.Second)
	if err != nil {
		errorLogger.Printf("设备 %s:%s 板卡状态请求失败: %v", ip, port, err)
		return response, fmt.Errorf("无法连接到板卡: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		errorMsg := string(body)
		if errorMsg == "" {
			errorMsg = "无错误详情"
		}
		log.Printf("板卡 %s API错误详情: 状态码 %d, 错误信息: %s", ip, resp.StatusCode, errorMsg)
		return response, fmt.Errorf("板卡状态API返回错误状态码: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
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

	resp, err := requestWithRetry(url, ip, port, 3, 30*time.Second)

	if err != nil {
		errorLogger.Printf("设备 %s:%s 端口状态请求失败: %v", ip, port, err)
		return response, fmt.Errorf("无法连接到端口状态API: %v", err)
	}
	defer resp.Body.Close()

	// 增加响应大小检查
	if resp.ContentLength > 10*1024*1024 { // 如果响应大于10MB
		log.Printf("警告: 设备 %s 的端口状态响应过大: %d bytes", ip, resp.ContentLength)
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		errorMsg := string(body)
		if errorMsg == "" {
			errorMsg = "无错误详情"
		}
		log.Printf("端口状态检查设备 %s API错误详情: 状态码 %d, 错误信息: %s", ip, resp.StatusCode, errorMsg)
		return response, fmt.Errorf("端口状态API返回错误状态码: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return response, fmt.Errorf("读取端口状态响应失败: %v", err)
	}

	if err := json.Unmarshal(body, &response); err != nil {
		return response, fmt.Errorf("解析端口状态JSON失败: %v", err)
	}

	// 记录获取到的端口数量
	portCount := 0
	for _, portArray := range response {
		portCount += len(portArray)
	}
	log.Printf("设备 %s 成功获取到 %d 个端口", ip, portCount)

	return response, nil
}

// 检查健康状态
func checkHealth(ip, port string) (HealthResponse, error) {
	var response HealthResponse
	url := fmt.Sprintf("http://%s:%s/health", ip, port)

	resp, err := requestWithRetry(url, ip, port, 5, 40*time.Second)
	if err != nil {
		errorLogger.Printf("设备 %s:%s 健康检查请求失败: %v", ip, port, err)
		return response, fmt.Errorf("无法连接到健康检查API: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		errorMsg := string(body)
		if errorMsg == "" {
			errorMsg = "无错误详情"
		}
		log.Printf("健康检查设备 %s API错误详情: 状态码 %d, 错误信息: %s", ip, resp.StatusCode, errorMsg)
		return response, fmt.Errorf("健康检查API返回错误状态码: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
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

	resp, err := requestWithRetry(url, ip, port, 3, 30*time.Second)

	if err != nil {
		errorLogger.Printf("设备 %s:%s 端口计数器请求失败: %v", ip, port, err)
		return response, fmt.Errorf("无法连接到端口计数器API: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		errorMsg := string(body)
		if errorMsg == "" {
			errorMsg = "无错误详情"
		}
		log.Printf("端口计数检查 %s API错误详情: 状态码 %d, 错误信息: %s", ip, resp.StatusCode, errorMsg)
		return response, fmt.Errorf("端口计数器API返回错误状态码: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return response, fmt.Errorf("读取端口计数器响应失败: %v", err)
	}

	if err := json.Unmarshal(body, &response); err != nil {
		return response, fmt.Errorf("解析端口计数器JSON失败: %v", err)
	}

	return response, nil
}

func initTemplates() error {
	// 获取项目根目录
	projectRoot, err := getProjectRoot()
	if err != nil {
		return err
	}

	// 构建模板路径
	templatePath := filepath.Join(projectRoot, "templates", "*.html")

	// 解析模板
	// var err error
	templates, err = template.New("").Funcs(funcMap).ParseGlob(templatePath)
	if err != nil {
		return fmt.Errorf("解析模板失败: %v", err)
	}

	return nil
}

func initErrorLogger() {
	projectRoot, err := getProjectRoot()
	if err != nil {
		log.Fatalf("获取项目根目录失败: %v", err)
	}
	logDir := filepath.Join(projectRoot, "log")
	if _, err := os.Stat(logDir); os.IsNotExist(err) {
		os.MkdirAll(logDir, 0755)
	}

	errorLog := &lumberjack.Logger{
		Filename:   filepath.Join(logDir, "hw_error.log"),
		MaxSize:    200,  // 单个文件最大200MB
		MaxBackups: 7,    // 保留最近7个日志文件
		MaxAge:     30,   // 保留30天
		Compress:   true, // 压缩历史日志
	}

	// 单独的 errorLogger
	errorLogger = log.New(errorLog, "ERROR: ", log.Ldate|log.Ltime|log.Lshortfile)
}
