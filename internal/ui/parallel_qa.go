package ui

import (
	"context"
	"strings"
	"sync"

	"github.com/web-casa/divemakeup/internal/media/speech"
)

var (
	parallelQAAsciiMutationPrefixes = []string{
		"double click", "double-click", "right click", "right-click",
		"turn on", "turn off", "second task",
		"click", "tap", "press", "type", "enter", "write",
		"delete", "remove", "close", "open", "launch", "run",
		"start", "stop", "pause", "cancel", "restart",
		"drag", "drop", "scroll", "move", "fill", "submit",
		"save", "send", "install", "uninstall", "create",
		"edit", "modify", "change", "switch", "enable", "disable",
		"buy", "order", "archive", "mute", "unmute",
		"paste", "copy", "cut", "upload", "download",
		"export", "import", "rename", "print", "refresh", "reload",
		"minimize", "maximize", "select", "toggle", "check", "uncheck",
		"reset", "clear",
	}

	parallelQAZhMutationPrefixes = []string{
		"双击", "右键", "点击", "点一下", "按下", "输入", "写入",
		"删除", "删掉", "删了", "移除", "关闭", "关掉", "打开",
		"启动", "运行", "停止", "暂停", "取消", "重启",
		"拖动", "拖拽", "滚动", "翻页", "移动", "填写", "提交",
		"保存", "发送", "安装", "卸载", "创建", "新建", "编辑",
		"修改", "改成", "换成", "切换", "开启", "启用", "禁用",
		"购买", "下单", "归档", "静音", "粘贴", "复制", "剪切",
		"上传", "下载", "导出", "导入", "重命名", "打印", "刷新",
		"最小化", "最大化", "勾选", "取消勾选", "重置", "清空",
	}

	parallelQAZhActionStems = []string{
		"删掉", "删除", "删了", "移除", "关掉", "关闭", "打开", "点击",
		"双击", "右键", "点一下", "按下", "输入", "写入", "启动", "运行",
		"停止", "暂停", "取消", "重启", "拖动", "拖拽", "滚动", "翻页",
		"移动", "填写", "提交", "保存", "发送", "安装", "卸载", "创建",
		"新建", "编辑", "修改", "改成", "换成", "切换", "开启", "启用",
		"禁用", "购买", "下单", "归档", "静音", "粘贴", "复制", "剪切",
		"上传", "下载", "导出", "导入", "重命名", "打印", "刷新",
		"最小化", "最大化", "勾选", "取消勾选", "重置", "清空",
		"删", "关", "点",
	}

	parallelQAAsciiReadOnlyPrefixes = []string{
		"explain", "tell me what", "tell me why", "tell me where",
		"tell me which", "tell me when", "tell me who",
		"summarize", "describe", "read this", "read the", "show me what", "look at",
	}

	parallelQAZhReadOnlyPrefixes = []string{
		"看看", "看下", "看一下", "读一下", "读出", "解释一下", "解释",
		"总结一下", "总结", "描述一下", "描述", "查看", "告诉我",
	}

	parallelQAClauseSeparators = []string{
		" and then ", " then ", " now ",
		"然后", "接着", "顺便", "并且",
	}

	parallelQAImperativeClauses = []string{
		"second task",
		"then click", "and click", "and open", "and close",
		"and delete", "and save", "and send", "and run",
		"please click", "please open", "please delete", "please close",
		"please save", "please send", "please type", "please run",
		"please press", "please tap", "please submit", "please install",
		"please cancel", "please stop", "please pause",
		"然后点", "并关闭", "并且", "并删除", "并打开", "并保存", "并发送",
		"帮我点击", "帮我打开", "帮我关闭", "帮我删除", "帮我删掉",
		"帮我发送", "帮我保存", "帮我输入", "帮我创建", "帮我新建",
		"帮我编辑", "帮我修改", "帮我改成", "帮我换成", "帮我切换",
		"帮我安装", "帮我卸载", "帮我购买", "帮我下单", "帮我取消",
		"帮我暂停", "帮我停止", "帮我重启", "帮我运行", "帮我启动",
		"帮我拖动", "帮我滚动", "帮我填写", "帮我提交",
	}

	parallelQAAsciiPolitePrefixes = []string{
		"why don't you", "why dont you", "why not",
		"could you please", "would you please", "can you please",
		"could you just", "can you just",
		"could you", "would you", "can you", "will you", "please",
	}

	parallelQAZhPolitePrefixes = []string{
		"你能帮我", "可以帮我", "麻烦帮我", "请帮我",
		"能不能帮我", "能不能", "你可以", "麻烦你", "请你",
		"你能", "可以", "麻烦", "帮我", "请",
	}

	parallelQAAsciiQuestionPrefixes = []string{
		"what", "why", "where", "which", "who", "when",
		"how many", "how much",
		"explain", "describe", "summarize", "read this", "read the",
		"status", "progress",
		"is this", "is that", "is there", "is it", "are there",
		"does this", "does that",
		"tell me what", "tell me why", "tell me where",
		"tell me which", "tell me when", "tell me who",
		"can you explain", "could you explain", "show me what", "look at",
	}

	parallelQAZhQuestionFrames = []string{
		"什么", "为什么", "为何", "哪", "怎么回事",
		"到哪一步", "做到哪", "进度", "状态", "解释",
		"读一下", "写着什么", "看看是什么",
		"有没有", "是不是", "帮我看看", "总结一下",
	}
)

// isReadOnlyScreenQuestion conservatively classifies whether a user utterance submitted while
// an execution task holds the write lease can safely route to the lock-free read-only Parallel QA
// Lane. Fail-closed: stops, revision cues, imperative mutation commands, multi-clause commands,
// and ambiguous questions lacking an explicit observational frame always return false.
func isReadOnlyScreenQuestion(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}

	analysis := speech.AnalyzeVoiceUtteranceStreaming(trimmed, false)
	if analysis.IsStandaloneStop || analysis.HasRevisionCue {
		return false
	}

	lower := strings.ToLower(trimmed)

	// Reject explicit multi-step or imperative mutation clauses anywhere in the utterance.
	for _, clause := range parallelQAImperativeClauses {
		if containsClauseBoundary(lower, clause) {
			return false
		}
	}

	clauses := splitParallelQAClauses(lower)
	if len(clauses) == 0 {
		return false
	}

	hasReadOnlyFrame := false
	for _, clause := range clauses {
		if clause == "" {
			continue
		}
		if isDiagnosticWhyClause(clause) {
			hasReadOnlyFrame = true
			continue
		}
		// Reject bare leading mutation verbs or object disposal constructions.
		if hasLeadingMutationVerb(clause) || hasObjectDisposalMutation(clause) {
			return false
		}
		// Strip polite request prefixes ("Could you ...", "请帮我...") and reject any
		// action/mutation verb in the remainder unless clearly diagnostic "why".
		candidate := clause
		if rem, ok := stripPolitePrefix(clause); ok {
			if rem == "" {
				continue
			}
			if isDiagnosticWhyClause(rem) {
				hasReadOnlyFrame = true
				continue
			}
			if hasLeadingMutationVerb(rem) || hasObjectDisposalMutation(rem) {
				return false
			}
			candidate = rem
		}
		if containsAnyMutationVerb(candidate) {
			return false
		}
		if hasAffirmativeReadOnlyFrame(clause) || hasAffirmativeReadOnlyFrame(candidate) {
			hasReadOnlyFrame = true
		}
	}
	return hasReadOnlyFrame
}

func splitParallelQAClauses(lower string) []string {
	rawParts := strings.FieldsFunc(lower, func(r rune) bool {
		switch r {
		case '.', '!', '?', ';', '\n', ',',
			'。', '！', '？', '；', '，':
			return true
		default:
			return false
		}
	})
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if t := strings.TrimSpace(p); t != "" {
			parts = append(parts, t)
		}
	}
	for _, sep := range parallelQAClauseSeparators {
		lead := strings.TrimLeft(sep, " ")
		next := make([]string, 0, len(parts))
		for _, p := range parts {
			for _, sub := range strings.Split(p, sep) {
				t := strings.TrimSpace(sub)
				if lead != "" && strings.HasPrefix(t, lead) {
					t = strings.TrimSpace(strings.TrimPrefix(t, lead))
				}
				if t != "" {
					next = append(next, t)
				}
			}
		}
		parts = next
	}
	return parts
}

func isDiagnosticWhyClause(clause string) bool {
	s := strings.TrimSpace(clause)
	if s == "" {
		return false
	}
	if hasASCIIPhrasePrefix(s, "why don't you") || hasASCIIPhrasePrefix(s, "why dont you") || hasASCIIPhrasePrefix(s, "why not") {
		return false
	}
	return hasASCIIPhrasePrefix(s, "why") ||
		strings.HasPrefix(s, "为什么") ||
		strings.HasPrefix(s, "为何")
}

func hasAffirmativeReadOnlyFrame(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	for _, frame := range parallelQAZhQuestionFrames {
		if strings.Contains(s, frame) {
			return true
		}
	}
	for _, prefix := range parallelQAAsciiQuestionPrefixes {
		if hasASCIIPhrasePrefix(s, prefix) {
			return true
		}
	}
	return false
}

func containsAnyMutationVerb(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	for _, p := range parallelQAZhMutationPrefixes {
		if strings.Contains(s, p) {
			return true
		}
	}
	for _, p := range parallelQAAsciiMutationPrefixes {
		if hasASCIIWordPhrase(s, p) {
			return true
		}
	}
	return false
}

func containsClauseBoundary(lower, clause string) bool {
	if isASCIIString(clause) {
		return hasASCIIWordPhrase(lower, clause)
	}
	return strings.Contains(lower, clause)
}

func hasLeadingMutationVerb(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	for _, p := range parallelQAZhMutationPrefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	for _, p := range parallelQAAsciiMutationPrefixes {
		if hasASCIIPhrasePrefix(s, p) {
			return true
		}
	}
	// Reject leading disposal constructions such as "把文件删掉？" or "将窗口关闭？".
	return hasObjectDisposalMutation(s)
}

func hasObjectDisposalMutation(s string) bool {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "把") && !strings.HasPrefix(s, "将") {
		return false
	}
	for _, stem := range parallelQAZhActionStems {
		if strings.Contains(s, stem) {
			return true
		}
	}
	return false
}

func stripPolitePrefix(lower string) (string, bool) {
	s := strings.TrimSpace(lower)
	for _, p := range parallelQAAsciiPolitePrefixes {
		if hasASCIIPhrasePrefix(s, p) {
			return strings.TrimSpace(s[len(p):]), true
		}
	}
	for _, p := range parallelQAZhPolitePrefixes {
		if strings.HasPrefix(s, p) {
			return strings.TrimSpace(strings.TrimPrefix(s, p)), true
		}
	}
	return "", false
}

func containsMutationVerbAfterNonReadOnly(rem string) bool {
	rem = strings.TrimSpace(rem)
	if rem == "" {
		return false
	}
	for _, p := range parallelQAAsciiReadOnlyPrefixes {
		if hasASCIIPhrasePrefix(rem, p) {
			return false
		}
	}
	for _, p := range parallelQAZhReadOnlyPrefixes {
		if strings.HasPrefix(rem, p) {
			return false
		}
	}
	for _, p := range parallelQAZhMutationPrefixes {
		if strings.Contains(rem, p) {
			return true
		}
	}
	for _, p := range parallelQAAsciiMutationPrefixes {
		if hasASCIIWordPhrase(rem, p) {
			return true
		}
	}
	return false
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

func hasASCIIPhrasePrefix(s, phrase string) bool {
	if !strings.HasPrefix(s, phrase) {
		return false
	}
	if len(s) == len(phrase) {
		return true
	}
	rest := []rune(s[len(phrase):])
	return len(rest) == 0 || !isASCIIWordRune(rest[0])
}

func hasASCIIWordPhrase(s, phrase string) bool {
	start := 0
	for {
		idx := strings.Index(s[start:], phrase)
		if idx < 0 {
			return false
		}
		abs := start + idx
		leftOK := abs == 0
		if !leftOK {
			prev := rune(s[abs-1])
			if s[abs-1] >= 0x80 {
				// Decode previous UTF-8 rune safely.
				runes := []rune(s[:abs])
				prev = runes[len(runes)-1]
			}
			leftOK = !isASCIIWordRune(prev)
		}
		end := abs + len(phrase)
		rightOK := end == len(s)
		if !rightOK {
			next := []rune(s[end:])[0]
			rightOK = !isASCIIWordRune(next)
		}
		if leftOK && rightOK {
			return true
		}
		start = abs + len(phrase)
		if start >= len(s) {
			return false
		}
	}
}

// ParallelQAController coordinates a single-flight read-only QA request running concurrently
// with an active execution write lease. Zero MyGo dependency.
type ParallelQAController struct {
	mu        sync.Mutex
	busy      bool
	cancel    context.CancelFunc
	gen       uint64
	activeGen uint64
}

// TryStart acquires the single-flight QA slot and returns a derived cancellable context,
// monotonic generation token, and idempotent release callback. Returns ok=false if another
// QA call is already active.
func (c *ParallelQAController) TryStart(parent context.Context) (ctx context.Context, gen uint64, release func(), ok bool) {
	if c == nil {
		return nil, 0, nil, false
	}
	if parent == nil {
		parent = context.Background()
	}

	c.mu.Lock()
	if c.busy {
		c.mu.Unlock()
		return nil, 0, nil, false
	}
	ctx, cancel := context.WithCancel(parent)
	c.gen++
	myGen := c.gen
	c.activeGen = myGen
	c.busy = true
	c.cancel = cancel
	c.mu.Unlock()

	var once sync.Once
	release = func() {
		once.Do(func() {
			cancel()
			c.mu.Lock()
			if c.activeGen == myGen {
				c.busy = false
				c.cancel = nil
				c.activeGen = 0
			}
			c.mu.Unlock()
		})
	}
	return ctx, myGen, release, true
}

// Cancel immediately aborts any in-flight QA request and advances the generation token so
// late responses are discarded as stale (e.g. on Emergency Stop or session teardown).
func (c *ParallelQAController) Cancel() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.gen++
	cancel := c.cancel
	c.cancel = nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// IsCurrent reports whether gen matches the latest uncancelled generation token.
func (c *ParallelQAController) IsCurrent(gen uint64) bool {
	if c == nil || gen == 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen == gen
}

// IsBusy reports whether a QA request currently owns the single-flight slot.
func (c *ParallelQAController) IsBusy() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.busy
}

// Run executes fn inside the single-flight QA slot, guaranteeing release and discarding any
// result produced after Cancel or context cancellation.
func (c *ParallelQAController) Run(parent context.Context, fn func(ctx context.Context) (string, error)) (answer string, started bool, err error) {
	ans, _, started, err := c.RunWithGen(parent, fn)
	return ans, started, err
}

// RunWithGen executes fn inside the single-flight QA slot and returns the generation token so
// callers posting results asynchronously onto a UI thread can re-check IsCurrent(gen) before
// mutating reactive Signals.
func (c *ParallelQAController) RunWithGen(parent context.Context, fn func(ctx context.Context) (string, error)) (answer string, gen uint64, started bool, err error) {
	if c == nil || fn == nil {
		return "", 0, false, nil
	}
	ctx, myGen, release, ok := c.TryStart(parent)
	if !ok {
		return "", 0, false, nil
	}
	defer release()

	ans, callErr := fn(ctx)
	if !c.IsCurrent(myGen) || ctx.Err() != nil {
		if callErr != nil {
			return "", myGen, true, callErr
		}
		if ctx.Err() != nil {
			return "", myGen, true, ctx.Err()
		}
		return "", myGen, true, context.Canceled
	}
	if callErr != nil {
		return "", myGen, true, callErr
	}
	return ans, myGen, true, nil
}
