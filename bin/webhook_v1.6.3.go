package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
)

// 发送企业微信告警
func sendWechatWorkAlert(wechatConfig WechatWorkConfig, alertLevel string, data EmailTemplateData) {
	if !wechatConfig.Enabled {
		return
	}

	var targetUrl string
	if wechatConfig.ProxyEnabled && wechatConfig.ProxyUrl != "" {
		key := extractKeyFromWebhookUrl(wechatConfig.WebhookUrl)
		targetUrl = fmt.Sprintf("%s/webhook?key=%s", wechatConfig.ProxyUrl, key)
	} else {
		targetUrl = wechatConfig.WebhookUrl
	}

	message := buildWechatMessage(alertLevel, data)
	sendWechatWorkRequest(targetUrl, message)
}

// 从webhook URL提取key
func extractKeyFromWebhookUrl(webhookUrl string) string {
	parts := strings.Split(webhookUrl, "key=")
	if len(parts) > 1 {
		return parts[1]
	}
	return ""
}

// 构建企业微信消息
func buildWechatMessage(alertLevel string, data EmailTemplateData) WechatWorkMessage {
	var message WechatWorkMessage
	message.MsgType = "markdown"

	var title, emoji, color string
	switch alertLevel {
	case "severe":
		title = "严重告警"
		emoji = "🚨"
		color = "#ff4d4d"
	case "warning":
		title = "一般告警"
		emoji = "⚠️"
		color = "#ffcc00"
	case "success":
		title = "恢复通知"
		emoji = "✅"
		color = "#4CAF50"
	default:
		title = "通知"
		emoji = "ℹ️"
		color = "#1890ff"
	}

	var markdown string
	markdown = fmt.Sprintf("# %s %s\n", emoji, data.Subject)
	markdown += fmt.Sprintf("> **告警时间**: %s  \n", data.Timestamp)
	markdown += fmt.Sprintf("> **设备IP**: %s  \n", data.IP)
	if data.HouseLocation != "" {
		markdown += fmt.Sprintf("> **机房位置**: %s  \n", data.HouseLocation)
	}
	if data.Slot != "" {
		markdown += fmt.Sprintf("> **槽位**: %s  \n", data.Slot)
	}
	if data.Port != "" {
		markdown += fmt.Sprintf("> **端口**: %s  \n", data.Port)
	}
	markdown += fmt.Sprintf("> **告警级别**: <font color=\"%s\">%s</font>\n\n", color, title)
	markdown += "--------------------------------------------------------------------------\n\n"
	markdown += fmt.Sprintf("**告警详情**: %s\n\n", data.Message)

	if data.Value != "" {
		markdown += fmt.Sprintf("**📈 监控指标** \n当前值: `%s`", data.Value)
		if data.Threshold != "" {
			markdown += fmt.Sprintf("  | 阈值: `%s`\n\n", data.Threshold)
		} else {
			markdown += "\n\n"
		}
	}

	markdown += "\n--------------------------------------------------------------------------\n*来自: 恒为分流监控告警系统*"

	message.Markdown.Content = markdown
	return message
}

// 发送企业微信请求
func sendWechatWorkRequest(webhookUrl string, message WechatWorkMessage) {
	jsonData, err := json.Marshal(message)
	if err != nil {
		log.Printf("序列化企业微信消息失败: %v", err)
		return
	}

	resp, err := http.Post(webhookUrl, "application/json", bytes.NewBuffer(jsonData))
	if err != nil {
		log.Printf("发送企业微信消息失败: %v", err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		log.Printf("企业微信接口返回错误: %d, 响应: %s", resp.StatusCode, string(body))
		return
	}

	log.Printf("企业微信消息发送成功")
}
