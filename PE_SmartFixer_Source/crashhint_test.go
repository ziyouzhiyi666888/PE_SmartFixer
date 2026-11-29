package main

import (
	"strings"
	"testing"
	"time"
)

// v1.17：开始诊断也要带上崩溃线索。这里只测拼字符串，不碰真实转储目录。
func TestCrashHintForDiagnose(t *testing.T) {
	now := time.Date(2026, 11, 20, 15, 0, 0, 0, time.Local)

	// 盘符为空 / 不存在的盘：必须给一句人能看的原因，且不是空串
	got := crashHintForDiagnose("", now)
	if !strings.Contains(got, "【崩溃记录】") {
		t.Fatalf("空盘符也要有标题，got=%q", got)
	}
	if !strings.Contains(got, "不要编造") {
		t.Errorf("没找到时要压住胡编，got=%q", got)
	}

	got = crashHintForDiagnose("Z", now)
	if !strings.Contains(got, "【崩溃记录】") {
		t.Fatalf("不存在的盘也要有标题，got=%q", got)
	}
	if strings.Contains(got, "停止代码") {
		t.Errorf("没读到转储时不应出现停止代码，got=%q", got)
	}
}

// 有记录时的文案：走 crashSection 之外的短版本，字数要明显更少。
func TestCrashHintForDiagnoseWithDump(t *testing.T) {
	now := time.Date(2026, 11, 20, 15, 0, 0, 0, time.Local)
	cd := crashDump{
		Path:       `C:\Windows\Minidump\110426-7671-01.dmp`,
		StopCode:   0x0000007E,
		DriverName: "nvlddmkm.sys",
		Time:       now.Add(-2 * time.Hour),
		Size:       512 * 1024,
	}
	ci := crashInfo{Found: true, Dump: cd, Age: 2 * time.Hour}

	hint := crashHintText(ci, now)
	for _, want := range []string{"【崩溃记录】", "0x0000007E", "nvlddmkm.sys", "线索", "距今"} {
		if !strings.Contains(hint, want) {
			t.Errorf("短线索缺 %q，got=%q", want, hint)
		}
	}
	if strings.Contains(hint, cd.Path) {
		t.Errorf("开始诊断的短线索不该念文件路径，got=%q", hint)
	}
	long := crashSection(ci, now)
	if len(hint) >= len(long) {
		t.Errorf("短线索应该比完整小节短：hint=%d long=%d", len(hint), len(long))
	}

	// 太旧的记录要标注
	old := ci
	old.Dump.Time = now.Add(-30 * 24 * time.Hour)
	old.Age = 30 * 24 * time.Hour
	old.Stale = true
	if !strings.Contains(crashHintText(old, now), "很可能不是这次") {
		t.Errorf("超过 7 天要提示，got=%q", crashHintText(old, now))
	}

	// 没有时间信息
	noTime := ci
	noTime.Dump.Time = time.Time{}
	noTime.NoTime = true
	if !strings.Contains(crashHintText(noTime, now), "没有记录") {
		t.Errorf("无时间要说明，got=%q", crashHintText(noTime, now))
	}
}
