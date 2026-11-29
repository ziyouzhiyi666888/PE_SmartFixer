package main

// v1.12 界面里直接填 API Key。
//
// 为什么只动一个地方：密钥的唯一来源是 config.json 的 api_key。程序读它之后
// 分发给三处（视觉模型的 Bearer 头、reasonix 的 QIANWEN_API_KEY 环境变量、
// $REASONIX_HOME/.env），所以只要把 config.json 改对，下游全部自动跟上，
// 诊断与修复的业务逻辑一行都不用动。
//
// 本文件只放可单测的纯逻辑（打码、校验、改文件），窗口在 apikeyui_windows.go。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// configFilePath 与 main() 里 os.ReadFile 用的是同一个相对路径。
	// 必须保证"读的时候是哪个文件，写的时候也就是哪个文件"。
	configFilePath = "config.json"

	// apiKeyMinLen 是能接受的最短长度。百炼的 key 都在 30 位以上，
	// 设 16 只为拦住"看到输入框就随便敲几个字"，不做前缀白名单——
	// 别人家的 key 未必是 sk- 开头，写死前缀会误伤。
	apiKeyMinLen = 16
)

// maskAPIKey 把密钥打成 sk-ws-…Mbri 这样，用于界面提示、日志、报错。
// 任何要展示或落盘的地方都必须先过这一层，绝不整串输出。
func maskAPIKey(k string) string {
	k = strings.TrimSpace(k)
	if k == "" {
		return "（空）"
	}
	r := []rune(k)
	if len(r) <= 10 {
		return strings.Repeat("*", len(r))
	}
	return string(r[:6]) + "…" + string(r[len(r)-4:])
}

// normalizeAPIKey 清洗并校验用户粘进来的密钥。
//
// 常见手误都在这儿拦下来，返回的 error 是给用户看的大白话：
// 空、混了空格或换行、还留着示例占位符、太短、混了中文。
func normalizeAPIKey(raw string) (string, error) {
	k := strings.TrimSpace(raw)
	// 从网页或聊天窗口复制时常常带一对引号，一并剥掉
	k = strings.Trim(k, "\"'")
	k = strings.TrimSpace(k)

	if k == "" {
		return "", fmt.Errorf("还没填内容")
	}
	if strings.ContainsAny(k, " \t\r\n") {
		return "", fmt.Errorf("中间混进了空格或换行，请重新复制完整的一串")
	}
	if isPlaceholderAPIKey(k) {
		return "", fmt.Errorf("这还是示例里的占位符，不是真的密钥")
	}
	for _, r := range k {
		if r > 0x7E {
			return "", fmt.Errorf("里面夹了中文或全角字符，密钥只由英文、数字和符号组成")
		}
	}
	if len(k) < apiKeyMinLen {
		return "", fmt.Errorf("太短了（现在只有 %d 位，正常的密钥都在 30 位以上）", len(k))
	}
	return k, nil
}

// findJSONStringValue 在原始 JSON 文本里定位某个键的字符串值（不含引号）。
//
// 不用「解析成 map 再重新序列化」是为了保住 config.json 里其它内容一个字节都不动：
// ai_system_prompt 那一大段提示词里有中文和引号，任何整体重排都可能把它改坏，
// 而用户看不出差异，只会觉得"诊断结果变怪了"。
func findJSONStringValue(data []byte, key string) (start, end int, ok bool) {
	i := 0
	n := len(data)
	for i < n {
		switch data[i] {
		case '"':
			// 读一个完整字符串（处理转义）
			s := i + 1
			j := s
			for j < n {
				if data[j] == '\\' {
					j += 2
					continue
				}
				if data[j] == '"' {
					break
				}
				j++
			}
			if j >= n {
				return 0, 0, false
			}
			literal := string(data[s:j])
			i = j + 1
			if literal != key {
				continue
			}
			// 跳到冒号
			for i < n && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
				i++
			}
			if i >= n || data[i] != ':' {
				return 0, 0, false
			}
			i++
			for i < n && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
				i++
			}
			if i >= n || data[i] != '"' {
				return 0, 0, false // 不是字符串值（null/数字），交给调用方走兜底
			}
			vs := i + 1
			j = vs
			for j < n {
				if data[j] == '\\' {
					j += 2
					continue
				}
				if data[j] == '"' {
					return vs, j, true
				}
				j++
			}
			return 0, 0, false
		default:
			i++
		}
	}
	return 0, 0, false
}

// rewriteAPIKey 把 JSON 文本里的 api_key 换成 key，其它字节原样保留。
// 没有 api_key 字段时在根对象最前面插一个，保证文件仍是合法 JSON。
func rewriteAPIKey(data []byte, key string) ([]byte, error) {
	if !json.Valid(data) {
		return nil, fmt.Errorf("config.json 现在就不是合法 JSON，先修好它再保存")
	}
	enc, err := json.Marshal(key) // 负责转义引号与反斜杠
	if err != nil {
		return nil, err
	}
	// findJSONStringValue 返回的区间不含两端引号，所以这里也要去掉 json 包加的那对引号，
	// 否则会写成 "api_key": ""sk-xxx"" —— 一个合法的旧文件被改成非法 JSON。
	body := enc[1 : len(enc)-1]
	if start, end, ok := findJSONStringValue(data, "api_key"); ok {
		out := make([]byte, 0, len(data)+len(body))
		out = append(out, data[:start]...)
		out = append(out, body...)
		out = append(out, data[end:]...)
		return out, nil
	}

	// 兜底：没有这个字段就往根对象里插。
	open := -1
	for i, b := range data {
		if b == '{' {
			open = i
			break
		}
	}
	if open < 0 {
		return nil, fmt.Errorf("config.json 不是一个正常的对象，先修好它再保存")
	}
	out := make([]byte, 0, len(data)+len(enc)+24)
	out = append(out, data[:open+1]...)
	out = append(out, []byte("\n  \"api_key\": ")...)
	out = append(out, enc...)
	out = append(out, ',')
	out = append(out, data[open+1:]...)
	return out, nil
}

// saveAPIKeyToConfig 改写 config.json 里的 api_key。
//
// 先写同目录临时文件再改名覆盖：PE 里断电、或者杀毒软件锁文件都可能发生在
// 写一半的时候，直接覆盖会留下一个半截的 config.json，下次启动直接打不开。
func saveAPIKeyToConfig(path, key string) error {
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("密钥是空的，没有保存")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("读不到 %s：%v", path, err)
	}
	out, err := rewriteAPIKey(data, key)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "config-*.tmp")
	if err != nil {
		return fmt.Errorf("在 %s 里建临时文件失败（目录可能只读）：%v", dir, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // 成功改名后这行是空操作
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		return fmt.Errorf("写临时文件失败：%v", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭临时文件失败：%v", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("覆盖 %s 失败（文件可能被占用）：%v", path, err)
	}
	return nil
}

// resolveAgainstExeDir 把相对路径按 exe 所在目录拼成绝对路径。
// 已经是绝对路径、或者拿不到 exe 路径就原样返回（不猜、不静默兜底到当前目录）。
func resolveAgainstExeDir(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	exe, err := os.Executable()
	if err != nil {
		return p
	}
	dir := filepath.Dir(exe)
	if dir == "" || dir == "." {
		return p
	}
	return filepath.Join(dir, p)
}

// reasonixEnvConfig 取 config.json 里 reasonix 那一段，用来同步 .env。
// 没配 reasonix（精简包）时返回 false，调用方跳过即可，不算错误。
func reasonixEnvConfig() (acpLaunchConfig, bool) {
	rc := appConfig.Reasonix
	if rc == nil {
		return acpLaunchConfig{}, false
	}
	conf := strings.TrimSpace(rc.Config)
	if conf == "" {
		return acpLaunchConfig{}, false
	}
	// 相对路径按 exe 所在目录解析：PE 里从快捷方式启动时工作目录并不固定，
	// 直接拿 "reasonix/config.toml" 去取目录会落到别处（v1.2 修过的坑）。
	return acpLaunchConfig{
		Exe:        resolveAgainstExeDir(rc.Exe),
		ConfigPath: resolveAgainstExeDir(conf),
		Model:      rc.Model,
	}, true
}
