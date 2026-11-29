package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestExtractImagePaths(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []string
	}{
		{
			name: "单个截图路径",
			text: "蓝屏代码 0x0000007B\n[截图路径: C:\\Users\\test\\Desktop\\screen1.png]\n请帮我分析",
			want: []string{"C:\\Users\\test\\Desktop\\screen1.png"},
		},
		{
			name: "多个截图路径",
			text: "[截图路径: C:\\a.png]\n[截图路径: D:\\b.jpg]",
			want: []string{"C:\\a.png", "D:\\b.jpg"},
		},
		{
			name: "无截图路径",
			text: "只有文字描述，没有截图",
			want: nil,
		},
		{
			name: "空文本",
			text: "",
			want: nil,
		},
		{
			name: "截图路径在开头",
			text: "[截图路径: E:\\img1.bmp]\n故障描述",
			want: []string{"E:\\img1.bmp"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractImagePaths(tt.text)
			if len(got) != len(tt.want) {
				t.Errorf("extractImagePaths() len = %d, want %d; got = %v", len(got), len(tt.want), got)
				return
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("extractImagePaths()[%d] = %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestCleanText(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{
			name: "清除截图路径标记",
			text: "蓝屏\n[截图路径: C:\\a.png]\n重启失败",
			want: "蓝屏\n重启失败",
		},
		{
			name: "清除系统提示",
			text: "故障描述\n[系统提示] 正在上传截图并请求 AI 专家诊断中，请稍候...\n更多描述",
			want: "故障描述\n更多描述",
		},
		{
			name: "清除诊断完成标记",
			text: "分析中\n[诊断完成] 请查看弹窗结果。\n结束",
			want: "分析中\n结束",
		},
		{
			name: "混合标记清除",
			text: "原始描述\n[截图路径: C:\\a.png]\n[系统提示] 正在请求AI...\n[诊断完成] 完成。",
			want: "原始描述",
		},
		{
			name: "纯文本无标记",
			text: "蓝屏代码 0x0000007B\nINACCESSIBLE_BOOT_DEVICE",
			want: "蓝屏代码 0x0000007B\nINACCESSIBLE_BOOT_DEVICE",
		},
		{
			name: "空文本",
			text: "",
			want: "",
		},
		{
			name: "只有标记没有其他内容",
			text: "[截图路径: X:\\x.png]\n[系统提示] 提示",
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := cleanText(tt.text)
			if got != tt.want {
				t.Errorf("cleanText() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseDocAction(t *testing.T) {
	tests := []struct {
		name       string
		docAction  string
		wantPrefix string
		wantErr    string
	}{
		{
			name:       "REG 指令",
			docAction:  "REG|iaStorV",
			wantPrefix: "REG",
			wantErr:    "",
		},
		{
			name:       "FILE 指令",
			docAction:  "FILE|netkvm.inf|INF",
			wantPrefix: "FILE",
			wantErr:    "",
		},
		{
			name:      "缺少分隔符",
			docAction: "REGiaStorV",
			wantErr:   "缺少 '|' 分隔符",
		},
		{
			name:      "FILE 缺少路径参数",
			docAction: "FILE|netkvm.inf",
			wantErr:   "缺少相对路径参数",
		},
		{
			name:      "未知前缀",
			docAction: "UNKNOWN|test",
			wantErr:   "未知工单前缀",
		},
		{
			name:      "REG 多段拒绝",
			docAction: "REG|srv|key",
			wantErr:   "REG 指令格式错误",
		},
		{
			name:       "小写 reg",
			docAction:  "reg|ServiceName",
			wantPrefix: "REG",
			wantErr:    "",
		},
		{
			name:       "小写 file",
			docAction:  "file|driver.sys|drivers",
			wantPrefix: "FILE",
			wantErr:    "",
		},
		{
			name:      "空指令",
			docAction: "",
			wantErr:   "工单动作为空",
		},
		{
			name:      "纯空白指令",
			docAction: "   \t ",
			wantErr:   "工单动作为空",
		},
		{
			name:       "REG 带空格书写",
			docAction:  "REG | iaStorV ",
			wantPrefix: "REG",
			wantErr:    "",
		},
		{
			name:       "FILE 带空格书写",
			docAction:  "FILE | netkvm.inf | INF",
			wantPrefix: "FILE",
			wantErr:    "",
		},
		{
			name:      "模型编造中文句子",
			docAction: "无特定单一服务",
			wantErr:   "缺少 '|' 分隔符",
		},
		{
			name:      "REG 缺服务名",
			docAction: "REG|",
			wantErr:   "含非法字符或为空",
		},
		{
			name:      "REG 服务名带空格",
			docAction: "REG|ia StorV",
			wantErr:   "含非法字符或为空",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prefix, err := parseDocAction(tt.docAction)
			if tt.wantErr != "" {
				if err == nil {
					t.Errorf("parseDocAction() expected error containing %q, got nil", tt.wantErr)
					return
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("parseDocAction() error = %q, want contain %q", err.Error(), tt.wantErr)
				}
			} else {
				if err != nil {
					t.Errorf("parseDocAction() unexpected error = %v", err)
					return
				}
				if prefix != tt.wantPrefix {
					t.Errorf("parseDocAction() prefix = %q, want %q", prefix, tt.wantPrefix)
				}
			}
		})
	}
}

func TestNormalizeChatURL(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "标准完整地址不变",
			in:   "https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions",
			want: "https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions",
		},
		{
			name: "只到 v1 自动补全",
			in:   "https://dashscope.aliyuncs.com/compatible-mode/v1",
			want: "https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions",
		},
		{
			name: "尾部斜杠先去掉再补",
			in:   "https://dashscope.aliyuncs.com/compatible-mode/v1/",
			want: "https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions",
		},
		{
			name: "多个尾部斜杠",
			in:   "https://host/v1///",
			want: "https://host/v1/chat/completions",
		},
		{
			name: "控制台 api/v1 也补全（地址本身仍是错的，交给服务端报错）",
			in:   "https://host/api/v1",
			want: "https://host/api/v1/chat/completions",
		},
		{
			name: "首尾空白被去掉",
			in:   "  https://host/v1  ",
			want: "https://host/v1/chat/completions",
		},
		{
			name: "空串原样返回",
			in:   "",
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NormalizeChatURL(tt.in); got != tt.want {
				t.Errorf("NormalizeChatURL(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestDescribeHTTPError(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantHas string
	}{
		{"404 提示检查 base_url", 404, `{"code":"model_not_found"}`, "base_url"},
		{"404 空 body", 404, "", "响应体为空"},
		{"401 提示密钥无效", 401, "", "密钥无效"},
		{"403 提示额度", 403, "", "额度"},
		{"429 提示频繁", 429, "", "频繁"},
		{"500 提示服务端", 500, "", "服务端"},
		{"未知状态码仍带原始 body", 418, "teapot", "teapot"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := describeHTTPError(tt.status, tt.body)
			if !strings.Contains(got, tt.wantHas) {
				t.Errorf("describeHTTPError(%d, %q) = %q, want contain %q", tt.status, tt.body, got, tt.wantHas)
			}
			if !strings.Contains(got, "API 返回非 200:") {
				t.Errorf("describeHTTPError(%d) 丢失了状态码前缀: %q", tt.status, got)
			}
		})
	}
}

func TestExplainCallError(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		wantHas string
	}{
		{"超时要讲人话且指明不是密钥", context.DeadlineExceeded, "不是密钥"},
		{"超时字面量也要认出", errors.New(`Post "https://x/y": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`), "重试"},
		{"DNS 解析失败", errors.New("dial tcp: lookup ws-x.cn-beijing.maas.aliyuncs.com: no such host"), "网络通不通"},
		{"连接被拒", errors.New("dial tcp 1.2.3.4:443: connect: connection refused"), "拒绝"},
		{"证书问题", errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority"), "证书"},
		{"网络不可达", errors.New("dial tcp: connect: network is unreachable"), "网络不通"},
		{"兜底仍保留原始信息", errors.New("some weird socket error"), "some weird socket error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := explainCallError(c.err)
			if !strings.Contains(got, c.wantHas) {
				t.Errorf("explainCallError(%v) = %q, want contain %q", c.err, got, c.wantHas)
			}
			for _, jargon := range []string{"Client.Timeout", "http.Client"} {
				if strings.Contains(c.wantHas, jargon) {
					continue
				}
			}
		})
	}
	if got := explainCallError(nil); got != "" {
		t.Errorf("explainCallError(nil) = %q, want empty", got)
	}
}

func TestCallTimeoutIsGenerous(t *testing.T) {
	// v1.13 实测：带两张截图的请求偶尔要排队一分多钟。低于 120 秒等于没放宽。
	if callTimeout < 120*time.Second {
		t.Fatalf("callTimeout = %v，太短了，会重现「等不到回话」的老问题", callTimeout)
	}
}
