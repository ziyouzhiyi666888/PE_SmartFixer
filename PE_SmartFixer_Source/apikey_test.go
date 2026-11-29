package main

// v1.12 密钥输入框的纯逻辑测试。
// 全部只碰临时目录里的假 config.json —— 绝不动真的 config.json，
// 否则跑一次测试就把用户手上的密钥冲掉了。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaskAPIKey(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "（空）"},
		{"   ", "（空）"},
		{"abc", "***"},
		{"1234567890", "**********"},
		{"sk-ws-H.YLRHDMP.WueE.MEYCIQ", "sk-ws-…YCIQ"},
	}
	for _, c := range cases {
		if got := maskAPIKey(c.in); got != c.want {
			t.Errorf("maskAPIKey(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// 打码后绝不能还包含完整密钥
	full := "sk-ws-ABCDEFGHIJKLMNOPQRSTUVWXYZ012345"
	if strings.Contains(maskAPIKey(full), full) {
		t.Fatal("打码后仍包含完整密钥")
	}
}

func TestNormalizeAPIKeyOK(t *testing.T) {
	cases := []struct{ in, want string }{
		{"sk-ws-ABCDEFGHIJKLMNOPQRSTUVWX", "sk-ws-ABCDEFGHIJKLMNOPQRSTUVWX"},
		{"  sk-ws-ABCDEFGHIJKLMNOPQRSTUVWX  ", "sk-ws-ABCDEFGHIJKLMNOPQRSTUVWX"},
		{"\"sk-ws-ABCDEFGHIJKLMNOPQRSTUVWX\"", "sk-ws-ABCDEFGHIJKLMNOPQRSTUVWX"},
		{"'sk-ws-ABCDEFGHIJKLMNOPQRSTUVWX'", "sk-ws-ABCDEFGHIJKLMNOPQRSTUVWX"},
	}
	for _, c := range cases {
		got, err := normalizeAPIKey(c.in)
		if err != nil {
			t.Errorf("normalizeAPIKey(%q) 不该失败: %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("normalizeAPIKey(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestNormalizeAPIKeyRejects(t *testing.T) {
	cases := []struct{ in, whyContains string }{
		{"", "还没填"},
		{"   ", "还没填"},
		{"sk-ws-ABCD EFGHIJKLMNOPQRSTUV", "空格"},
		{"sk-ws-ABCD\nEFGHIJKLMNOPQRSTUV", "空格"},
		{"sk-你的百炼API密钥0000000000", "占位符"},
		{"sk-ws-YOUR_KEY_HERE_123456789", "占位符"},
		{"sk-short", "太短"},
		{"sk-ws-ABCDEFGHIJKLMNOPQR中文", "中文"},
	}
	for _, c := range cases {
		_, err := normalizeAPIKey(c.in)
		if err == nil {
			t.Errorf("normalizeAPIKey(%q) 应该被拒绝", c.in)
			continue
		}
		if !strings.Contains(err.Error(), c.whyContains) {
			t.Errorf("normalizeAPIKey(%q) 的原因 = %q, 期望包含 %q", c.in, err.Error(), c.whyContains)
		}
	}
}

func TestFindJSONStringValue(t *testing.T) {
	data := []byte(`{"model":"qwen","api_key":"sk-old","nested":{"api_key":"inner"}}`)
	start, end, ok := findJSONStringValue(data, "api_key")
	if !ok {
		t.Fatal("应该能找到 api_key")
	}
	if got := string(data[start:end]); got != "sk-old" {
		t.Errorf("找到的值 = %q, want sk-old", got)
	}

	// 值不是字符串（null）时不认，交给兜底逻辑
	nullData := []byte(`{"api_key":null}`)
	if _, _, ok := findJSONStringValue(nullData, "api_key"); ok {
		t.Error("null 值不该被当字符串返回")
	}

	// 没这个键
	if _, _, ok := findJSONStringValue([]byte(`{"model":"x"}`), "api_key"); ok {
		t.Error("不存在的键不该返回 ok")
	}
}

func TestRewriteAPIKeyPreservesOtherFields(t *testing.T) {
	orig := `{
  "api_key": "sk-old-000000000000",
  "model": "qwen3.8-max",
  "ai_system_prompt": "你是维修专家，返回 {\"risk_level\":\"SAFE\"}"
}`
	out, err := rewriteAPIKey([]byte(orig), "sk-new-111111111111")
	if err != nil {
		t.Fatalf("rewriteAPIKey 失败: %v", err)
	}
	if !json.Valid(out) {
		t.Fatalf("改写后不是合法 JSON: %s", out)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if m["api_key"] != "sk-new-111111111111" {
		t.Errorf("api_key = %v", m["api_key"])
	}
	if m["model"] != "qwen3.8-max" {
		t.Errorf("model 被改坏了: %v", m["model"])
	}
	if m["ai_system_prompt"] != "你是维修专家，返回 {\"risk_level\":\"SAFE\"}" {
		t.Errorf("提示词被改坏了: %v", m["ai_system_prompt"])
	}
	// 除密钥本身外，其余字节必须原样：只允许 key 那一段变
	oldTail := orig[strings.Index(orig, "\"model\""):]
	if !strings.Contains(string(out), oldTail) {
		t.Error("密钥之后的其它字段没有原样保留")
	}
}

func TestRewriteAPIKeyEscapes(t *testing.T) {
	// 带引号和反斜杠的密钥必须被正确转义，否则写出来的 JSON 是坏的
	key := `sk-a"b\c-0123456789`
	out, err := rewriteAPIKey([]byte(`{"api_key":"old-value-here"}`), key)
	if err != nil {
		t.Fatalf("失败: %v", err)
	}
	if !json.Valid(out) {
		t.Fatalf("不是合法 JSON: %s", out)
	}
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	if m["api_key"] != key {
		t.Errorf("api_key = %q, want %q", m["api_key"], key)
	}
}

func TestRewriteAPIKeyInsertsWhenMissing(t *testing.T) {
	out, err := rewriteAPIKey([]byte("{\n  \"model\": \"qwen3.8-max\"\n}"), "sk-new-2222222222")
	if err != nil {
		t.Fatalf("失败: %v", err)
	}
	if !json.Valid(out) {
		t.Fatalf("不是合法 JSON: %s", out)
	}
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	if m["api_key"] != "sk-new-2222222222" {
		t.Errorf("没插进 api_key: %s", out)
	}
	if m["model"] != "qwen3.8-max" {
		t.Error("插入时把别的字段弄丢了")
	}
}

func TestRewriteAPIKeyRejectsBrokenJSON(t *testing.T) {
	if _, err := rewriteAPIKey([]byte(`{"api_key":`), "sk-x"); err == nil {
		t.Error("坏 JSON 应该被拒绝")
	}
	if _, err := rewriteAPIKey([]byte(`not json at all`), "sk-x"); err == nil {
		t.Error("非 JSON 应该被拒绝")
	}
}

func TestSaveAPIKeyToConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	orig := "{\n  \"api_key\": \"sk-old-value-0000\",\n  \"model\": \"m\"\n}\n"
	if err := os.WriteFile(path, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := saveAPIKeyToConfig(path, "sk-new-value-1111"); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "sk-new-value-1111") {
		t.Errorf("没写进去: %s", got)
	}
	if strings.Contains(string(got), "sk-old-value-0000") {
		t.Error("旧密钥还在文件里")
	}
	if !strings.HasSuffix(string(got), "}\n") {
		t.Error("文件结尾被改动了")
	}
	// 临时文件不能留在目录里
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("目录里残留了临时文件: %d 个", len(entries))
	}
}

func TestSaveAPIKeyToConfigEmptyKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	_ = os.WriteFile(path, []byte(`{"api_key":"x"}`), 0o600)
	if err := saveAPIKeyToConfig(path, "   "); err == nil {
		t.Error("空密钥应该被拒绝")
	}
	// 被拒绝时原文件不能被动过
	got, _ := os.ReadFile(path)
	if string(got) != `{"api_key":"x"}` {
		t.Errorf("被拒绝却改了文件: %s", got)
	}
}

func TestSaveAPIKeyToConfigMissingFile(t *testing.T) {
	if err := saveAPIKeyToConfig(filepath.Join(t.TempDir(), "nope.json"), "sk-1234567890abc"); err == nil {
		t.Error("文件不存在应该报错")
	}
}
