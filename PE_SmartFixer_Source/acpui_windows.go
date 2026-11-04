package main

// ACP 审批弹窗（v1.2 第 6 步）—— 把 reasonix 的 session/request_permission
// 从「控制台 y/n」变成 Win32 弹窗。
//
// 窗口骨架直接复用 dialog_windows.go 里合并弹窗那套已验证的写法：
// RegisterClass + CreateWindowEx + 自跑 GetMessage 循环实现模态。
// 不新增任何 Win32 入口，也不引入第三方依赖。

import (
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

const (
	// 审批弹窗控件 ID（与主窗口 100~105、合并弹窗 2001~2009 都不冲突）
	IDP_BODY       = 3001
	IDP_OPT_BASE   = 3010 // 选项按钮：3010 + i
	IDP_BTN_CANCEL = 3099

	// 按钮样式补充
	WS_TABSTOP  = 0x00010000
	WS_GROUP    = 0x00020000
	WS_DISABLED = 0x08000000

	// 主程序里没定义的控件样式与消息，这里补齐（值取自 winuser.h）
	ES_READONLY      = 0x00000800
	BS_DEFPUSHBUTTON = 0x00000001
	WM_CLOSE         = 0x0010
)

// permissionDialogState 是一次审批弹窗的全部状态。
//
// 与合并弹窗同样用包级变量而不是闭包：窗口过程必须是 C 可调用的函数指针，
// NewCallback 拿不到闭包环境。
type permissionDialogState struct {
	Hwnd   uintptr
	Params acpPermissionParams
	Opts   []acpPermissionOption // 已按「安全→危险」排好序
	BodyH  int32                 // 正文区高度，ShowPermissionDialog 算好给布局用
	Result acpPermissionOutcome
	Done   bool
}

var (
	permissionMu      sync.Mutex
	permissionHandles *permissionDialogState
)

// ShowPermissionDialog 弹出审批窗，阻塞直到用户点某个按钮。
// 返回 OptionID 为空 = 用户取消 / 关闭窗口（回给 agent 是 outcome=cancelled）。
//
// 注意：调用方是 ACP 读循环 goroutine。这个函数阻塞期间读循环不走，
// 这是刻意的模态语义 —— 用户没做决定之前，agent 不会再推进任何一步。
func ShowPermissionDialog(p acpPermissionParams) acpPermissionOutcome {
	permissionMu.Lock()
	defer permissionMu.Unlock()

	hs := &permissionDialogState{
		Params: p,
		Opts:   sortPermissionOptions(p.Options),
	}
	permissionHandles = hs
	defer func() { permissionHandles = nil }()

	className := syscall.StringToUTF16Ptr("PESmartFixerACPPerm")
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
		LpfnWndProc:   syscall.NewCallback(permissionDialogProc),
		HbrBackground: 0x00000005, // COLOR_WINDOW+1
		LpszClassName: className,
	}
	hInst, _, _ := procGetModule.Call(0)
	wc.HInstance = hInst
	procRegisterClass.Call(uintptr(unsafe.Pointer(&wc)))

	// 高度按「正文 + 全部按钮 + 取消键」逐项相加，绝不用魔数拍脑袋。
	//
	// 布局常量必须和 createPermissionDialogControls 完全一致，否则按钮会被
	// 窗口下沿裁掉（v26 实测：第 4 个按钮只剩一条上沿）。
	const (
		padTop    = 15 // 正文上边距
		padMid    = 15 // 正文与按钮之间
		padBottom = 15 // 最底下留白
		btnH      = 38 // 每个按钮高度
		btnGap    = 12 // 按钮间距（步进 50 = 38 + 12）
		bodyMin   = 160
	)
	btnCount := len(hs.Opts)
	// 正文区高度：窗口够高就用 300，否则压缩，但不少于 bodyMin
	bodyH := int32(300)
	winH := int32(padTop) + bodyH + int32(padMid) +
		int32(btnCount)*(btnH+btnGap) + // 选项按钮
		btnH + int32(padBottom) // 取消按钮
	if winH > 720 {
		// 选项特别多时压缩正文，而不是把按钮顶出窗口
		winH = 720
		bodyH = winH - int32(padTop) - int32(padMid) -
			int32(btnCount)*(btnH+btnGap) - btnH - int32(padBottom)
		if bodyH < bodyMin {
			bodyH = bodyMin
			winH = int32(padTop) + bodyH + int32(padMid) +
				int32(btnCount)*(btnH+btnGap) + btnH + int32(padBottom)
		}
	}
	hs.BodyH = bodyH

	title := syscall.StringToUTF16Ptr(acpPermissionTitle(hs.Opts))
	hwnd, _, _ := procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(title)),
		WS_POPUP|WS_CAPTION|WS_SYSMENU|WS_VISIBLE,
		240, 140, 660, uintptr(winH),
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		// 窗口都建不出来（PE 里极端的 GDI 失效），保守拒绝
		return acpPermissionOutcome{}
	}
	hs.Hwnd = hwnd
	createPermissionDialogControls(hs, winH)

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
	return hs.Result
}

// createPermissionDialogControls 摆放正文与选项按钮。
func createPermissionDialogControls(hs *permissionDialogState, winH int32) {
	h := hs.Hwnd

	// ① 正文：只读多行 EDIT（带边框与滚动条，参数长的时候能滚）
	// 高度由 ShowPermissionDialog 预先算好放进 hs.BodyH，这里不再二次推导，
	// 避免两处算式漂移（v26 的按钮被裁就是两套算法对不上）。
	bodyH := hs.BodyH
	if bodyH < 120 {
		bodyH = 120
	}
	body, _, _ := procCreateWindowEx.Call(
		0x00000200, // WS_EX_CLIENTEDGE
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("EDIT"))),
		uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr(acpPermissionBody(hs.Params)))),
		// 必须挂 WS_HSCROLL：多行 EDIT 没有横向滚动条时会按控件宽度**软换行**，
		// 源文本里的分行与空行在界面上全部塌成一坨（v29 实测：WM_GETTEXT 读回 11 行，
		// 截图里只剩 4 行）。挂上横向滚动条后 EDIT 才按硬换行排版。
		WS_CHILD|WS_VISIBLE|WS_BORDER|WS_VSCROLL|WS_HSCROLL|ES_MULTILINE|ES_AUTOVSCROLL|ES_READONLY,
		20, 15, 605, uintptr(bodyH),
		h, uintptr(IDP_BODY), 0, 0,
	)
	_ = body

	// 正文换成 9px 小字：这里要塞一整条命令行，默认字体下每行放不下几个字（v27 实测）
	if hFont := smallFont(9); hFont != 0 && body != 0 {
		setControlFont(body, hFont)
	}
	// ② 选项按钮：按「安全→危险」自上而下排列，步进 50 = 38 高 + 12 间距
	y := int32(15) + bodyH + 15
	var first uintptr
	for i, o := range hs.Opts {
		label := acpOptionLabel(o.Kind)
		if label == "" {
			label = o.Name
		}
		if label == "" {
			label = o.OptionID
		}
		style := uintptr(BS_PUSHBUTTON | WS_TABSTOP)
		if i == 0 {
			// 第一个按钮默认焦点：它一定是「拒绝」（见 sortPermissionOptions）
			style |= BS_DEFPUSHBUTTON
		}
		b := createLabelBtn(h, uintptr(IDP_OPT_BASE+i), label, 20, y, 605, 38, style)
		if i == 0 {
			first = b
		}
		y += 50
	}

	// ③ 取消按钮：紧贴最后一个选项按钮下方，同样是 38 高
	cancel := createLabelBtn(h, IDP_BTN_CANCEL, "取消（不执行）", 20, y, 605, 38,
		uintptr(BS_PUSHBUTTON|WS_TABSTOP))

	// ④ 正文实际只有十几行，固定 300px 高会空出一大片（v29 实测）。
	// 按真实文字量一次高度，把选项按钮整体上移，再把窗口收到按钮下沿。
	if first != 0 {
		need := measureEditHeight(body, 605)
		if need > 0 && need < 300 {
			procSetWindowPosProc.Call(body, 0, 20, 15, 605, uintptr(need),
				uintptr(SWP_NOZORDER|SWP_NOACTIVATE))
			// 正文收缩后，选项按钮与取消键整体上移，紧跟正文下方
			ny := 15 + need + 15
			for i := 0; i < len(hs.Opts); i++ {
				btn, _, _ := procGetDlgItem.Call(h, uintptr(IDP_OPT_BASE+i))
				if btn == 0 {
					continue
				}
				procSetWindowPosProc.Call(btn, 0, 20, uintptr(ny), 605, 38,
					uintptr(SWP_NOZORDER|SWP_NOACTIVATE))
				ny += 50
			}
			if cancel != 0 {
				procSetWindowPosProc.Call(cancel, 0, 20, uintptr(ny), 605, 38,
					uintptr(SWP_NOZORDER|SWP_NOACTIVATE))
			}
		}
		if cancel != 0 {
			var rc RECT
			procGetWindowRectProc.Call(cancel, uintptr(unsafe.Pointer(&rc)))
			var wr RECT
			procGetWindowRectProc.Call(h, uintptr(unsafe.Pointer(&wr)))
			want := int32(rc.Bottom-wr.Top) + 15
			if want != int32(wr.Bottom-wr.Top) {
				// 只改高度：cx 必须显式给窗口宽度 660，传 0 会把窗口压成 0 宽，
				// 结果就是「审批弹窗根本没出现」（v38 实测）。SWP_NOMOVE 保证不挪位。
				procSetWindowPosProc.Call(h, 0, 0, 0, 660, uintptr(want),
					uintptr(SWP_NOMOVE|SWP_NOZORDER|SWP_NOACTIVATE))
			}
		}
	}
}

// permissionDialogProc 审批窗窗口过程。
func permissionDialogProc(hWnd uintptr, msg uint32, wParam uintptr, lParam uintptr) uintptr {
	hs := permissionHandles
	if hs == nil {
		ret, _, _ := procDefWindowProc.Call(hWnd, uintptr(msg), wParam, lParam)
		return ret
	}

	switch msg {
	case WM_COMMAND:
		ctrlID := int(wParam & 0xFFFF)
		switch {
		case ctrlID == IDP_BTN_CANCEL:
			hs.Result = acpPermissionOutcome{} // OptionID 空 = cancelled
			hs.Done = true
			procDestroyWindow.Call(hWnd)
			return 0
		case ctrlID >= IDP_OPT_BASE && ctrlID < IDP_BTN_CANCEL:
			idx := ctrlID - IDP_OPT_BASE
			if idx >= 0 && idx < len(hs.Opts) {
				hs.Result = acpPermissionOutcome{OptionID: hs.Opts[idx].OptionID}
				hs.Done = true
				procDestroyWindow.Call(hWnd)
			}
			return 0
		}
		return 0

	case WM_CTLCOLOREDIT, WM_CTLCOLORSTATIC:
		brush, _, _ := procGetStockObject.Call(0) // WHITE_BRUSH
		return brush

	case WM_CLOSE:
		// 点右上角 × 等同取消：绝不当成「放行」
		hs.Result = acpPermissionOutcome{}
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
