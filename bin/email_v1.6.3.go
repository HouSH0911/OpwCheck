package main

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"log"
	"mime"
	"net/smtp"
	"strings"
	"time"
)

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
