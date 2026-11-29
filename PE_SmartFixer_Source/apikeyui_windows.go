package main

// v1.12 密钥输入窗 —— 用户不用再去翻 config.json 手改 api_key。
//
// 窗口骨架照抄 registryui_windows.go / acpui_windows.go 那套已验证的写法：
// RegisterClass + CreateWindowEx + 自跑 GetMessage 循环实现模态。
// 两个原则：
//  1. 输入框默认是密码样式，旁边给一个「显示明文」的勾选，方便核对复制对不对；
//  2. 保存按钮是默认按钮，失败（空、占位符、太短）不关窗，把原因说清楚让用户改。

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

const (
	// 密钥窗控件 ID（避开主窗口 100~108、合并弹窗 2001、审批窗 3001、注册表窗 4001）
	IDK_TIP    = 5001
	IDK_EDIT   = 5002
	IDK_SHOW   = 5003
	IDK_SAVE   = 5010
	IDK_CANCEL = 5099
)

// ===== 本文件专用、别处没定义的控件样式常量（数值来自 winuser.h） =====
const (
	esPassword     = 0x0020 // ES_PASSWORD：内容按 ● 显示
	esAutoHScroll  = 0x0080 // ES_AUTOHSCROLL：长串横向滚动，不折行
	emSetPassword  = 0x00CC // EM_SETPASSWORDCHAR
	bmGetCheck     = 0x00F0 // BM_GETCHECK
	wmGetTextMsg   = 0x000D // WM_GETTEXT
	bulletPassword = 0x25CF // ● 恢复密码显示时用的替代字符
)

type apiKeyDialogState struct {
	Hwnd  uintptr
	Edit  uintptr
	Show  uintptr
	Key   string
	Done  bool
	Saved bool
}

var (
	apiKeyDialogMu      sync.Mutex
	apiKeyDialogHandles *apiKeyDialogState
)

// ShowAPIKeyDialog 弹出密钥输入框，阻塞到用户点保存或取消。
// 返回 (新密钥, 是否保存)。
func ShowAPIKeyDialog(current string) (string, bool) {
	apiKeyDialogMu.Lock()
	defer apiKeyDialogMu.Unlock()

	hs := &apiKeyDialogState{Key: strings.TrimSpace(current)}
	apiKeyDialogHandles = hs
	defer func() { apiKeyDialogHandles = nil }()

	className := syscall.StringToUTF16Ptr("PESmartFixerAPIKey")
	wc := struct {
		Style         uint32
		LpfnWndProc   uintptr
		CbClsExtra    int32
		CbWndExtra    int32
		HInstance     uintptr
		HIcon         uintptr
		HCursor       uintptr
		HbrBackground uintptr
		LpszMenuName  *uint16
		LpszClassName *uint16
	}{
		LpfnWndProc:   syscall.NewCallback(apiKeyDialogProc),
		HbrBackground: 0x00000005, // COLOR_WINDOW+1
		LpszClassName: className,
	}
	hInst, _, _ := procGetModule.Call(0)
	wc.HInstance = hInst
	procRegisterClass.Call(uintptr(unsafe.Pointer(&wc)))

	// 高度按内容逐项算：标题 15 + 说明 76 + 输入框 30 + 勾选 24 + 按钮 38 + 留白
	const winW = 660
	const winH = 280
	hwnd, _, _ := procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("填写 API 密钥 - PE_SmartFixer"))),
		WS_POPUP|WS_CAPTION|WS_SYSMENU|WS_VISIBLE,
		250, 160, winW, winH,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return "", false
	}
	hs.Hwnd = hwnd
	createAPIKeyControls(hs)

	procShowWindow.Call(hwnd, SW_SHOW)
	procUpdateWindow.Call(hwnd)

	var msg struct {
		Hwnd    uintptr
		Message uint32
		WParam  uintptr
		LParam  uintptr
		Time    uint32
		Pt      struct{ X, Y int32 }
	}
	for !hs.Done {
		ret, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if ret == 0 || ret == ^uintptr(0) {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
		runtime.KeepAlive(msg)
	}
	return strings.TrimSpace(hs.Key), hs.Saved
}

// createAPIKeyControls 摆放说明、输入框、显示明文勾选与两个按钮。
func createAPIKeyControls(hs *apiKeyDialogState) {
	h := hs.Hwnd

	tip := "把阿里云百炼控制台里的 API-KEY 粘贴到下面，点「保存」就行。\n" +
		"· 保存后立刻生效，不用重启软件；密钥只存在本机，不会上传到别处。\n" +
		"· 会同时写进 config.json 和深度修复用的凭据文件。"
	createLabel(h, IDK_TIP, tip, 20, 15, 620, 76)

	edit, _, _ := procCreateWindowEx.Call(
		0x00000200, // WS_EX_CLIENTEDGE
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("EDIT"))),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(hs.Key))),
		WS_CHILD|WS_VISIBLE|WS_BORDER|esPassword|esAutoHScroll|0x00010000, // WS_TABSTOP
		20, 100, 620, 30,
		h, uintptr(IDK_EDIT), 0, 0,
	)
	hs.Edit = edit
	if edit != 0 {
		setControlFont(edit, mergedUiFont())
	}

	show, _, _ := procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("BUTTON"))),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("显示明文（核对一下有没有复制错）"))),
		WS_CHILD|WS_VISIBLE|BS_AUTOCHECKBOX|0x00010000,
		20, 140, 620, 24,
		h, uintptr(IDK_SHOW), 0, 0,
	)
	hs.Show = show
	if show != 0 {
		setControlFont(show, mergedUiFont())
	}

	// 保存放左边且是默认按钮：粘完直接回车就能存
	createLabelBtn(h, IDK_SAVE, "保存", 20, 180, 300, 38,
		uintptr(BS_PUSHBUTTON|BS_DEFPUSHBUTTON|WS_TABSTOP))
	createLabelBtn(h, IDK_CANCEL, "取消", 340, 180, 300, 38,
		uintptr(BS_PUSHBUTTON|WS_TABSTOP))
}

// apiKeyDialogProc 密钥窗的窗口过程。
func apiKeyDialogProc(hWnd uintptr, msg uint32, wParam uintptr, lParam uintptr) uintptr {
	hs := apiKeyDialogHandles
	if hs == nil {
		ret, _, _ := procDefWindowProc.Call(hWnd, uintptr(msg), wParam, lParam)
		return ret
	}

	switch msg {
	case WM_COMMAND:
		switch int(wParam & 0xFFFF) {
		case IDK_SHOW:
			toggleAPIKeyPlainText(hs)
		case IDK_SAVE:
			raw := dlgGetText(hs.Edit)
			key, err := normalizeAPIKey(raw)
			if err != nil {
				// 不关窗：输入框里的内容还在，用户改一下再存
				MessageBox("这个密钥还不能用", fmt.Sprintf("%v。\n\n请重新复制一次完整的密钥再试。", err), 0x30)
				return 0
			}
			hs.Key = key
			hs.Saved = true
			hs.Done = true
			procDestroyWindow.Call(hWnd)
		case IDK_CANCEL:
			hs.Saved = false
			hs.Done = true
			procDestroyWindow.Call(hWnd)
		}
		return 0

	case WM_CTLCOLOREDIT, WM_CTLCOLORSTATIC:
		brush, _, _ := procGetStockObject.Call(0) // WHITE_BRUSH
		return brush

	case WM_CLOSE:
		hs.Saved = false
		hs.Done = true
		procDestroyWindow.Call(hWnd)
		return 0

	case WM_DESTROY:
		hs.Done = true
		return 0
	}
	ret, _, _ := procDefWindowProc.Call(hWnd, uintptr(msg), wParam, lParam)
	return ret
}

// toggleAPIKeyPlainText 在 ● 与明文之间切换输入框显示。
func toggleAPIKeyPlainText(hs *apiKeyDialogState) {
	if hs.Edit == 0 {
		return
	}
	checked, _, _ := procSendMessage.Call(hs.Show, bmGetCheck, 0, 0)
	var ch uintptr
	if checked == 1 {
		ch = 0 // 0 = 不遮，显示明文
	} else {
		ch = bulletPassword
	}
	procSendMessage.Call(hs.Edit, emSetPassword, ch, 0)
	procInvalidateRect.Call(hs.Edit, 0, 1)
}

// dlgGetText 读控件里的文字。
// 用 WM_GETTEXT 而不是 GetWindowTextW：后者对"不是自己线程创建"的窗口直接返回空，
// 这里虽然是同线程，但统一走消息更省心（v22 在跨进程读 EDIT 时踩过这个坑）。
func dlgGetText(h uintptr) string {
	if h == 0 {
		return ""
	}
	buf := make([]uint16, 4096)
	procSendMessage.Call(h, wmGetTextMsg, uintptr(len(buf)),
		uintptr(unsafe.Pointer(&buf[0])))
	return syscall.UTF16ToString(buf)
}

// openAPIKeyDialog 是主界面「🔑 密钥」按钮的全部动作：
// 弹窗 → 校验 → 写 config.json → 更新内存里的配置 → 同步 reasonix 的 .env。
func openAPIKeyDialog() {
	key, ok := ShowAPIKeyDialog(appConfig.APIKey)
	if !ok {
		return
	}
	if err := saveAPIKeyToConfig(resolveAgainstExeDir(configFilePath), key); err != nil {
		MessageBox("保存失败", fmt.Sprintf("%v\n\n密钥没有改动，仍是原来那个。", err), 0x10)
		return
	}
	// 内存里那份也要跟着改，否则要关掉重开才生效
	appConfig.APIKey = key

	note := ""
	if cfg, has := reasonixEnvConfig(); has {
		if err := ensureReasonixEnvFile(cfg); err != nil {
			note = "\n\n⚠️ 深度修复的凭据文件没写成：" + err.Error()
		} else {
			note = "\n\n✅ 深度修复的凭据文件已同步。"
		}
	} else {
		note = "\n\n（当前是精简包，没有配深度修复，只改了诊断用的密钥。）"
	}

	rec := "(还没填 base_url，无法自检)"
	if strings.TrimSpace(appConfig.BaseURL) != "" {
		rec = "（点「开始诊断」或「深度修复」时会自动重测）"
	}
	MessageBox("已保存",
		fmt.Sprintf("密钥已保存：%s%s\n\n%s", maskAPIKey(key), note, rec), 0x40)
}
