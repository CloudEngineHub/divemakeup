package speech

import "testing"

func TestV0102_StopIntentAllLocalesEOS(t *testing.T) {
	// All 23 positive phrases from v078_skydive_ux_test.go plus urgent/vocative forms.
	positives := []string{
		"停", "停一下", "暂停", "暂停一下", "等等", "别点", "别点了", "算了停", "取消",
		"stop", "Stop!", "stop now", "wait", "hold on", "pause", "cancel",
		"arrête", "stopp", "warte", "detente", "espera",
		"止まって", "ストップ", "멈춰", "잠깐",
		// Existing standalone stops
		"停止", "停下", "别动", "halt", "abort", "stop please", "please stop",
		// Unambiguous urgent imperatives
		"快停", "快停下", "马上停", "立刻停", "立刻停止", "别动了", "不要点了",
		"stop right now", "stop clicking", "stop immediately", "please stop now", "stop it", "stop that",
		// Clause-initial vocatives & interjections
		"hey dive stop", "hey dive, stop now!", "ok dive pause", "okay dive, cancel",
		"hey divemakeup stop clicking", "dive makeup, hold on",
		"dive stop", "divemakeup, wait", "please, stop",
		"小潜停一下", "小潜，别点了", "哎等等", "喂，停", "诶暂停", "请停止", "那个，取消",
		"dive 止まって", "hey dive, stopp", "hey dive, 멈춰",
		// Multi-clause pure stops
		"停，别动", "停一下，别点了", "stop, wait", "stop, stop now",
	}
	for _, s := range positives {
		stopNow, deferEOS := IsEmergencyStopUtterance(s, false)
		if !stopNow || deferEOS {
			t.Errorf("EOS IsEmergencyStopUtterance(%q) = (%v, %v), want (true, false)", s, stopNow, deferEOS)
		}
		a := AnalyzeVoiceUtterance(s)
		if a.Raw != s {
			t.Errorf("Raw mutated: got %q want %q", a.Raw, s)
		}
		if !a.IsStandaloneStop || a.DeferStopUntilEOS {
			t.Errorf("AnalyzeVoiceUtterance(%q) = %+v, want IsStandaloneStop=true DeferStopUntilEOS=false", s, a)
		}
	}

	// All 8 negative phrases from v078_skydive_ux_test.go plus task-object / URL / path cases.
	negatives := []string{
		"", "   ",
		"打开暂停设置", "don't stop until done", "don't stop",
		"please pause the music later", "open stop button settings",
		"帮我取消订单并关闭浏览器标签页",
		// Task-object / search / negated cases
		"取消订阅", "点击取消按钮", "搜索停止响应", "cancel my subscription", "click pause",
		"停止服务", "暂停音乐", "stop button", "do not stop", "别停", "不要停",
		// Vocatives alone or followed by non-stop task
		"dive", "hey dive", "please", "hey dive open settings", "小潜打开设置",
		// Missing boundary after ASCII vocative
		"divestop", "pleasestop", "heydivestop",
		// URLs & paths containing stop/cancel tokens
		"https://dive.makeup/stop", "/tmp/cancel.txt", "打开 https://dive.makeup/stop",
		"hey dive, https://dive.makeup/stop", "check /tmp/cancel.txt",
		"stop_btn",
		// Revision mixed clause
		"停止，不对改成打开设置",
	}
	for _, s := range negatives {
		stopNow, deferEOS := IsEmergencyStopUtterance(s, false)
		if stopNow || deferEOS {
			t.Errorf("EOS IsEmergencyStopUtterance(%q) = (%v, %v), want (false, false)", s, stopNow, deferEOS)
		}
		stopP, deferP := IsEmergencyStopUtterance(s, true)
		if stopP || deferP {
			t.Errorf("partial IsEmergencyStopUtterance(%q) = (%v, %v), want (false, false)", s, stopP, deferP)
		}
	}
}

func TestV0102_StreamingPartialDefersBareButFiresUrgent(t *testing.T) {
	// Bare prefix-ambiguous stems MUST defer until EOS on streaming partials.
	deferredOnPartial := []string{
		"停", "停止", "暂停", "取消", "等等", "等一下", "别动", "别点",
		"stop", "Stop!", "cancel", "pause", "wait", "hold on", "halt", "abort",
		"arrête", "stopp", "warte", "detente", "espera",
		"止まって", "ストップ", "멈춰", "잠깐",
		// With vocatives
		"hey dive, stop", "dive cancel", "哎等等", "那个，取消", "please stop", "stop please",
	}
	for _, s := range deferredOnPartial {
		stopNow, deferEOS := IsEmergencyStopUtterance(s, true)
		if stopNow || !deferEOS {
			t.Errorf("partial IsEmergencyStopUtterance(%q) = (%v, %v), want (false, true)", s, stopNow, deferEOS)
		}
		a := AnalyzeVoiceUtteranceStreaming(s, true)
		if a.IsStandaloneStop || !a.DeferStopUntilEOS {
			t.Errorf("AnalyzeVoiceUtteranceStreaming(%q, true) = %+v, want IsStandaloneStop=false DeferStopUntilEOS=true", s, a)
		}
	}

	// Explicit urgent multi-word/unambiguous imperatives MUST fire immediately on partials.
	immediateOnPartial := []string{
		"停一下", "暂停一下", "快停", "快停下", "马上停", "立刻停", "立刻停止",
		"别点了", "别动了", "算了停", "不要点了",
		"stop now", "stop right now", "stop clicking", "stop immediately",
		"please stop now", "stop it", "stop that",
		// With vocatives
		"小潜停一下", "小潜，别点了", "hey dive, stop now!", "ok dive stop clicking",
	}
	for _, s := range immediateOnPartial {
		stopNow, deferEOS := IsEmergencyStopUtterance(s, true)
		if !stopNow || deferEOS {
			t.Errorf("partial IsEmergencyStopUtterance(%q) = (%v, %v), want (true, false)", s, stopNow, deferEOS)
		}
	}
}
