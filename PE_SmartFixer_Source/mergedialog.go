package main

// ===== v1.2 第 5 步：合并弹窗（协议 + 权限 + 历史图片） =====
//
// 设计依据见 V1.2_PLAN.md 第四章。原设计是「点按钮 → 协议弹窗 → 再弹权限选择」，
// 连续两次模态框，用户负担太重。这里把三件事合并进一个自绘对话框：
//
//	① 协议正文（可滚动，必须滚到底才能勾"同意"；正文随档位切换）
//	② 三档权限单选（v1.3 起无预选，用户必须自己选）
//	③ 历史截图是否沿用（只有确实存在历史图时才显示这一行）
//
// v1.3 追加：完全模式在主协议勾选之外，还需要一个独立的红字勾选
// （requireExtraConsent / mergeResultOK），因为该档改动不可撤销。
//
// 为什么用自绘的 CreateWindowExW 而不是 DialogBox：
//   - 项目零第三方依赖，也不引入 .rc 资源编译；自绘全部走 main.go 已有的 Win32 proc
//   - 单选按钮可以直接用 BUTTON + BS_AUTORADIOBUTTON 样式，互斥由系统窗口组负责
//   - 勾选框的可禁用/启用靠 EnableWindow 精确控制，比改文案更不容易被误点
//
// 本文件的纯逻辑部分（mergeDialogState / agreementReached / mergeResultMode）
// 全部与 UI 解耦，可单测；真正的窗口过程在 dialog_windows.go。

import (
	"strings"
)

// 协议正文。放在代码里而不是外部文件：
// PE 环境下多一个要一起拷的文本文件就多一个丢文件的可能，
// 而协议内容本身必须是"用户一定能看到"的东西。
//
// 结构：一~五、七~九 是通用条款（三档共用），第六章「关于权限档位」按档位切换。
// 唯一不同处就是第六章，所以拆成 agreementHead / agreementSection6(mode) / agreementTail
// 三段拼接，避免同一份文案复制三遍、改一处漏两处。
const agreementHead = `PE_SmartFixer 使用协议（v1.2）

一、这是什么
  「深度修复」指的是由 AI 智能体（Reasonix）接管，直接在这台电脑上
  观察系统状态、执行命令、修改注册表与文件。它不是一次性的问答，
  而是一个会连续行动、连续改动的会话过程。

二、和常规诊断的区别
  常规诊断：上传一张截图 → AI 返回一段建议 → 程序按白名单执行
  有限的注册表/文件动作，动不了别的地方。
  深度修复：AI 可以运行任意命令、读写任意位置，能力远大于常规诊断，
  风险也远大于常规诊断。常规诊断解决不了的问题，深度修复才有机会解决。

三、token 消耗提醒
  深度修复是一个多轮会话，每一步都要调用一次云端的 AI 模型。
  它的 token 消耗可能是常规诊断的数十倍甚至更多，而 token 是要花钱的。
  消耗量取决于问题有多复杂、AI 走了多少弯路，事先无法准确预估。

四、数据会离开这台电脑
  您提供的截图、文字描述，以及 AI 在会话中读取到的系统信息，
  都可能被发送到 AI 服务商进行分析。
  这些内容可能包含硬件信息、软件名称、用户路径、注册表内容等个人数据。
  请勿上传或让 AI 读取含密码、身份证件、密钥等敏感信息的内容。

五、AI 会出错
  AI 给出的判断与操作不保证正确。程序会在执行前做格式校验，
  拒绝执行无法识别的动作，但无法保证执行结果一定解决问题，
  也无法保证它不会做出您意想不到的改动。
  程序会要求您明确选择权限档位，档位决定了 AI 每一步是否需要您的同意。
`

// 第九章以后的部分，三档共用。责任承担（九）是总括兜底条款：
// 前面几条都是分场景说明，这条回答"出了问题谁来担"。
const agreementTail = `
七、请先备份重要数据
  在进行任何修改前，请尽可能把重要文件备份到另一块磁盘或 U 盘。
  本工具不对数据安全做出任何保证。

八、您可以随时停止
  深度修复进行中，您可以随时中断会话。
  但请注意：中断只能阻止后续动作，已经执行的修改不会自动撤销。
  深度修复产生的修改不记录回滚点，不会像常规诊断那样自动回滚。

九、责任承担
  本程序依据「现状」提供，不作任何明示或暗示的担保。
  是否使用深度修复、选择哪一档权限、是否采纳 AI 的建议，
  均由您自主判断和决定。
  因使用本程序或采纳其建议而产生的直接或间接损失（包括但不限于
  数据丢失、系统损坏、时间与费用支出），由您自行承担。
  本程序的作者与贡献者不对上述损失承担责任。

──────────────────────────────────────────────
阅读并理解以上内容后，请滚动到底部勾选同意。
`

// agreementSection6 返回第六章「关于权限档位」的正文，随档位变化。
//
// 三档的差异只在这一章，但差异是实质性的（要不要弹窗、改完能不能撤），
// 所以每一档都独立成文，而不是用"见上文"糊弄过去。
func agreementSection6(mode string) string {
	mark := func(m string) string {
		if m == mode {
			return "●"
		}
		return "○"
	}
	var body string
	switch mode {
	case ModeReadOnly:
		body = `  您当前选择的是「👁 只读体检」：
   · 您是想先看清楚问题、不希望 AI 动手改东西。
   · 写操作（改注册表、写系统文件、执行变更类命令）会被系统直接拒绝，
     不会因为您没看见而放过。
   · 注意：这一档下 AI 执行的命令【仍然会弹出询问窗口】，
     您需要逐条点「允许」它才会执行。弹窗多不是因为它在乱来，
     而是因为这一档把所有命令都交给您过目。
   · 极少数危险命令（格式化、磁盘分区、删引导、删注册表项等）
     被一份黑名单直接拦死，连询问都不会出现。
   · Reasonix 自身运行会产生会话记录与日志，这不属于对系统的修改。
   如果您希望 AI 能动手修复，请改选「✋ 受限模式」。` + scopeClause
	case ModeGuarded:
		body = `  您当前选择的是「✋ 受限模式（推荐）」：
   · 只读的查询命令直接执行，不会打扰您。
   · 可能修改系统的命令，在执行前会弹出窗口，列出具体内容，
     由您逐条决定允许还是拒绝。
   · 少数无法预判后果的命令（内联脚本、eval、xargs 等），
     无论哪一档都会强制询问。
   · 您点「允许」之后，该动作就会真的执行，没有二次确认。` + scopeClause
	case ModeFull:
		body = `  您当前选择的是「⚡ 完全模式」：
   · AI 对【目标系统盘】的绝大多数操作会直接执行，不会逐条询问您。
   · 操作记录是在执行之后才显示出来的，不是执行之前给您看的。
   · 唯一的自动防线是一份危险命令黑名单，它按字节大小写匹配，
     「Reg Delete」这类混合大小写的写法可能漏网，
     也无法覆盖全部危险操作。
   · 部分特殊请求（写配置文件、退出沙箱、联网出网等）
     即使在这一档也仍会询问您。
   · 修改一经执行无法撤销，产生的后果由您自行承担。
   如果您希望每一步都由自己确认，请改选「✋ 受限模式」。` + scopeClause
	default:
		// 未选档位不应走到这里；给一段中性说明而不是空白
		body = `  请在下方单选按钮中选择一档权限，档位决定 AI 每一步是否需要您的同意。`
	}
	return "\n六、关于权限档位\n" +
		"  " + mark(ModeReadOnly) + " 👁 只读体检 —— 只查询，不修改任何东西\n" +
		"  " + mark(ModeGuarded) + " ✋ 受限模式 —— 可能修改系统的命令会先询问您\n" +
		"  " + mark(ModeFull) + " ⚡ 完全模式 —— 直接执行，不逐条询问\n\n" +
		body + "\n"
}

// scopeClause 是三个档位共用的「范围限制」说明，追加在每档正文末尾。
//
// 必须写清楚两件事，否则用户会误以为完全模式连范围也放开了：
//  1. 范围锁在【所有档位】都生效，与档位无关——档位管"问不问"，不管"能写哪里"
//  2. 这把锁对文件有效，对注册表/分区表/引导项这类不走路径的操作无效
//
// 第 2 点是 --workspace-only 的固有边界（tool_environment.go:70-72 只改
// writeRoots，管不到 reg.exe / diskpart / bcdedit），不能对用户隐瞒。
const scopeClause = `
   【范围限制，三档相同】
   · 无论您选择哪一档，AI 能写入的范围都只限于【目标系统盘】
     （程序自动探测出的那块装有 Windows 的磁盘）。
   · 其他磁盘——包括 U 盘、移动硬盘、其他数据盘、以及 PE 自身的
     内存盘——一律无法写入。这不是"需要您批准"，而是根本写不进去。
   · 档位改变的是"要不要询问您"，不改变"能写到哪里"。
   · 如实说明：这条范围限制针对的是文件读写。注册表、分区表、
     系统引导项这类通过系统接口操作、不经过文件路径的改动，
     不受该范围限制约束，只能靠上面说的询问机制与命令黑名单来管。`

// agreementTextFor 拼出某一档位下用户实际看到并同意的完整协议正文。
//
// 弹窗里切换档位时必须重新调用它换正文，并把滚动条归零、
// 让用户对新的一份重读一遍——他刚读完的那份不是现在这份。
func agreementTextFor(mode string) string {
	return agreementHead + agreementSection6(mode) + agreementTail
}

// agreementText 保留为 defaultMode 下的正文快照，供不依赖具体档位的场景使用
// （例如日志里记录"协议版本"）。实际弹窗展示一律走 agreementTextFor。
var agreementText = agreementTextFor(defaultAgreementMode())

// defaultAgreementMode 返回拼 agreementText 用的档位：弹窗无预选，
// 这里取风险最低的只读档——哈希只用于标识协议版本，与用户的选择无关。
func defaultAgreementMode() string {
	return ModeReadOnly
}

// requireExtraConsent 判断该档位是否需要"额外的红字勾选"。
//
// 目前只有完全模式需要：它的后果不可撤销，且用户点一次就放行所有操作，
// 光一个「我已阅读并同意」不足以让人意识到严重性，所以再要一次明确勾选。
func requireExtraConsent(mode string) bool {
	return mode == ModeFull
}

// agreementConsentText 是主协议勾选框的文案（v1.3）。
// 单独抽成函数，因为弹窗控件、缺项提示、测试三处都要用它，不能各写一份。
func agreementConsentText() string {
	return "我已完整阅读上述条款，理解其中的风险，并同意自行承担相应后果"
}

// fullModeConsentText 是完全模式的额外红字勾选文案（v1.3）。
// 强调"不会逐条询问"和"无法撤销"，这是他真正要权衡的两件事。
func fullModeConsentText() string {
	return "我已了解：完全模式不会逐条询问，AI 的修改一经执行无法撤销，我自愿承担由此产生的全部后果"
}

// 权限档位在弹窗里的排列顺序。v1.3 起不预选，顺序只影响视觉排列。
var mergeModeOptions = []string{ModeReadOnly, ModeGuarded, ModeFull}

// modeOptionLabel 生成单选项的文字（带图示，与主界面三个按钮的图标一致）。
//
// 文案里的每个说法都对应源码里已核实的真实行为，不是泛泛而谈：
//   - 只读档：verdict.go 对非只读调用一律 RefusalReadOnly 直接拒绝
//   - 受限档：permission.go 的 decideBashSubject 对只读命令直接放行、不弹窗，
//     所以写"可能修改系统的命令会先询问"，不能写"每条命令都询问"
//   - 完全档：approval.go 的 bypassAllowsLocked 直通，但 deny 与
//     requiresFreshApprovalTool 仍强制人工
func modeOptionLabel(mode string) string {
	switch mode {
	case ModeReadOnly:
		return "👁 只读体检 —— 只查询，不改注册表、不写系统文件"
	case ModeGuarded:
		return "✋ 受限模式（推荐）—— 可能修改系统的命令会先弹窗询问"
	case ModeFull:
		return "⚡ 完全模式 —— 直接执行不再询问，改动无法撤销，风险自担"
	}
	return mode
}

// mergeDialogState 弹窗需要显示的初始状态。
// 抽成结构体的好处：UI 代码只负责"照着画"，判断逻辑全在下面几个纯函数里。
type mergeDialogState struct {
	DefaultMode   string // 初始选中的档位（v1.3 起为空串 = 无预选）
	HasHistoryImg bool   // 是否显示"沿用历史截图"这一行
	HistoryPath   string // 历史截图的完整路径（仅用于展示）
	HistoryTime   string // 历史截图的时间（仅用于展示）
	Exe           string // 将要启动的 reasonix 路径
	CanAgree      bool   // 初始是否允许勾选（正常情况下是 false：必须先滚到底）
}

// newMergeDialogState 根据当前环境算出弹窗初始状态。
//
// 三个刻意的默认值：
//   - 默认档位是空串，即"无预选"（v1.3 决策）：档位是用户对自己风险
//     敞口的主动选择，预选任何一档都等于替他做了一次决定。空串在
//     mergeResultMode 里会被 isValidMode 挡下，所以不选就启动不了，
//     不存在"静默兜底成只读"这种事
//   - CanAgree 初始为 false：协议没滚完之前不允许勾选
//   - 历史图片只在确实找得到文件时才显示，避免出现一行点不动的空选项
func newMergeDialogState() mergeDialogState {
	st := mergeDialogState{
		DefaultMode: "", // 无预选
		CanAgree:    false,
		Exe:         loadReasonixConfig().Exe,
	}
	if p, _ := pickHistoricalImage(); p != "" {
		st.HasHistoryImg = true
		st.HistoryPath = p
		if mem, err := loadFixMemory(fixMemoryPath()); err == nil {
			st.HistoryTime = mem.LastImageTime
		}
	}
	return st
}

// agreementReached 判断协议是否已滚动到底部。
//
// 参数就是滚动条的三个值，直接来自 GetScrollInfo：
//   - pos：当前顶部行号
//   - max：可滚动到的最大顶部行号
//   - page：一屏能显示多少行
//
// 判定条件是 pos >= max（已到最底），再加上一个"内容不足一屏"的例外：
// 正文高度 <= 一屏时 max == 0、pos == 0，天然满足，
// 但为了可读性单独写出来，免得以后有人以为这里漏了边界。
func agreementReached(pos, max, page int32) bool {
	if max <= 0 {
		return true // 内容不足一屏，不需要滚动
	}
	return pos >= max
}

// mergeResultMode 把弹窗里的状态翻译成最终决定。
//
// agreed 表示用户勾了「我已完整阅读并同意」；selectedMode 是单选项，
// 无预选时可能是空串，此时 isValidMode 会拒绝——不选档位不能启动。
// 完全模式额外的红字勾选由 requireExtraConsent 判定，调用方需另行校验
// （见 mergeResultOK）。
func mergeResultMode(agreed bool, selectedMode string) (mode string, ok bool) {
	if !agreed {
		return "", false
	}
	if !isValidMode(selectedMode) {
		return "", false
	}
	return selectedMode, true
}

// mergeResultOK 是完整的放行判定：主协议勾选 + 档位合法 + 完全模式的额外勾选。
//
// 拆成两层是因为"主协议勾了没有"和"完全模式的额外确认"是两件不同的事，
// UI 层要用不同的提示文案告诉用户还差哪一步，不能合并成一个 false。
func mergeResultOK(agreed bool, selectedMode string, extraConsented bool) (mode string, ok bool) {
	mode, ok = mergeResultMode(agreed, selectedMode)
	if !ok {
		return "", false
	}
	if requireExtraConsent(mode) && !extraConsented {
		return "", false
	}
	return mode, true
}

// mergeDialogWarnText 生成弹窗里档位下方那行动态提示。
//
// 只在切换档位时变化，不进协议正文：正文是用户要读的条款，
// 这行是给他"当前选了什么"的即时反馈。文案严格对齐源码实测行为。
func mergeDialogWarnText(mode string) string {
	switch mode {
	case ModeFull:
		return "⚠️ 完全模式不会逐条询问，改动执行后无法撤销。deny 黑名单仍生效，但混合大小写写法可能漏网。"
	case ModeGuarded:
		return "受限模式：可能修改系统的命令会先弹窗询问，只读查询不打扰。"
	case ModeReadOnly:
		return "只读模式：只执行查询类命令，变更操作会被直接拒绝。"
	}
	return "请选择一档权限。不选择无法继续。"
}

// agreementHash 用于在日志里留痕"用户同意的是哪一版协议"。
// 协议一改，哈希就变，后续排查"用户当时同意了什么"时有据可查。
//
// 注意：正文按档位不同而不同，所以哈希只按只读档那一份算，
// 它标识的是"协议版本"，不标识"用户选了哪档"——档位另行记录。
func agreementHash() string {
	// 复用 casefile.go 里的 SHA-256，取前 16 位与图片命名的风格保持一致
	return imageFileName([]byte(agreementText), "agreement.txt")
}

// trimmedAgreementLines 供测试校验协议正文的关键条款是否还在。
// 单独抽出来是为了让"协议被误删段落"这件事能在 CI 里被发现。
func trimmedAgreementLines() []string {
	var out []string
	for _, line := range strings.Split(agreementText, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			out = append(out, s)
		}
	}
	return out
}
