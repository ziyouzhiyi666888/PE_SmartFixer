package main

// v1.11 改注册表的确认窗 —— 把申请单摆给用户，让他自己决定改不改。
//
// 窗口骨架照抄 acpui_windows.go 的审批窗（同一套已验证的写法）：
// RegisterClass + CreateWindowEx + 自跑 GetMessage 循环实现模态。
// 唯一的原则：默认按钮是「不改」，回车不会误改。

import (
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

const (
	// 注册表确认窗的控件 ID（避开主窗口 100~105、合并弹窗 2001~2009、审批窗 3001~3099）
	IDR_BODY   = 4001
	IDR_APPLY  = 4010
	IDR_CANCEL = 4099
)

// regDialogState 是一次确认窗的全部状态。
// 与审批窗同理：窗口过程是 C 可调用的函数指针，拿不到闭包，只能走包级变量。
type regDialogState struct {
	Hwnd  uintptr
	Body  string
	BodyH int32
	Apply bool // 用户点了「执行」
	Done  bool
}

var (
	regDialogMu      sync.Mutex
	regDialogHandles *regDialogState
)

// ShowRegApplyDialog 弹出注册表确认框，阻塞直到用户点按钮。
// 返回 true = 用户同意执行；false = 取消（一个键都不改）。
func ShowRegApplyDialog(body string) bool {
	regDialogMu.Lock()
	defer regDialogMu.Unlock()

	hs := &regDialogState{Body: body}
	regDialogHandles = hs
	defer func() { regDialogHandles = nil }()

	className := syscall.StringToUTF16Ptr("PESmartFixerRegApply")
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
		LpfnWndProc:   syscall.NewCallback(regDialogProc),
		HbrBackground: 0x00000005, // COLOR_WINDOW+1
		LpszClassName: className,
	}
	hInst, _, _ := procGetModule.Call(0)
	wc.HInstance = hInst
	procRegisterClass.Call(uintptr(unsafe.Pointer(&wc)))

	// 两个按钮，高度按「正文 + 两行按钮 + 留白」逐项算，不用魔数
	const (
		padTop    = 15
		padMid    = 15
		padBottom = 15
		btnH      = 38
		btnGap    = 12
	)
	bodyH := int32(260)
	winH := int32(padTop) + bodyH + int32(padMid) + 2*(btnH+btnGap) - btnGap + int32(padBottom)
	hs.BodyH = bodyH

	hwnd, _, _ := procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("AI 想改注册表 - PE_SmartFixer"))),
		WS_POPUP|WS_CAPTION|WS_SYSMENU|WS_VISIBLE,
		240, 140, 660, uintptr(winH),
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		// 窗口建不出来就按「不改」处理：宁可修不了，也不能不问就改
		return false
	}
	hs.Hwnd = hwnd
	createRegDialogControls(hs)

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
	return hs.Apply
}

// createRegDialogControls 摆放正文与两个按钮。
func createRegDialogControls(hs *regDialogState) {
	h := hs.Hwnd
	bodyH := hs.BodyH
	if bodyH < 120 {
		bodyH = 120
	}

	// 正文：只读多行 EDIT。必须挂 WS_HSCROLL，
	// 否则按控件宽度软换行，申请单里的分行在界面上会塌成一坨（v29 踩过）。
	body, _, _ := procCreateWindowEx.Call(
		0x00000200, // WS_EX_CLIENTEDGE
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("EDIT"))),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(hs.Body))),
		WS_CHILD|WS_VISIBLE|WS_BORDER|WS_VSCROLL|WS_HSCROLL|ES_MULTILINE|ES_AUTOVSCROLL|ES_READONLY,
		20, 15, 605, uintptr(bodyH),
		h, uintptr(IDR_BODY), 0, 0,
	)
	if hFont := smallFont(9); hFont != 0 && body != 0 {
		setControlFont(body, hFont)
	}

	y := int32(15) + bodyH + 15
	// 「不改」是默认按钮且放第一位：条件反射敲回车不会真去改注册表
	cancel := createLabelBtn(h, IDR_CANCEL, "不改（保持原样）", 20, y, 605, 38,
		uintptr(BS_PUSHBUTTON|WS_TABSTOP|BS_DEFPUSHBUTTON))
	y += 50
	apply := createLabelBtn(h, IDR_APPLY, "执行修改（已存备份，可退回）", 20, y, 605, 38,
		uintptr(BS_PUSHBUTTON|WS_TABSTOP))

	// 文字量比预留矮就收缩正文并整体上移，别让窗口下半截空着（v29 踩过）
	if apply != 0 {
		need := measureEditHeight(body, 605)
		if need > 0 && need < 260 {
			procSetWindowPosProc.Call(body, 0, 20, 15, 605, uintptr(need),
				uintptr(SWP_NOZORDER|SWP_NOACTIVATE))
			ny := 15 + need + 15
			if cancel != 0 {
				procSetWindowPosProc.Call(cancel, 0, 20, uintptr(ny), 605, 38,
					uintptr(SWP_NOZORDER|SWP_NOACTIVATE))
			}
			ny += 50
			procSetWindowPosProc.Call(apply, 0, 20, uintptr(ny), 605, 38,
				uintptr(SWP_NOZORDER|SWP_NOACTIVATE))
		}
		if apply != 0 {
			var rc RECT
			procGetWindowRectProc.Call(apply, uintptr(unsafe.Pointer(&rc)))
			var wr RECT
			procGetWindowRectProc.Call(h, uintptr(unsafe.Pointer(&wr)))
			want := int32(rc.Bottom-wr.Top) + 15
			if want != int32(wr.Bottom-wr.Top) {
				// 只改高度时宽度必须显式给 660：传 0 会把窗口压成 0 宽，弹窗就消失了（v38 踩过）
				procSetWindowPosProc.Call(h, 0, 0, 0, 660, uintptr(want),
					uintptr(SWP_NOMOVE|SWP_NOZORDER|SWP_NOACTIVATE))
			}
		}
	}
}

// regDialogProc 确认窗窗口过程。
func regDialogProc(hWnd uintptr, msg uint32, wParam uintptr, lParam uintptr) uintptr {
	hs := regDialogHandles
	if hs == nil {
		ret, _, _ := procDefWindowProc.Call(hWnd, uintptr(msg), wParam, lParam)
		return ret
	}

	switch msg {
	case WM_COMMAND:
		switch int(wParam & 0xFFFF) {
		case IDR_APPLY:
			hs.Apply = true
			hs.Done = true
			procDestroyWindow.Call(hWnd)
		case IDR_CANCEL:
			hs.Apply = false
			hs.Done = true
			procDestroyWindow.Call(hWnd)
		}
		return 0

	case WM_CTLCOLOREDIT, WM_CTLCOLORSTATIC:
		brush, _, _ := procGetStockObject.Call(0) // WHITE_BRUSH
		return brush

	case WM_CLOSE:
		// 点右上角 × 等同「不改」
		hs.Apply = false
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
