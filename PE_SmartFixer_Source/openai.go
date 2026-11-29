package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// ---------- OpenAI 标准格式结构体 ----------

type ChatRequest struct {
	Model    string        `json:"model"`
	Messages []ChatMessage `json:"messages"`
}

type ChatMessage struct {
	Role    string      `json:"role"`
	Content interface{} `json:"content"` // string or []ContentPart
}

type ContentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

type ImageURL struct {
	URL string `json:"url"`
}

type ChatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// buildSystemPrompt 组装系统提示词：内存级动态追加"历史禁区"负向强约束
// （纯函数，便于测试；绝不改写本地静态 config.json）
func buildSystemPrompt(base string, failedAction string) string {
	if failedAction == "" {
		return base
	}
	return base + fmt.Sprintf(
		"\n【历史重症监护记录】：该系统在连续多轮诊断中，执行了 [%s] 复合修复工单（包含之前所有失败路径）全部失败，重启后依旧引导故障！"+
			"这证明上述所有老路径全部错误！这次诊断时，你必须严格避开上述服务或该文件的所有相关重复操作，"+
			"在概率分布层面横向全量封印失败路径。请你推翻之前的全部假设，深度审视蓝屏截图，"+
			"彻底更换思维维度，给出全新的备用工单动作！", failedAction)
}

// probeRequest 是启动自检用的极简请求体，只要 1 个 token。
type probeRequest struct {
	Model     string        `json:"model"`
	Messages  []ChatMessage `json:"messages"`
	MaxTokens int           `json:"max_tokens"`
}

// DefaultModel 是 config.json 里 model 字段为空时使用的默认模型。
// v1.2 起统一用 qwen3.8-max：实测读同一张中文蓝屏图，max 能出完整诊断，
// 而 flash 在纯 Python 直连测试里出现 180 秒超时。旧的 qwen-vl-plus 已被阿里云下线。
const DefaultModel = "qwen3.8-max"

// callTimeout 是"开始诊断"发一次带图请求的等待上限（v1.13 起 60 秒放宽到 180 秒）。
//
// 实测：阿里云百炼 maas 端点平时 3 秒就回，但偶尔会排队一分多钟，尤其是带两张截图的时候。
// 60 秒一刀切会把这种正常的慢请求掐死，用户看到的只是一句英文 "context deadline exceeded"，
// 误以为是密钥坏了。宁可多等一会儿，也不要给用户一句看不懂的报错。
const callTimeout = 180 * time.Second

// ProbeModel 发一次最小请求，确认 base_url / api_key / model 三者能配合工作（v1.2 P0-3）。
// 只花几个 token，但能在启动时就发现配置错误，而不是等用户截好图、点了"开始诊断"才报 404。
// 超时给 15 秒，避免 PE 里网络慢时卡住整个启动流程。
func ProbeModel() error {
	if appConfig.APIKey == "" {
		return fmt.Errorf("缺少 api_key（点右下角「🔑 密钥」填一下）")
	}
	if appConfig.BaseURL == "" {
		return fmt.Errorf("缺少 base_url")
	}
	model := appConfig.Model
	if model == "" {
		model = DefaultModel
	}
	reqBody := probeRequest{
		Model:     model,
		Messages:  []ChatMessage{{Role: "user", Content: "hi"}},
		MaxTokens: 1,
	}
	jsonData, err := json.Marshal(reqBody)
	if err != nil {
		return fmt.Errorf("序列化请求失败: %w", err)
	}
	url := NormalizeChatURL(appConfig.BaseURL)
	httpReq, err := http.NewRequest("POST", url, bytes.NewReader(jsonData))
	if err != nil {
		return fmt.Errorf("创建请求失败: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+appConfig.APIKey)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("网络不通：%w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", describeHTTPError(resp.StatusCode, string(body)))
	}
	return nil
}

// 兼容三种常见写法（v1.2 P0-1）：
//
//	https://host/compatible-mode/v1                       → 自动补 /chat/completions
//	https://host/compatible-mode/v1/                      → 去掉尾斜杠后再补
//	https://host/compatible-mode/v1/chat/completions      → 原样使用
//
// 之所以必须补全：本程序不依赖任何官方 SDK，直接用 net/http 原样 POST，
// 而阿里云控制台同时给出 API Host / OpenAI 兼容地址 / DashScope 三个地址，
// 用户极易复制成前两种，结果就是 404 且响应体为空，很难自查。
func NormalizeChatURL(base string) string {
	const suffix = "/chat/completions"
	u := strings.TrimSpace(base)
	if u == "" {
		return u
	}
	for strings.HasSuffix(u, "/") {
		u = strings.TrimSuffix(u, "/")
	}
	if strings.HasSuffix(strings.ToLower(u), suffix) {
		return u
	}
	return u + suffix
}

// describeHTTPError 把网关返回的错误码翻译成用户能看懂的一句话。
// 404/401/403 这几种最常遇到，且原始响应体常常是空的，只报数字等于没说。
// explainCallError 把调用过程中的网络错误翻成用户看得懂的一句话（v1.13）。
// 以前这里直接把 Go 的原始错误拼上去，用户只看到一长串英文，以为是密钥的问题。
func explainCallError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "context deadline exceeded") {
		return fmt.Sprintf("等了 %d 秒还没回话，多半是网太慢或者网络断了。不是密钥的问题：请检查网络后点「开始诊断」重试一次。",
			int(callTimeout/time.Second))
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "no such host"), strings.Contains(low, "server misbehaving"):
		return "找不到服务器：地址解析不了，先看看网络通不通（能打开网页吗），再点「开始诊断」重试。"
	case strings.Contains(low, "connection refused"):
		return "服务器拒绝了连接：地址可能写错了，或者被防火墙/代理挡了。"
	case strings.Contains(low, "certificate"), strings.Contains(low, "tls"):
		return "证书校验没过：可能是中间有代理或系统时间不对（时间对不上会一直失败）。"
	case strings.Contains(low, "timeout"), strings.Contains(low, "i/o timeout"):
		return fmt.Sprintf("网络超时（等了 %d 秒），请检查网络后点「开始诊断」重试。", int(callTimeout/time.Second))
	case strings.Contains(low, "network is unreachable"), strings.Contains(low, "no route"):
		return "网络不通：这台机器没连上网，或者网卡还没配好（PE 里常见）。"
	}
	return "网络请求失败：" + err.Error()
}

func describeHTTPError(status int, body string) string {
	var hint string
	switch status {
	case http.StatusNotFound:
		hint = "接口地址不存在（404）。请检查 config.json 的 base_url，正确写法形如 " +
			"https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions ；" +
			"若地址无误，则多半是 model 名字写错，请一并在控制台核对模型名。"
	case http.StatusUnauthorized:
		hint = "密钥无效（401）。请在阿里云百炼控制台重新创建 API-KEY，然后点主界面右下角「🔑 密钥」重新填一次。"
	case http.StatusForbidden:
		hint = "无权限或额度不足（403）。请在控制台确认该 API-KEY 有访问该模型的权限、免费额度未用尽或已开通付费。"
	case http.StatusTooManyRequests:
		hint = "请求过于频繁（429），请稍后再试。"
	default:
		if status >= 500 {
			hint = "服务端异常，通常是网关或模型服务临时故障，稍后重试。"
		}
	}
	if body == "" {
		body = "（响应体为空）"
	}
	if hint != "" {
		return fmt.Sprintf("API 返回非 200: %d\n%s\nbody: %s", status, hint, body)
	}
	return fmt.Sprintf("API 返回非 200: %d\nbody: %s", status, body)
}

func CallQwenVLAPI(userText string, imagePaths []string) (string, error) {
	if appConfig.APIKey == "" {
		return "", fmt.Errorf("配置不完整：缺少 api_key")
	}
	if appConfig.BaseURL == "" {
		return "", fmt.Errorf("配置不完整：缺少 base_url")
	}
	model := appConfig.Model
	if model == "" {
		model = DefaultModel
	}

	systemPrompt := appConfig.AISystemPrompt
	if systemPrompt == "" {
		systemPrompt = "你是一名Windows系统维修专家。根据故障描述和截图返回严格JSON，格式：{\"risk_level\":\"SAFE|WARNING|CRITICAL\",\"user_desc\":\"大白话原因\",\"doc_action\":\"具体动作\"}，doc_action格式：REG|服务名 或 FILE|文件名|相对路径，多指令用;分隔。只返回JSON。"
	}

	// 【内存级多路复合负向强约束】不改 config.json，运行时动态追加历史禁区
	systemPrompt = buildSystemPrompt(systemPrompt, globalFailedAction)

	// v1.17：把系统盘崩溃转储里读到的现场一并带上。只读，读不到就写一句原因，
	// 绝不因为这一步中断诊断——开始诊断历来是「图 + 字」就能回答的轻链路。
	if hint := crashHintForDiagnose(targetDrive, time.Now()); hint != "" {
		systemPrompt = systemPrompt + "\n\n" + hint
	}

	var content []ContentPart
	if userText != "" {
		content = append(content, ContentPart{Type: "text", Text: userText})
	}
	for _, path := range imagePaths {
		if path == "" {
			continue
		}
		imgData, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("读取图片失败 %s: %w", path, err)
		}
		base64Str := base64.StdEncoding.EncodeToString(imgData)
		mimeType := "image/jpeg"
		lower := strings.ToLower(path)
		if strings.HasSuffix(lower, ".png") {
			mimeType = "image/png"
		} else if strings.HasSuffix(lower, ".bmp") {
			mimeType = "image/bmp"
		}
		content = append(content, ContentPart{
			Type: "image_url",
			ImageURL: &ImageURL{
				URL: fmt.Sprintf("data:%s;base64,%s", mimeType, base64Str),
			},
		})
	}
	if len(content) == 0 {
		return "", fmt.Errorf("没有提供任何文本或图片")
	}

	messages := []ChatMessage{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: content},
	}

	reqBody := ChatRequest{
		Model:    model,
		Messages: messages,
	}
	jsonData, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("序列化请求失败: %w", err)
	}

	url := NormalizeChatURL(appConfig.BaseURL)
	httpReq, err := http.NewRequest("POST", url, bytes.NewReader(jsonData))
	if err != nil {
		return "", fmt.Errorf("创建请求失败: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+appConfig.APIKey)

	client := &http.Client{Timeout: callTimeout}
	resp, err := client.Do(httpReq)
	if err != nil {
		return "", errors.New(explainCallError(err))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("读取响应失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s", describeHTTPError(resp.StatusCode, string(body)))
	}

	var chatResp ChatResponse
	if err := json.Unmarshal(body, &chatResp); err != nil {
		return "", fmt.Errorf("解析响应 JSON 失败: %w\nbody: %s", err, string(body))
	}
	if chatResp.Error != nil {
		return "", fmt.Errorf("API 错误: %s", chatResp.Error.Message)
	}
	if len(chatResp.Choices) == 0 {
		return "", fmt.Errorf("API 响应中没有 choices")
	}

	reply := chatResp.Choices[0].Message.Content
	reply = strings.TrimSpace(reply)
	if strings.HasPrefix(reply, "```json") {
		reply = strings.TrimPrefix(reply, "```json")
		reply = strings.TrimSuffix(reply, "```")
		reply = strings.TrimSpace(reply)
	}
	if strings.HasPrefix(reply, "```") {
		reply = strings.TrimPrefix(reply, "```")
		reply = strings.TrimSuffix(reply, "```")
		reply = strings.TrimSpace(reply)
	}
	return reply, nil
}
