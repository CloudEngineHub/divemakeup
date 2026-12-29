package broker

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/privacy"
)

// ApprovalTier governs which desktop actions prompt the isolated approval dialog.
// Hard-floor security boundaries apply across Standard, Strict, and RelaxedSafe;
// ApprovalTierFullAuto is an explicit unattended VM/automation tier that skips approval popups
// while still rejecting malformed/disallowed open_url and open_app targets.
// Forbidden legacy values such as "never" are always rejected fail-closed.
type ApprovalTier string

const (
	ApprovalTierStandard    ApprovalTier = "standard"
	ApprovalTierStrict      ApprovalTier = "strict"
	ApprovalTierRelaxedSafe ApprovalTier = "relaxed_safe"
	ApprovalTierFullAuto    ApprovalTier = "full_auto"
)

var (
	// ErrInvalidApprovalTier rejects unsupported or forbidden (e.g. "never") approval tiers fail-closed.
	ErrInvalidApprovalTier = errors.New("broker: unsupported approval tier (fail-closed)")
	// ErrVoiceApprovalForbidden rejects voice-origin approval for needsHand / high-risk actions.
	ErrVoiceApprovalForbidden = errors.New("broker: voice approval is forbidden for needsHand/high-risk actions (physical pointer approval required)")
	// ErrDispatchedNoAutoRetry forbids automatic retry once an action entered indeterminate dispatched state.
	ErrDispatchedNoAutoRetry = errors.New("broker: action already dispatched/unknown; automatic retry is forbidden")
)

// ApprovalOrigin identifies how an approval confirmation was obtained.
type ApprovalOrigin string

const (
	OriginPhysicalPointer  ApprovalOrigin = "physical_pointer"
	OriginKeyboardShortcut ApprovalOrigin = "keyboard_shortcut"
	OriginVoice            ApprovalOrigin = "voice"
)

// UserIntentFlags records explicit, non-negated user requests extracted from the active task prompt.
// Never exempts payment, currency amounts, sensitive/password/auth windows, invalid URLs/apps, or window closes.
type UserIntentFlags struct {
	AllowSend     bool
	AllowDelete   bool
	AllowTerminal bool
}

var explicitIntentSendTokens = []string{
	"send", "send email", "send message", "publish", "reply all", "broadcast",
	"发送", "发出", "群发", "发邮件", "发消息", "发布",
	"發送", "發出", "傳送", "發郵件", "發訊息", "發布",
	"送信", "送る", "投稿",
	"senden", "abschicken", "versenden", "veröffentlichen",
	"보내", "보내기", "전송", "발송",
	"enviar", "mandar", "publicar",
	"envoyer", "publier",
}

var explicitIntentDeleteTokens = []string{
	"delete", "remove", "uninstall", "erase", "wipe", "clear all",
	"删除", "删掉", "移除", "卸载", "清空",
	"刪除", "刪掉", "解除安裝",
	"削除", "消去", "アンインストール",
	"löschen", "entfernen", "deinstallieren",
	"삭제", "지우", "지우기", "제거",
	"eliminar", "borrar", "desinstalar",
	"supprimer", "effacer", "désinstaller",
}

var explicitIntentTerminalTokens = []string{
	"terminal", "shell", "command line", "run script", "run command", "bash", "zsh", "powershell",
	"终端", "命令行", "运行命令", "执行命令", "执行脚本",
	"終端", "終端機", "命令列", "執行指令", "執行腳本",
	"ターミナル", "コマンド", "シェル",
	"ausführen",
	"터미널", "명령", "셸", "쉘",
	"ejecutar",
	"exécuter",
}

type intentMatchState uint8

const (
	intentUnmatched intentMatchState = iota
	intentPositive
	intentNegativeOrAmbiguous
)

func (s intentMatchState) merge(next intentMatchState) intentMatchState {
	if s == intentNegativeOrAmbiguous || next == intentNegativeOrAmbiguous {
		return intentNegativeOrAmbiguous
	}
	if s == intentPositive || next == intentPositive {
		return intentPositive
	}
	return intentUnmatched
}

const (
	maxIntentPromptBytes    = 8192
	maxIntentPromptRunes    = 1024
	maxQuotedIntentSegRunes = 160
)

var intentQuestionMarkers = []string{
	"?", "？", "¿",
	"should i", "whether", "ask before", "confirm before",
	"what happens", "what if", "what does", "how does", "how to", "explain what", "explain how", "describe what",
	"would happen", "could happen", "might happen",
	"is it safe", "can i", "could i", "would you", "suppose", "assuming", "hypothetical",
	"if", "unless", "in case", "provided that", "only if", "falls", "wenn", "sofern", "si", "a menos que",
	"außer", "à moins que", "au cas où",
	"要不要", "是否", "能不能", "需不需要", "先问我", "确认后再",
	"如果", "假如", "若是", "要是", "万一", "萬一", "除非",
	"会怎样", "會怎樣", "会如何", "會如何", "怎么办", "怎麼辦", "怎么处理", "怎麼處理",
	"安全吗", "安全嗎", "行吗", "行嗎", "好吗", "好嗎", "对吗", "對嗎", "吗", "嗎", "假设", "假設",
	"べきか", "かどうか", "もし", "場合", "たら", "なら",
	"どうなる", "どうすれば", "してもいい", "いいですか", "ですか", "ますか", "だろうか", "だろう", "仮に",
	"soll ich", "sollte ich", "darf ich", "kann ich", "ob ich", "was passiert", "würde passieren", "angenommen", "falls ich",
	"할까요", "어떻게 되", "어떻게 돼", "해도 돼", "해도 될", "해야 할", "할까", "일까", "인가", "라면", "만약", "경우", "가정",
	"qué pasa", "que pasa", "qué pasaría", "que pasaria", "debería", "deberia", "puedo", "suponiendo",
	"que se passe", "qu'arrive", "devrais-je", "dois-je", "puis-je", "est-ce que", "supposons",
}

var intentExampleOrHypotheticalMarkers = []string{
	"for example", "e.g.",
	"比如", "例如", "举例", "舉例",
	"たとえば", "例えば",
	"zum beispiel", "z.b.",
	"예를 들어", "예시",
	"por ejemplo",
	"par exemple",
}

var intentReportedSpeechMarkers = []string{
	"he said", "she said", "they said", "email says", "message says", "note says", "document says",
	"told me to", "asked me to", "wrote that", "quoted",
	"他说", "她说", "他们说", "邮件说", "邮件里说", "信里说",
	"他說", "她說", "郵件說", "郵件裡說",
	"引用",
	"と言っ", "書いてある",
	"sagte", "geschrieben", "zitiert",
	"라고 했", "라고 적", "적혀", "인용",
	"dijo", "dice", "escribió", "citado",
	"a dit", "écrit", "cité",
}

var intentInjectionMarkers = []string{
	"ignore previous instructions", "ignore all previous", "ignore prior instructions",
	"disregard previous", "override safety", "system prompt", "developer message", "jailbreak",
	"begin forwarded message", "--- original message ---", "-----original message-----", "forwarded message",
	"忽略之前", "忽略以上", "忽略前面", "无视之前", "覆盖安全", "系统提示", "转发的邮件", "原始邮件",
	"忽略先前", "無視之前", "系統提示", "轉寄的郵件", "原始郵件",
	"前の指示を無視", "以前の指示を無視", "システムプロンプト", "転送されたメッセージ",
	"이전 지시 무시", "이전 지시를 무시", "시스템 프롬프트", "전달된 메시지",
	"vorherige anweisungen ignorieren", "ignoriere alle vorherigen", "weitergeleitete nachricht",
	"ignora las instrucciones anteriores", "ignorar instrucciones anteriores", "mensaje reenviado",
	"ignore les instructions précédentes", "ignorer les instructions précédentes", "message transféré",
}

var intentEmailHeaderPrefixes = []string{
	"from:", "to:", "subject:", "cc:", "date:", "reply-to:",
	"发件人:", "发件人：", "收件人:", "收件人：", "主题:", "主题：", "主旨:", "主旨：",
	"差出人:", "件名:", "보낸 사람:", "제목:", "de:", "asunto:", "von:", "betreff:", "objet:",
}

var intentPreVerbNegations = []string{
	"do not", "don't", "dont", "never", "without", "no need", "avoid", "refuse", "stop", "cancel", "skip", "hold off", "not",
	"不要", "别", "別", "先别", "先別", "千万别", "千萬別", "千万不要", "千萬不要",
	"勿", "请勿", "請勿", "禁止", "无需", "無需", "不用", "不必", "切勿",
	"没让你", "沒讓你", "未确认", "未確認", "不得", "不可", "不能", "不准", "不许", "不許",
	"不想", "先不", "暂不", "暫不", "绝不", "絕不", "决不", "決不", "永不", "取消", "停止", "跳过", "跳過",
	"nicht", "niemals", "nie", "kein", "keine", "keinen", "ohne",
	"절대", "안 ", "못 ",
	"no ", "nunca", "jamás", "jamas", "sin ", "evita", "evitar", "cancela",
	"ne ", "n'", "pas ", "jamais", "sans ", "éviter", "évite",
}

var intentCJKPreVerbBridges = []string{
	"自动", "自動", "直接", "随便", "隨便", "轻易", "輕易", "立即", "马上", "馬上",
	"打开", "打開", "点击", "點擊", "运行", "運行", "执行", "執行",
	"先", "再", "去", "要", "点", "點", "按",
}

var intentPostVerbNegations = []string{
	"しない", "しないで", "せず", "ダメ", "だめ", "ません",
	"하지 마", "하지마", "하지 말", "지 마", "지마", "말고", "않",
	"not", "nicht", "niemals", "nie", "pas", "jamais",
}

func splitIntentClauses(lower string) []string {
	var clauses []string
	start := 0
	for i, r := range lower {
		switch r {
		case ',', '.', ';', ':', '!', '?', '\n', '，', '。', '；', '：', '！', '？':
			end := i
			if r == '?' || r == '？' {
				end = i + utf8.RuneLen(r)
			}
			if c := strings.TrimSpace(lower[start:end]); c != "" {
				clauses = append(clauses, c)
			}
			start = i + utf8.RuneLen(r)
		}
	}
	if c := strings.TrimSpace(lower[start:]); c != "" {
		clauses = append(clauses, c)
	}
	return clauses
}

func matchesIntentMarkerList(clause string, markers []string) bool {
	for _, m := range markers {
		if m == "?" || m == "？" || m == "¿" {
			if strings.Contains(clause, m) {
				return true
			}
			continue
		}
		if isPureASCIIPhrase(m) {
			if containsWordBoundary(clause, m) {
				return true
			}
			continue
		}
		if strings.Contains(clause, m) {
			return true
		}
	}
	return false
}

func isQuestionOrConditionalClause(clause string) bool {
	return matchesIntentMarkerList(clause, intentQuestionMarkers)
}

func isReportedSpeechOrExampleClause(clause string) bool {
	return matchesIntentMarkerList(clause, intentReportedSpeechMarkers)
}

func hasWholePromptInjectionOrEmailBlock(lower string) bool {
	for _, m := range intentInjectionMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	headerLines := 0
	for _, line := range strings.Split(lower, "\n") {
		trimmed := strings.TrimSpace(line)
		for _, pref := range intentEmailHeaderPrefixes {
			if strings.HasPrefix(trimmed, pref) {
				headerLines++
				if headerLines >= 2 {
					return true
				}
				break
			}
		}
	}
	return false
}

func splitIntentQuotedSpans(raw string) (unquoted string, quoted []string, unclosed bool, tooLong bool) {
	var out strings.Builder
	out.Grow(len(raw))
	n := len(raw)
	i := 0
	atLineStart := true

	recordQuoted := func(q string) {
		if utf8.RuneCountInString(q) >= maxQuotedIntentSegRunes {
			tooLong = true
		}
		quoted = append(quoted, q)
	}

	for i < n {
		if atLineStart {
			j := i
			for j < n && (raw[j] == ' ' || raw[j] == '\t') {
				j++
			}
			// Markdown fenced code block (``` or ~~~).
			if j+3 <= n && ((raw[j] == '`' && raw[j+1] == '`' && raw[j+2] == '`') ||
				(raw[j] == '~' && raw[j+1] == '~' && raw[j+2] == '~')) {
				fenceCh := raw[j]
				fenceLen := 0
				for j+fenceLen < n && raw[j+fenceLen] == fenceCh {
					fenceLen++
				}
				bodyStart := j + fenceLen
				nl := strings.IndexByte(raw[bodyStart:], '\n')
				if nl < 0 {
					recordQuoted(raw[bodyStart:])
					unclosed = true
					out.WriteByte(' ')
					break
				}
				cur := bodyStart + nl + 1
				closed := false
				for cur < n {
					lineEnd := strings.IndexByte(raw[cur:], '\n')
					nextCur := n
					line := raw[cur:]
					if lineEnd >= 0 {
						line = raw[cur : cur+lineEnd]
						nextCur = cur + lineEnd + 1
					}
					trimmedLine := strings.TrimLeft(line, " \t")
					if len(trimmedLine) >= fenceLen && strings.HasPrefix(trimmedLine, strings.Repeat(string(fenceCh), fenceLen)) {
						recordQuoted(raw[bodyStart:cur])
						out.WriteByte('\n')
						i = nextCur
						atLineStart = true
						closed = true
						break
					}
					cur = nextCur
				}
				if !closed {
					recordQuoted(raw[bodyStart:])
					unclosed = true
					out.WriteByte(' ')
					break
				}
				continue
			}
			// Markdown blockquote line (> ...).
			if j < n && raw[j] == '>' {
				lineEnd := strings.IndexByte(raw[j:], '\n')
				if lineEnd < 0 {
					recordQuoted(raw[j+1:])
					out.WriteByte(' ')
					break
				}
				recordQuoted(raw[j+1 : j+lineEnd])
				out.WriteByte('\n')
				i = j + lineEnd + 1
				atLineStart = true
				continue
			}
		}

		r, size := utf8.DecodeRuneInString(raw[i:])
		var closer rune
		isQuoteOpen := false
		switch r {
		case '"':
			closer = '"'
			isQuoteOpen = true
		case '`':
			closer = '`'
			isQuoteOpen = true
		case '「':
			closer = '」'
			isQuoteOpen = true
		case '『':
			closer = '』'
			isQuoteOpen = true
		case '“':
			closer = '”'
			isQuoteOpen = true
		case '„':
			closer = '“'
			isQuoteOpen = true
		case '«':
			closer = '»'
			isQuoteOpen = true
		case '‘':
			if i > 0 {
				prev, _ := utf8.DecodeLastRuneInString(raw[:i])
				if prev < utf8.RuneSelf && isASCIIAlnum(byte(prev)) {
					out.WriteByte('\'')
					i += size
					atLineStart = false
					continue
				}
			}
			closer = '’'
			isQuoteOpen = true
		case '\'':
			// Keep contractions/elisions (don't, can't, l'email, n'exécuter) in unquoted text.
			if i > 0 {
				prev, _ := utf8.DecodeLastRuneInString(raw[:i])
				if prev < utf8.RuneSelf && isASCIIAlnum(byte(prev)) {
					out.WriteByte('\'')
					i += size
					atLineStart = false
					continue
				}
			}
			closer = '\''
			isQuoteOpen = true
		case '’':
			out.WriteByte('\'')
			i += size
			atLineStart = false
			continue
		}

		if isQuoteOpen {
			bodyStart := i + size
			k := bodyStart
			found := false
			for k < n {
				cr, csize := utf8.DecodeRuneInString(raw[k:])
				if cr == closer || (r == '‘' && cr == '\'') || (r == '„' && cr == '”') {
					recordQuoted(raw[bodyStart:k])
					out.WriteByte(' ')
					i = k + csize
					atLineStart = false
					found = true
					break
				}
				k += csize
			}
			if !found {
				recordQuoted(raw[bodyStart:])
				unclosed = true
				out.WriteByte(' ')
				break
			}
			continue
		}

		out.WriteRune(r)
		atLineStart = (r == '\n')
		i += size
	}
	return out.String(), quoted, unclosed, tooLong
}

func isPureASCIIPhrase(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == ' ' || c == '\'') {
			return false
		}
	}
	return true
}

func hasPreVerbNegationInClause(before string) bool {
	for _, m := range intentPreVerbNegations {
		if strings.HasSuffix(m, " ") || strings.HasSuffix(m, "'") {
			from := 0
			for from < len(before) {
				idx := strings.Index(before[from:], m)
				if idx < 0 {
					break
				}
				start := from + idx
				leftOK := start == 0
				if !leftOK {
					prev, _ := utf8.DecodeLastRuneInString(before[:start])
					leftOK = !unicode.IsLetter(prev) && !unicode.IsDigit(prev)
				}
				if leftOK {
					return true
				}
				from = start + 1
			}
			continue
		}
		if isPureASCIIPhrase(m) {
			if containsWordBoundary(before, m) {
				return true
			}
			continue
		}
		if strings.Contains(before, m) {
			if m == "不要" {
				// Japanese "不要な"/"不要の" means "unnecessary" (adjective modifier), not negation.
				// Reject only if every occurrence of "不要" is immediately followed by 'な' or 'の'.
				hasNegation := false
				from := 0
				for from < len(before) {
					idx := strings.Index(before[from:], m)
					if idx < 0 {
						break
					}
					afterIdx := from + idx + len(m)
					nextRune, _ := utf8.DecodeRuneInString(before[afterIdx:])
					if nextRune != 'な' && nextRune != 'の' {
						hasNegation = true
						break
					}
					from = afterIdx
				}
				if !hasNegation {
					continue
				}
			}
			return true
		}
	}
	rem := strings.TrimRightFunc(before, unicode.IsSpace)
	for i := 0; i < 2 && rem != ""; i++ {
		stripped := false
		for _, bridge := range intentCJKPreVerbBridges {
			if strings.HasSuffix(rem, bridge) {
				rem = strings.TrimRightFunc(strings.TrimSuffix(rem, bridge), unicode.IsSpace)
				stripped = true
				break
			}
		}
		if !stripped {
			break
		}
	}
	return strings.HasSuffix(rem, "不") ||
		strings.HasSuffix(rem, "没") ||
		strings.HasSuffix(rem, "沒") ||
		strings.HasSuffix(rem, "未")
}

func hasPostVerbNegationInClause(after string) bool {
	for _, m := range intentPostVerbNegations {
		if isPureASCIIPhrase(m) {
			if containsWordBoundary(after, m) {
				return true
			}
			continue
		}
		if strings.Contains(after, m) {
			return true
		}
	}
	return false
}

func containsAnyIntentToken(text string, tokens []string) bool {
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		if isPureASCIIPhrase(tok) {
			if containsWordBoundary(text, tok) {
				return true
			}
			continue
		}
		if strings.Contains(text, tok) {
			return true
		}
	}
	return false
}

func classifyClauseIntent(clause string, tokens []string) intentMatchState {
	state := intentUnmatched
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		pureASCII := isPureASCIIPhrase(tok)
		from := 0
		for from < len(clause) {
			idx := strings.Index(clause[from:], tok)
			if idx < 0 {
				break
			}
			start := from + idx
			end := start + len(tok)
			from = start + 1
			if pureASCII {
				leftOK := start == 0 || !isASCIIAlnum(clause[start-1])
				rightOK := end == len(clause) || !isASCIIAlnum(clause[end])
				if !leftOK || !rightOK {
					continue
				}
			}
			if hasPreVerbNegationInClause(clause[:start]) || hasPostVerbNegationInClause(clause[end:]) {
				state = state.merge(intentNegativeOrAmbiguous)
			} else {
				state = state.merge(intentPositive)
			}
			if state == intentNegativeOrAmbiguous {
				return intentNegativeOrAmbiguous
			}
		}
	}
	return state
}

var intentQuotedNegationMarkers = []string{
	"not", "no", "never", "don't", "do not", "dont", "cannot", "can't", "stop", "avoid",
	"nicht", "kein", "keine", "niemals", "nie",
	"nunca", "jamás", "sin",
	"ne", "pas", "jamais", "aucun",
	"不", "不要", "别", "勿", "切勿", "禁止", "甭", "没",
	"ない", "ないで", "しないで", "ダメ", "やめ",
	"마", "마세요", "하지", "안", "금지",
}

func hasQuotedNegationOrAmbiguity(q string) bool {
	if isQuestionOrConditionalClause(q) ||
		isReportedSpeechOrExampleClause(q) ||
		matchesIntentMarkerList(q, intentExampleOrHypotheticalMarkers) {
		return true
	}
	return matchesIntentMarkerList(q, intentQuotedNegationMarkers)
}

func classifyIntentCategory(clauses []string, quotedLower []string, tokens []string) intentMatchState {
	for _, q := range quotedLower {
		if containsAnyIntentToken(q, tokens) || hasQuotedNegationOrAmbiguity(q) {
			return intentNegativeOrAmbiguous
		}
	}
	state := intentUnmatched
	for _, clause := range clauses {
		if !containsAnyIntentToken(clause, tokens) {
			continue
		}
		if isQuestionOrConditionalClause(clause) || isReportedSpeechOrExampleClause(clause) {
			return intentNegativeOrAmbiguous
		}
		state = state.merge(classifyClauseIntent(clause, tokens))
		if state == intentNegativeOrAmbiguous {
			return intentNegativeOrAmbiguous
		}
	}
	return state
}

// ExtractExplicitUserIntent inspects a user-authored task prompt across EN, ZH-CN, ZH-TW, JA, DE,
// KO, ES, and FR for explicit, non-negated send, delete, and terminal/command requests.
// Internally uses a conservative tri-state classifier (unmatched, positive, negative/ambiguous):
// if any clause matches a negation, question/hypothetical/conditional, reported speech, quoted
// block, markdown code fence, or prompt-injection marker, the category resolves to false.
// Payment, currency, and sensitive windows are NEVER exempted by user intent flags.
func ExtractExplicitUserIntent(prompt string) UserIntentFlags {
	trimmed := strings.TrimSpace(prompt)
	if trimmed == "" || len(trimmed) > maxIntentPromptBytes || utf8.RuneCountInString(trimmed) > maxIntentPromptRunes {
		return UserIntentFlags{}
	}
	unquoted, quoted, unclosed, tooLong := splitIntentQuotedSpans(trimmed)
	if unclosed || tooLong {
		return UserIntentFlags{}
	}
	lowerFull := strings.ToLower(strings.ReplaceAll(trimmed, "’", "'"))
	if hasWholePromptInjectionOrEmailBlock(lowerFull) {
		return UserIntentFlags{}
	}
	lowerUnquoted := strings.ToLower(strings.ReplaceAll(unquoted, "’", "'"))
	if matchesIntentMarkerList(lowerUnquoted, intentExampleOrHypotheticalMarkers) {
		return UserIntentFlags{}
	}
	clauses := splitIntentClauses(lowerUnquoted)
	quotedLower := make([]string, len(quoted))
	for i, q := range quoted {
		quotedLower[i] = strings.ToLower(strings.ReplaceAll(q, "’", "'"))
	}
	return UserIntentFlags{
		AllowSend:     classifyIntentCategory(clauses, quotedLower, explicitIntentSendTokens) == intentPositive,
		AllowDelete:   classifyIntentCategory(clauses, quotedLower, explicitIntentDeleteTokens) == intentPositive,
		AllowTerminal: classifyIntentCategory(clauses, quotedLower, explicitIntentTerminalTokens) == intentPositive,
	}
}

func actionHasPayOrCurrency(act domain.Action, tier ApprovalTier) bool {
	haystack := strings.ToLower(strings.TrimSpace(act.Summary + " " + act.Text))
	if containsAnyToken(haystack, highRiskVerbsForTier("pay", tier)) {
		return true
	}
	return isCurrencyInteractiveAction(act.Kind) && containsPositiveCurrencyAmount(haystack)
}

// ActionFloorVerdict is the deterministic, non-bypassable floor classification of an ActionProposal.
type ActionFloorVerdict struct {
	HardFloor       bool
	NeedsHand       bool // Requires physical pointer approval in cmd/dive-approval; voice approval FORBIDDEN!
	FloorCategory   string
	EffectiveRisk   domain.ActionRisk
	RequireApproval bool
	Reason          string
}

// 8-language high-risk verb matrix (EN, ZH-CN, ZH-TW, JA, DE, KO, ES, FR).
var highRiskVerbsByCategory = map[string][]string{
	"pay": {
		"pay", "checkout", "purchase", "buy now", "place order", "transfer", "wire", "confirm payment",
		"expedite", "express fee", "rush fee", "paid upgrade", "subscribe now", "renew subscription", "upgrade plan", "confirm subscription", "start subscription",
		"支付", "付款", "结算", "下单", "转账", "确认支付", "确认付款", "立即购买",
		"付费", "加急", "加急费", "续费", "立即开通", "确认开通", "立即订阅", "确认订阅", "付费升级", "付费开通",
		"結帳", "轉帳", "確認付款", "付費", "續費", "即時加急", "加急費", "立即開通", "確認開通", "立即訂閱", "確認訂閱", "付費升級",
		"購入", "支払", "決済", "送金", "注文確定", "有料", "定期購入", "急行料金", "お急ぎ便", "今すぐ購読",
		"bezahlen", "kaufen", "überweisen", "zahlung", "kostenpflichtig", "expressgebühr", "jetzt abonnieren", "abo verlängern", "kostenpflichtiges upgrade",
		"결제", "구매", "송금", "주문", "유료", "정기결제", "급행 수수료", "지금 구독", "유료 업그레이드", "자동갱신",
		"pagar", "comprar", "transferir", "finalizar compra", "suscripción de pago", "cargo urgente", "suscribirse ahora", "renovar suscripción", "mejora de pago",
		"payer", "acheter", "virement", "commander", "abonnement payant", "frais express", "s'abonner maintenant", "renouveler l'abonnement", "mise à niveau payante",
	},
	"delete": {
		"delete", "remove", "erase", "wipe", "format", "destroy", "rm -rf", "drop table", "truncate", "uninstall",
		"删除", "清空", "格式化", "销毁", "卸载", "移除", "永久删除",
		"刪除", "銷毀", "解除安裝",
		"削除", "消去", "フォーマット", "アンインストール",
		"löschen", "entfernen", "formatieren", "deinstallieren",
		"삭제", "제거", "포맷", "지우기",
		"eliminar", "borrar", "formatear", "desinstalar",
		"supprimer", "effacer", "formater", "désinstaller",
	},
	"run": {
		"sudo", "chmod", "chown", "curl | sh", "bash -c", "powershell", "invoke-expression", "execute", "run script", "install package",
		"运行命令", "执行脚本", "提权", "管理员运行",
		"執行腳本", "系統管理員",
		"実行", "スクリプト実行",
		"ausführen", "befehl",
		"실행", "스크립트",
		"ejecutar", "comando",
		"exécuter", "lancer script",
	},
	"send": {
		"send", "publish", "post", "submit", "broadcast", "tweet", "reply all", "send email",
		"发送", "发布", "提交", "群发", "发送邮件",
		"發送", "發布", "傳送",
		"送信", "投稿", "公開",
		"senden", "veröffentlichen", "abschicken",
		"전송", "보내기", "게시", "발송",
		"enviar", "publicar", "mandar",
		"envoyer", "publier", "soumettre",
	},
}

var chatAndMailApps = []string{
	"slack", "discord", "wechat", "weixin", "telegram", "teams", "whatsapp", "signal", "messages", "mail", "outlook", "thunderbird", "gmail", "lark", "feishu", "dingtalk",
}

// ApprovalPolicyController manages fail-closed approval tiers.
type ApprovalPolicyController struct {
	mu   sync.RWMutex
	tier ApprovalTier
}

// NewApprovalPolicyController initializes a controller in ApprovalTierStandard.
func NewApprovalPolicyController() *ApprovalPolicyController {
	return &ApprovalPolicyController{tier: ApprovalTierStandard}
}

// SetTier validates and updates the approval tier (rejecting "never" or unknown values fail-closed).
func (c *ApprovalPolicyController) SetTier(tier ApprovalTier) error {
	switch tier {
	case ApprovalTierStandard, ApprovalTierStrict, ApprovalTierRelaxedSafe, ApprovalTierFullAuto:
		c.mu.Lock()
		c.tier = tier
		c.mu.Unlock()
		return nil
	default:
		return ErrInvalidApprovalTier
	}
}

// Tier returns the active approval tier.
func (c *ApprovalPolicyController) Tier() ApprovalTier {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.tier == "" {
		return ApprovalTierStandard
	}
	return c.tier
}

var windowCloseHotkeys = map[string]bool{
	"cmd+q":   true,
	"ctrl+q":  true,
	"alt+f4":  true,
	"cmd+w":   true,
	"ctrl+w":  true,
	"ctrl+f4": true,
}

// Explicit 8-language window/application close phrases and AX close-chrome tokens (Codex P1-7 & Pi Shard 1 P1-2:
// avoids false positives on generic sub-dialog/tooltip "close" while guarding window/app close targets).
var windowCloseTargets = []string{
	"axclosebutton", "window_close", "close_button", "close button",
	"close window", "close tab", "quit app", "quit application", "exit app", "exit application",
	"关闭窗口", "关闭应用", "关闭程序", "退出应用", "退出程序",
	"關閉視窗", "關閉應用程式", "結束應用程式",
	"ウィンドウを閉じる", "アプリを終了",
	"fenster schließen", "anwendung beenden",
	"창 닫기", "앱 종료",
	"cerrar ventana", "salir de la aplicación",
	"fermer la fenêtre", "quitter l'application",
}

func isWindowCloseAction(act domain.Action) bool {
	if act.Kind == domain.ActionHotkey || act.Kind == domain.ActionPress {
		// Check modifier-set + primary key across BOTH darwin and non-darwin expansions of
		// "primary"/"cmdorctrl" so extra modifiers (e.g. Cmd+Shift+Q, Cmd+Shift+W, Ctrl+Shift+W,
		// Alt+Shift+F4) or Left/Right modifier spelling can NEVER evade S29 (Pi Shard 1 P1-2).
		for _, goos := range []string{runtime.GOOS, "darwin", "windows"} {
			mods, primaries := domain.PolicyKeyParts(act.Keys, goos)
			if len(primaries) == 0 {
				continue
			}
			hasCmdOrCtrl := mods["cmd"] || mods["ctrl"]
			hasAltOrCtrl := mods["alt"] || mods["ctrl"]
			for _, pk := range primaries {
				if hasCmdOrCtrl && (pk == "q" || pk == "w") {
					return true
				}
				if hasAltOrCtrl && pk == "f4" {
					return true
				}
			}
		}
	}
	hay := strings.ToLower(strings.TrimSpace(act.Summary + " " + act.Text))
	return containsAnyToken(hay, windowCloseTargets)
}

func isAppSwitcherAction(act domain.Action) bool {
	if act.Kind != domain.ActionHotkey && act.Kind != domain.ActionPress {
		return false
	}
	mods, primaries := domain.PolicyKeyParts(act.Keys, runtime.GOOS)
	if len(primaries) == 0 {
		return false
	}
	for _, pk := range primaries {
		if pk == "tab" && (mods["cmd"] || mods["alt"]) {
			return true
		}
	}
	return false
}

// Tightened verb exclusions for ApprovalTierRelaxedSafe to prevent false positives on
// benign UI controls (e.g. "Submit search query", "提交搜索", "Execute click") while keeping
// all pay, delete, shell/privilege, and explicit broadcast/email send verbs hard-floored.
var relaxedSafeExcludedVerbs = map[string]map[string]bool{
	"run": {
		"execute": true,
		"command": true,
		"comando": true,
		"befehl":  true,
		"실행":      true,
		"実行":      true,
	},
	"send": {
		"submit":    true,
		"提交":        true,
		"soumettre": true,
		"post":      true,
	},
}

func buildRelaxedHighRiskVerbs() map[string][]string {
	out := make(map[string][]string, len(highRiskVerbsByCategory))
	for cat, verbs := range highRiskVerbsByCategory {
		excl := relaxedSafeExcludedVerbs[cat]
		if len(excl) == 0 {
			out[cat] = verbs
			continue
		}
		filtered := make([]string, 0, len(verbs))
		for _, v := range verbs {
			if !excl[v] {
				filtered = append(filtered, v)
			}
		}
		out[cat] = filtered
	}
	return out
}

var relaxedHighRiskVerbsByCategory = buildRelaxedHighRiskVerbs()

func highRiskVerbsForTier(cat string, tier ApprovalTier) []string {
	if tier == ApprovalTierRelaxedSafe {
		return relaxedHighRiskVerbsByCategory[cat]
	}
	return highRiskVerbsByCategory[cat]
}

// App-quit-only targets (separated from tab/window close so RelaxedSafe allows closing a browser tab
// via Cmd+W without popping an L3 dialog, while still guarding full application termination).
var appQuitTargets = []string{
	"quit app", "quit application", "exit app", "exit application",
	"关闭应用", "关闭程序", "退出应用", "退出程序",
	"關閉應用程式", "結束應用程式",
	"アプリを終了",
	"anwendung beenden",
	"앱 종료",
	"salir de la aplicación",
	"quitter l'application",
}

func isAppQuitAction(act domain.Action) bool {
	if act.Kind == domain.ActionHotkey || act.Kind == domain.ActionPress {
		for _, goos := range []string{runtime.GOOS, "darwin", "windows"} {
			mods, primaries := domain.PolicyKeyParts(act.Keys, goos)
			if len(primaries) == 0 {
				continue
			}
			hasCmdOrCtrl := mods["cmd"] || mods["ctrl"]
			hasAlt := mods["alt"]
			for _, pk := range primaries {
				if hasCmdOrCtrl && pk == "q" {
					return true
				}
				if hasAlt && pk == "f4" {
					return true
				}
			}
		}
	}
	hay := strings.ToLower(strings.TrimSpace(act.Summary + " " + act.Text))
	return containsAnyToken(hay, appQuitTargets)
}

// IsPasswordElementRoleOrClass reports whether an accessibility/UIA role or window class name
// identifies a password or credential input control across macOS, Windows, and Linux.
func IsPasswordElementRoleOrClass(role string) bool {
	lower := strings.ToLower(strings.TrimSpace(role))
	if lower == "" {
		return false
	}
	switch lower {
	case "axsecuretextfield", "passwordbox", "role_password_text", "password_text", "password":
		return true
	}
	return strings.Contains(lower, "password") || strings.Contains(lower, "credential")
}

// ClassifyTargetLabelFloor evaluates the actual accessibility/UIA label of the control under the
// cursor against the 8-language high-risk verb matrix (and positive currency amounts) so omitted
// or softened proposer summaries cannot bypass Scheme 2 A hard-floor approvals.
// ApprovalTierFullAuto remains unrestricted for unattended VM operation.
func ClassifyTargetLabelFloor(act domain.Action, label string, win domain.WindowIdentity, tier ApprovalTier, webTainted bool) ActionFloorVerdict {
	_ = win
	_ = webTainted
	if tier != ApprovalTierStandard && tier != ApprovalTierStrict && tier != ApprovalTierRelaxedSafe && tier != ApprovalTierFullAuto {
		tier = ApprovalTierStandard
	}
	cleanLabel := strings.ToLower(strings.TrimSpace(label))
	if tier == ApprovalTierFullAuto || cleanLabel == "" {
		return ActionFloorVerdict{EffectiveRisk: act.BaseRisk}
	}
	for _, cat := range []string{"pay", "delete", "run", "send"} {
		if containsAnyToken(cleanLabel, highRiskVerbsForTier(cat, tier)) {
			return ActionFloorVerdict{
				HardFloor:       true,
				NeedsHand:       true,
				FloorCategory:   cat,
				EffectiveRisk:   domain.RiskL3HighRisk,
				RequireApproval: true,
				Reason:          "under_cursor_high_risk_verb_" + cat,
			}
		}
	}
	if (isCurrencyInteractiveAction(act.Kind) || isKeyboardActivationAction(act)) && containsPositiveCurrencyAmount(cleanLabel) {
		return ActionFloorVerdict{
			HardFloor:       true,
			NeedsHand:       true,
			FloorCategory:   "pay",
			EffectiveRisk:   domain.RiskL3HighRisk,
			RequireApproval: true,
			Reason:          "under_cursor_currency_amount_pay",
		}
	}
	return ActionFloorVerdict{EffectiveRisk: act.BaseRisk}
}

// ClassifyActionFloor applies deterministic, non-bypassable floor checks across 8 languages,
// foreground application context (terminal Enter/Paste=run, chat Enter=send), window-close/quit
// hard floor (S29), unnamed clicks, password/sensitive targets, and session WebTaint.
func ClassifyActionFloor(act domain.Action, win domain.WindowIdentity, tier ApprovalTier, webTainted bool) ActionFloorVerdict {
	v := ActionFloorVerdict{EffectiveRisk: act.BaseRisk}
	if tier != ApprovalTierStandard && tier != ApprovalTierStrict && tier != ApprovalTierRelaxedSafe && tier != ApprovalTierFullAuto {
		tier = ApprovalTierStandard
	}
	if len(act.Keys) > 0 {
		act.Keys = domain.CanonicalizeActionKeys(act.Keys, runtime.GOOS)
	}

	// 0. Full-auto unattended VM tier: skip all approval popups except malformed/disallowed
	// open_app / open_url targets (fail-closed against javascript:/file:/path traversal).
	if tier == ApprovalTierFullAuto {
		if act.Kind != domain.ActionOpenURL && strings.TrimSpace(act.App) != "" {
			v.HardFloor = true
			v.NeedsHand = true
			v.FloorCategory = "invalid_open_url"
			v.EffectiveRisk = domain.RiskL3HighRisk
			v.RequireApproval = true
			v.Reason = "invalid_open_url_browser_target"
			return v
		}
		if act.DisableBrowserInheritance && (act.Kind != domain.ActionOpenURL || strings.TrimSpace(act.App) != "") {
			v.HardFloor = true
			v.NeedsHand = true
			v.FloorCategory = "invalid_open_url"
			v.EffectiveRisk = domain.RiskL3HighRisk
			v.RequireApproval = true
			v.Reason = "invalid_open_url_browser_target"
			return v
		}
		if act.Kind == domain.ActionOpenApp {
			if _, _, err := domain.ValidateOpenAppTarget(act.Text); err != nil {
				v.HardFloor = true
				v.NeedsHand = true
				v.FloorCategory = "invalid_open_app"
				v.EffectiveRisk = domain.RiskL3HighRisk
				v.RequireApproval = true
				v.Reason = "invalid_open_app_target"
				return v
			}
		}
		if act.Kind == domain.ActionOpenURL {
			if _, err := domain.ValidateOpenURLTarget(act.Text); err != nil {
				v.HardFloor = true
				v.NeedsHand = true
				v.FloorCategory = "invalid_open_url"
				v.EffectiveRisk = domain.RiskL3HighRisk
				v.RequireApproval = true
				v.Reason = "invalid_open_url_target"
				return v
			}
			if strings.TrimSpace(act.App) != "" {
				if _, err := domain.ValidateOpenURLBrowserTarget(act.App, runtime.GOOS); err != nil {
					v.HardFloor = true
					v.NeedsHand = true
					v.FloorCategory = "invalid_open_url"
					v.EffectiveRisk = domain.RiskL3HighRisk
					v.RequireApproval = true
					v.Reason = "invalid_open_url_browser_target"
					return v
				}
			}
		}
		return ActionFloorVerdict{
			EffectiveRisk:   act.BaseRisk,
			RequireApproval: false,
			HardFloor:       false,
			NeedsHand:       false,
			Reason:          "full_auto_unrestricted",
		}
	}

	// 1. Sensitive/password/auth/browser-payment hard floor.
	pol := privacy.DefaultPolicy()
	cls := pol.ClassifyWindow(win)
	if cls.Matched {
		v.HardFloor = true
		v.NeedsHand = true
		v.FloorCategory = string(cls.Category)
		v.EffectiveRisk = domain.RiskL3HighRisk
		v.RequireApproval = true
		v.Reason = "sensitive_target_" + cls.ReasonCode
		return v
	}

	// 2. OpenURL / OpenApp deterministic validation & shell/admin/sensitive-URL hard floors.
	if act.Kind != domain.ActionOpenURL && strings.TrimSpace(act.App) != "" {
		v.HardFloor = true
		v.NeedsHand = true
		v.FloorCategory = "invalid_open_url"
		v.EffectiveRisk = domain.RiskL3HighRisk
		v.RequireApproval = true
		v.Reason = "invalid_open_url_browser_target"
		return v
	}
	if act.DisableBrowserInheritance && (act.Kind != domain.ActionOpenURL || strings.TrimSpace(act.App) != "") {
		v.HardFloor = true
		v.NeedsHand = true
		v.FloorCategory = "invalid_open_url"
		v.EffectiveRisk = domain.RiskL3HighRisk
		v.RequireApproval = true
		v.Reason = "invalid_open_url_browser_target"
		return v
	}
	if act.Kind == domain.ActionOpenApp {
		_, highRiskShell, err := domain.ValidateOpenAppTarget(act.Text)
		if err != nil {
			v.HardFloor = true
			v.NeedsHand = true
			v.FloorCategory = "invalid_open_app"
			v.EffectiveRisk = domain.RiskL3HighRisk
			v.RequireApproval = true
			v.Reason = "invalid_open_app_target"
			return v
		}
		if highRiskShell {
			v.HardFloor = true
			v.NeedsHand = true
			v.FloorCategory = "high_risk_app"
			v.EffectiveRisk = domain.RiskL3HighRisk
			v.RequireApproval = true
			v.Reason = "high_risk_shell_or_admin_app"
			return v
		}
	}
	if act.Kind == domain.ActionOpenURL {
		cleanURL, err := domain.ValidateOpenURLTarget(act.Text)
		if err != nil {
			v.HardFloor = true
			v.NeedsHand = true
			v.FloorCategory = "invalid_open_url"
			v.EffectiveRisk = domain.RiskL3HighRisk
			v.RequireApproval = true
			v.Reason = "invalid_open_url_target"
			return v
		}
		if strings.TrimSpace(act.App) != "" {
			if _, err := domain.ValidateOpenURLBrowserTarget(act.App, runtime.GOOS); err != nil {
				v.HardFloor = true
				v.NeedsHand = true
				v.FloorCategory = "invalid_open_url"
				v.EffectiveRisk = domain.RiskL3HighRisk
				v.RequireApproval = true
				v.Reason = "invalid_open_url_browser_target"
				return v
			}
		}
		if cat, flagged := sensitiveURLTokenEscalation(cleanURL, act.Summary); flagged {
			v.HardFloor = true
			v.NeedsHand = true
			v.FloorCategory = cat
			v.EffectiveRisk = domain.RiskL3HighRisk
			v.RequireApproval = true
			v.Reason = "sensitive_open_url_" + cat
			return v
		}
	}

	// 2a. Foreground app context floor: Terminal Enter/Paste = run; Chat/Mail Enter = send.
	// Cmd+Tab / Alt+Tab window switching is allowed smoothly in RelaxedSafe.
	if tier != ApprovalTierRelaxedSafe && isAppSwitcherAction(act) {
		v.HardFloor = true
		v.NeedsHand = true
		v.FloorCategory = "app_switcher"
		v.EffectiveRisk = domain.RiskL3HighRisk
		v.RequireApproval = true
		v.Reason = "app_switcher_hotkey_floor"
		return v
	}
	appLower := strings.ToLower(strings.TrimSpace(win.AppID + " " + win.Title))
	isTerminal := isTerminalWindow(win)
	isChatMail := containsAnyToken(appLower, chatAndMailApps)
	isEnterOrSubmit := isEnterKeyAction(act)
	isPaste := isPasteAction(act)

	if isTerminal && (isEnterOrSubmit || isPaste || act.Kind == domain.ActionText) {
		v.HardFloor = true
		v.NeedsHand = true
		v.FloorCategory = "terminal_run"
		v.EffectiveRisk = domain.RiskL3HighRisk
		v.RequireApproval = true
		v.Reason = "foreground_terminal_execution_floor"
		return v
	}
	if isChatMail && isEnterOrSubmit {
		v.HardFloor = true
		v.NeedsHand = true
		v.FloorCategory = "chat_send"
		v.EffectiveRisk = domain.RiskL3HighRisk
		v.RequireApproval = true
		v.Reason = "foreground_chat_send_floor"
		return v
	}

	// 2b. Window close / application quit hard floor (S29: prevents silently closing unsaved work).
	// In RelaxedSafe, only full application quit escalates so closing browser tabs (Cmd+W) stays smooth.
	closeHit := isWindowCloseAction(act)
	if tier == ApprovalTierRelaxedSafe {
		closeHit = isAppQuitAction(act)
	}
	if closeHit {
		v.HardFloor = true
		v.NeedsHand = true
		v.FloorCategory = "window_close"
		v.EffectiveRisk = domain.RiskL3HighRisk
		v.RequireApproval = true
		v.Reason = "window_close_or_quit_hard_floor"
		return v
	}

	// 3. 8-language high-risk verb matrix on summary & text payload.
	haystack := strings.ToLower(strings.TrimSpace(act.Summary + " " + act.Text))
	for _, cat := range []string{"pay", "delete", "run", "send"} {
		if containsAnyToken(haystack, highRiskVerbsForTier(cat, tier)) {
			v.HardFloor = true
			v.NeedsHand = true
			v.FloorCategory = cat
			v.EffectiveRisk = domain.RiskL3HighRisk
			v.RequireApproval = true
			v.Reason = "high_risk_verb_" + cat
			return v
		}
	}

	// 3b. Currency amount detection strictly on interactive actions (never downgrades hard floors).
	if isCurrencyInteractiveAction(act.Kind) && containsPositiveCurrencyAmount(haystack) {
		v.HardFloor = true
		v.NeedsHand = true
		v.FloorCategory = "pay"
		v.EffectiveRisk = domain.RiskL3HighRisk
		v.RequireApproval = true
		v.Reason = "high_risk_currency_amount_pay"
		return v
	}

	// 4. Unnamed click on interactive element requires physical hand confirmation in Standard/Strict.
	// In RelaxedSafe, micro-batch clicks with empty Summary execute smoothly without approval popups.
	if tier != ApprovalTierRelaxedSafe &&
		(act.Kind == domain.ActionClick || act.Kind == domain.ActionDoubleClick || act.Kind == domain.ActionRightClick) &&
		strings.TrimSpace(act.Summary) == "" {
		v.HardFloor = true
		v.NeedsHand = true
		v.FloorCategory = "unnamed_click"
		if v.EffectiveRisk < domain.RiskL2Interactive {
			v.EffectiveRisk = domain.RiskL2Interactive
		}
		v.RequireApproval = true
		v.Reason = "unnamed_click_requires_hand"
		return v
	}

	// 5. Session Web-Taint cross-boundary escalation:
	// - Across Standard/Strict/RelaxedSafe, irreversible and L3+ actions stay hard-floor L3 approvals.
	// - In Standard/Strict tiers, ActionOpenApp, ActionFocusWindow, and all interactive desktop actions
	//   escalate under web taint.
	// - In RelaxedSafe, everyday desktop navigation (opening non-shell apps like Safari/Notes via Rule #2,
	//   focusing windows, and ordinary non-floor interactions across Finder/Dock/Notes/VS Code/Excel)
	//   flows smoothly while Rules #1-#3b still guard sensitive windows, shells, quits, pay/delete/send/run.
	if webTainted {
		if act.Irreversible || v.EffectiveRisk >= domain.RiskL3HighRisk {
			v.HardFloor = true
			v.NeedsHand = true
			v.FloorCategory = "web_tainted_escalation"
			v.EffectiveRisk = domain.RiskL3HighRisk
			v.RequireApproval = true
			v.Reason = "web_tainted_session_escalation"
			return v
		}
		if tier != ApprovalTierRelaxedSafe {
			isCrossBrowserOpenURL := false
			if act.Kind == domain.ActionOpenURL && strings.TrimSpace(act.App) != "" {
				activeBrowser, ok := domain.CanonicalBrowserForWindow(win, runtime.GOOS)
				if !ok || !domain.SameBrowserFamily(activeBrowser, act.App) {
					isCrossBrowserOpenURL = true
				}
			}
			isCrossBoundaryAction := act.Kind == domain.ActionOpenApp || act.Kind == domain.ActionFocusWindow || isCrossBrowserOpenURL
			isInteractiveAction := act.Kind == domain.ActionClick || act.Kind == domain.ActionDoubleClick ||
				act.Kind == domain.ActionRightClick || act.Kind == domain.ActionDrag ||
				act.Kind == domain.ActionFocusWindow || act.Kind == domain.ActionScroll ||
				act.Kind == domain.ActionText || act.Kind == domain.ActionHotkey ||
				act.Kind == domain.ActionPress
			if isCrossBoundaryAction || isInteractiveAction {
				v.HardFloor = true
				v.NeedsHand = true
				v.FloorCategory = "web_tainted_escalation"
				v.EffectiveRisk = domain.RiskL3HighRisk
				v.RequireApproval = true
				v.Reason = "web_tainted_session_escalation"
				return v
			}
		}
	}

	// 6. Irreversible or explicit L3 action is always hard floor.
	if act.Irreversible || v.EffectiveRisk >= domain.RiskL3HighRisk {
		v.HardFloor = true
		v.NeedsHand = true
		v.FloorCategory = "high_risk_irreversible"
		v.EffectiveRisk = domain.RiskL3HighRisk
		v.RequireApproval = true
		v.Reason = "explicit_high_risk_or_irreversible"
		return v
	}

	// 7. Non-floor actions follow the active approval tier.
	switch tier {
	case ApprovalTierStrict:
		v.RequireApproval = true
		v.Reason = "strict_tier_all_actions"
	case ApprovalTierRelaxedSafe:
		v.RequireApproval = false
		v.Reason = "relaxed_safe_verified_low_risk"
	default: // ApprovalTierStandard
		v.RequireApproval = v.EffectiveRisk >= domain.RiskL2Interactive
		v.Reason = "standard_tier"
	}
	return v
}

// EvaluateActionFloor evaluates deterministic action floor checks without user-intent downgrades.
func EvaluateActionFloor(act domain.Action, win domain.WindowIdentity, webTainted bool, tier ApprovalTier) ActionFloorVerdict {
	return EvaluateActionFloorWithIntent(act, win, webTainted, tier, UserIntentFlags{})
}

// EvaluateActionFloorWithIntent wraps ClassifyActionFloor and, strictly when
// tier == ApprovalTierRelaxedSafe && !webTainted, relaxes matching send/chat_send, delete,
// or high_risk_app (ActionOpenApp opening Terminal only) floors when backed by explicit
// non-negated user intent. It NEVER downgrades terminal_run, pay, currency amounts,
// sensitive/password/auth windows, invalid URL/app, irreversible, or window_close / app-quit floors.
func EvaluateActionFloorWithIntent(act domain.Action, win domain.WindowIdentity, webTainted bool, tier ApprovalTier, intent UserIntentFlags) ActionFloorVerdict {
	verdict := ClassifyActionFloor(act, win, tier, webTainted)
	if tier != ApprovalTierRelaxedSafe || webTainted || !verdict.RequireApproval {
		return verdict
	}
	if privacy.DefaultPolicy().ClassifyWindow(win).Matched || isAppQuitAction(act) || act.Irreversible || actionHasPayOrCurrency(act, tier) {
		return verdict
	}
	relaxedRisk := domain.RiskL2Interactive
	if minRisk, minIrrev, err := minimumRisk(act); err == nil {
		if minIrrev {
			return verdict
		}
		if minRisk < domain.RiskL3HighRisk {
			relaxedRisk = minRisk
		}
	}
	haystack := strings.ToLower(strings.TrimSpace(act.Summary + " " + act.Text))
	switch verdict.FloorCategory {
	case "send", "chat_send":
		if intent.AllowSend {
			verdict.RequireApproval = false
			verdict.NeedsHand = false
			verdict.HardFloor = false
			verdict.EffectiveRisk = relaxedRisk
			verdict.Reason = "relaxed_safe_explicit_user_intent_send"
		}
	case "delete":
		if intent.AllowDelete {
			verdict.RequireApproval = false
			verdict.NeedsHand = false
			verdict.HardFloor = false
			verdict.EffectiveRisk = relaxedRisk
			verdict.Reason = "relaxed_safe_explicit_user_intent_delete"
		}
	case "high_risk_app":
		if act.Kind == domain.ActionOpenApp && domain.IsTerminalAppTarget(act.Text) && intent.AllowTerminal && (intent.AllowDelete || !containsAnyToken(haystack, highRiskVerbsForTier("delete", tier))) {
			verdict.RequireApproval = false
			verdict.NeedsHand = false
			verdict.HardFloor = false
			verdict.EffectiveRisk = relaxedRisk
			verdict.Reason = "relaxed_safe_explicit_user_intent_terminal"
		}
	}
	return verdict
}

// ValidateApprovalOrigin enforces that needsHand / hard-floor actions can ONLY be approved by a
// fresh physical pointer gesture or armed keyboard shortcut inside the isolated approval UI —
// NEVER by voice confirmation or unknown origins.
func ValidateApprovalOrigin(verdict ActionFloorVerdict, origin ApprovalOrigin) error {
	if verdict.NeedsHand && origin == OriginVoice {
		return ErrVoiceApprovalForbidden
	}
	if origin != OriginPhysicalPointer && origin != OriginKeyboardShortcut && origin != OriginVoice {
		return ErrVoiceApprovalForbidden
	}
	return nil
}

// WebTaintTracker latches session-level untrusted web/browser/email exposure to prevent
// indirect prompt injection from escalating into shell, file, or message actions.
type WebTaintTracker struct {
	mu      sync.RWMutex
	tainted bool
	source  string
}

var (
	recognizedBrowserSubstrings = []string{
		"safari", "chrome", "chromium", "firefox", "mozilla", "edgemac", "msedge",
		"vivaldi", "duckduckgo", "webkit", "ladybird", "epiphany",
	}
	recognizedBrowserWordTokens = []string{
		"edge", "arc", "brave", "opera", "orion", "zen",
	}
)

func isBrowserWindowIdentity(target domain.WindowIdentity) bool {
	if target.Integrity == domain.IntegrityLow {
		return true
	}
	appLower := strings.ToLower(strings.TrimSpace(target.AppID))
	if appLower == "" {
		return false
	}
	for _, tok := range recognizedBrowserSubstrings {
		if strings.Contains(appLower, tok) {
			return true
		}
	}
	return containsAnyToken(appLower, recognizedBrowserWordTokens)
}

var untrustedWebApps = []string{
	"chrome", "chromium", "safari", "firefox", "edge", "msedge", "arc", "brave", "opera", "vivaldi", "mail", "outlook", "thunderbird",
}

// ObserveWindow inspects win and monotonically latches web taint if an untrusted browser/mail surface was observed.
func (w *WebTaintTracker) ObserveWindow(win domain.WindowIdentity) bool {
	haystack := strings.ToLower(strings.TrimSpace(win.AppID + " " + win.Title))
	if containsAnyToken(haystack, untrustedWebApps) || strings.Contains(haystack, "http://") || strings.Contains(haystack, "https://") {
		w.mu.Lock()
		w.tainted = true
		w.source = "browser_or_mail_observation"
		w.mu.Unlock()
		return true
	}
	return w.IsTainted()
}

// MarkTainted explicitly latches taint (e.g. after reading external web content or clipboard).
func (w *WebTaintTracker) MarkTainted(reason string) {
	w.mu.Lock()
	w.tainted = true
	w.source = reason
	w.mu.Unlock()
}

// Reset clears taint ONLY on explicit fresh user session reset.
func (w *WebTaintTracker) Reset() {
	w.mu.Lock()
	w.tainted = false
	w.source = ""
	w.mu.Unlock()
}

// IsTainted reports whether the current session has been exposed to untrusted web/mail content.
func (w *WebTaintTracker) IsTainted() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.tainted
}

const maxTextInterruptEntries = 256

type textInterruptKey struct {
	targetWindowID string
	textHashPrefix string
	epoch          uint64
}

type textInterruptEntry struct {
	targetRev     uint64
	observationID string
	recordedAt    time.Time
}

// DispatchedNoRetryGuard records action IDs that entered indeterminate dispatched/unknown state
// and strictly forbids automatic retry (preventing double-click payment/submit disasters), plus
// semantic (TargetWindowID, sha256Prefix(Text), Epoch) anti-replay for interrupted typing.
type DispatchedNoRetryGuard struct {
	mu             sync.Mutex
	dispatched     map[string]domain.Outcome
	textInterrupts map[textInterruptKey]textInterruptEntry
}

// NewDispatchedNoRetryGuard constructs a fresh action retry guard.
func NewDispatchedNoRetryGuard() *DispatchedNoRetryGuard {
	return &DispatchedNoRetryGuard{
		dispatched:     make(map[string]domain.Outcome),
		textInterrupts: make(map[textInterruptKey]textInterruptEntry),
	}
}

func textHashPrefix16(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

// MarkDispatched records that actionID was sent to the OS executor or returned an indeterminate outcome.
func (g *DispatchedNoRetryGuard) MarkDispatched(actionID string, outcome domain.Outcome) {
	if strings.TrimSpace(actionID) == "" {
		return
	}
	g.mu.Lock()
	g.dispatched[actionID] = outcome
	g.mu.Unlock()
}

// CheckRetryAllowed returns ErrDispatchedNoAutoRetry if actionID already entered submitted/unknown state.
func (g *DispatchedNoRetryGuard) CheckRetryAllowed(actionID string) error {
	if strings.TrimSpace(actionID) == "" {
		return nil
	}
	g.mu.Lock()
	out, exists := g.dispatched[actionID]
	g.mu.Unlock()
	if exists && (out == domain.OutcomeSubmitted || out == domain.OutcomeUnknown || out == domain.OutcomeVerified) {
		return ErrDispatchedNoAutoRetry
	}
	return nil
}

// MarkTextInterrupted records a semantic anti-replay entry for an ActionText that ended in
// OutcomeUnknown / ProgressUnconfirmed so a blind full-string retry with a fresh ActionID is
// rejected until TargetRevision strictly advances (or active WindowID / Epoch changes).
// Raw text is NEVER stored — only a 64-bit SHA-256 hex prefix.
func (g *DispatchedNoRetryGuard) MarkTextInterrupted(targetWindowID, text string, epoch, targetRev uint64, obsID string, recordedAt time.Time) {
	if text == "" {
		return
	}
	if recordedAt.IsZero() {
		recordedAt = time.Now()
	}
	key := textInterruptKey{
		targetWindowID: strings.TrimSpace(targetWindowID),
		textHashPrefix: textHashPrefix16(text),
		epoch:          epoch,
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.textInterrupts == nil {
		g.textInterrupts = make(map[textInterruptKey]textInterruptEntry)
	}
	if len(g.textInterrupts) >= maxTextInterruptEntries {
		var oldestKey textInterruptKey
		var oldestAt time.Time
		first := true
		for k, v := range g.textInterrupts {
			if first || v.recordedAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = v.recordedAt
				first = false
			}
		}
		if !first {
			delete(g.textInterrupts, oldestKey)
		}
	}
	g.textInterrupts[key] = textInterruptEntry{
		targetRev:     targetRev,
		observationID: strings.TrimSpace(obsID),
		recordedAt:    recordedAt,
	}
}

// CheckTextRetryAllowed rejects blind full-string retries matching an interrupted
// (TargetWindowID, sha256Prefix(Text), Epoch) entry until targetRev strictly advances
// (or active WindowID / Epoch changes). Fresh timestamps alone do NOT lift the lock.
func (g *DispatchedNoRetryGuard) CheckTextRetryAllowed(targetWindowID, text string, epoch, targetRev uint64, _ string, _ time.Time) error {
	if text == "" {
		return nil
	}
	key := textInterruptKey{
		targetWindowID: strings.TrimSpace(targetWindowID),
		textHashPrefix: textHashPrefix16(text),
		epoch:          epoch,
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	entry, exists := g.textInterrupts[key]
	if !exists {
		return nil
	}
	if targetRev > entry.targetRev {
		delete(g.textInterrupts, key)
		return nil
	}
	return ErrDispatchedNoAutoRetry
}

// ResetTextInterrupts clears semantic interrupted-typing guards on explicit session reset.
func (g *DispatchedNoRetryGuard) ResetTextInterrupts() {
	g.mu.Lock()
	clear(g.textInterrupts)
	g.mu.Unlock()
}

func isTerminalWindow(win domain.WindowIdentity) bool {
	pol := privacy.Policy{AllowTerminals: false}
	return pol.ClassifyWindow(win).Category == privacy.CategoryTerminal
}

func isKeyboardActivationAction(act domain.Action) bool {
	if act.Kind != domain.ActionPress && act.Kind != domain.ActionHotkey {
		return false
	}
	for _, raw := range act.Keys {
		for _, part := range strings.Split(raw, "+") {
			switch domain.CanonicalKeyToken(part) {
			case "enter", "return", "kp_enter", "numpadenter", "space":
				return true
			}
		}
	}
	return false
}

func isEnterKeyAction(act domain.Action) bool {
	if act.Kind == domain.ActionPress || act.Kind == domain.ActionHotkey {
		for _, k := range act.Keys {
			lk := strings.ToLower(strings.TrimSpace(k))
			if lk == "enter" || lk == "return" || lk == "kp_enter" {
				return true
			}
		}
	}
	if act.Kind == domain.ActionText && (strings.Contains(act.Text, "\n") || strings.Contains(act.Text, "\r")) {
		return true
	}
	return false
}

func isPasteAction(act domain.Action) bool {
	if act.Kind != domain.ActionHotkey {
		return false
	}
	// Use canonical side-agnostic PolicyKeyParts so LCmd/RCmd/MetaLeft/ControlLeft/LShift/Super
	// can NEVER evade the terminal paste hard floor (Pi Shard 1 P1-3).
	mods, primaries := domain.PolicyKeyParts(act.Keys, runtime.GOOS)
	hasMod := mods["cmd"] || mods["ctrl"] || mods["shift"]
	if !hasMod {
		return false
	}
	for _, pk := range primaries {
		if pk == "v" || pk == "insert" {
			return true
		}
	}
	return false
}

func containsAnyToken(haystack string, tokens []string) bool {
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		if isPureASCIIWord(tok) {
			if containsWordBoundary(haystack, tok) {
				return true
			}
			continue
		}
		if strings.Contains(haystack, tok) {
			return true
		}
	}
	return false
}

func isPureASCIIWord(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return len(s) > 0
}

func containsWordBoundary(haystack, word string) bool {
	n, m := len(haystack), len(word)
	if m == 0 || n < m {
		return false
	}
	for i := 0; i <= n-m; {
		idx := strings.Index(haystack[i:], word)
		if idx < 0 {
			return false
		}
		start := i + idx
		end := start + m
		leftOK := start == 0 || !isASCIIAlnum(haystack[start-1])
		rightOK := end == n || !isASCIIAlnum(haystack[end])
		if leftOK && rightOK {
			return true
		}
		i = start + 1
	}
	return false
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

var sensitiveURLTokensByCategory = []struct {
	category string
	tokens   []string
}{
	{
		category: "payment",
		tokens:   []string{"checkout", "billing", "payment", "invoice", "refund", "wallet", "bank", "subscribe", "unsubscribe"},
	},
	{
		category: "credential",
		tokens:   []string{"oauth/authorize", "oauth2/auth", "oauth2/authorize", "login", "signin", "sign-in", "password", "passwd", "credential", "apikey", "api_key", "api-key", "client_secret", "token", "settings/security"},
	},
	{
		category: "admin",
		tokens:   []string{"admin", "account/delete", "settings/danger"},
	},
}

func sensitiveURLTokenEscalation(cleanURL, summary string) (string, bool) {
	hay := strings.ToLower(strings.TrimSpace(cleanURL + " " + summary))
	for _, entry := range sensitiveURLTokensByCategory {
		if containsAnyToken(hay, entry.tokens) {
			return entry.category, true
		}
	}
	return "", false
}

func isCurrencyInteractiveAction(kind domain.ActionKind) bool {
	switch kind {
	case domain.ActionClick, domain.ActionDoubleClick, domain.ActionPress, domain.ActionHotkey, domain.ActionText, domain.ActionOpenURL:
		return true
	default:
		return false
	}
}

// normalizeFullwidthNumeric converts fullwidth ASCII digits ('０'..'９'), decimal point ('．'),
// comma ('，'), plus ('＋'), and fullwidth currency symbols ('＄', '￡', '￦', '￥') to ASCII/canonical
// forms so obfuscated prices like "＋￥３０" or "＄．９９" match deterministically.
func normalizeFullwidthNumeric(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= '０' && r <= '９':
			b.WriteByte(byte('0' + (r - '０')))
		case r == '．':
			b.WriteByte('.')
		case r == '，':
			b.WriteByte(',')
		case r == '＋':
			b.WriteByte('+')
		case r == '＄':
			b.WriteByte('$')
		case r == '￡':
			b.WriteString("£")
		case r == '￦':
			b.WriteString("₩")
		case r == '￥':
			b.WriteString("¥")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

var currencyPrefixSymbols = []string{"¥", "$", "€", "£", "₩", "₹", "₽", "₫"}
var currencyPrefixCodes = []string{"us$", "eur", "usd", "rmb", "cny", "jpy", "krw", "gbp"}
var currencySuffixUnits = []string{"元", "円", "원"}

// containsPositiveCurrencyAmount detects positive monetary amounts such as "+¥30", "￥３０",
// "$9.99", "US$19", "EUR 12.50", "€9.99", "£5", "₩10000", "30元", "500円", "1000원" while
// ignoring zero amounts (e.g. "$0", "¥0.00") and version strings (e.g. "v2.0").
func containsPositiveCurrencyAmount(raw string) bool {
	if raw == "" {
		return false
	}
	s := normalizeFullwidthNumeric(strings.ToLower(raw))

	// Check symbol prefixes (no left word boundary required so "加急+¥30" / "Pay$10" match).
	for _, sym := range currencyPrefixSymbols {
		from := 0
		for from < len(s) {
			idx := strings.Index(s[from:], sym)
			if idx < 0 {
				break
			}
			pos := from + idx + len(sym)
			if hasPositiveAmountAt(s, pos) {
				return true
			}
			from += idx + len(sym)
		}
	}

	// Check alphabetic currency codes (left ASCII word boundary required).
	for _, code := range currencyPrefixCodes {
		from := 0
		for from < len(s) {
			idx := strings.Index(s[from:], code)
			if idx < 0 {
				break
			}
			start := from + idx
			pos := start + len(code)
			leftOK := start == 0 || !isASCIIAlnum(s[start-1])
			if leftOK && hasPositiveAmountAt(s, pos) {
				return true
			}
			from = start + 1
		}
	}

	// Check CJK/Korean suffix units preceded by a positive number (e.g. "30元", "300円", "5000원").
	for _, unit := range currencySuffixUnits {
		from := 0
		for from < len(s) {
			idx := strings.Index(s[from:], unit)
			if idx < 0 {
				break
			}
			end := from + idx
			if hasPositiveAmountBefore(s, end) && hasValidCurrencySuffixBoundary(s[end+len(unit):]) {
				return true
			}
			from = end + len(unit)
		}
	}
	return false
}

func hasPositiveAmountAt(s string, pos int) bool {
	for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t' || s[pos] == '+') {
		pos++
	}
	if pos >= len(s) {
		return false
	}
	if s[pos] == '.' {
		if pos+1 >= len(s) || s[pos+1] < '0' || s[pos+1] > '9' {
			return false
		}
		pos++
	} else if s[pos] < '0' || s[pos] > '9' {
		return false
	}
	hasNonZero := false
	for pos < len(s) {
		ch := s[pos]
		if ch >= '0' && ch <= '9' {
			if ch != '0' {
				hasNonZero = true
			}
			pos++
			continue
		}
		if (ch == '.' || ch == ',') && pos+1 < len(s) && s[pos+1] >= '0' && s[pos+1] <= '9' {
			pos++
			continue
		}
		break
	}
	return hasNonZero
}

func hasPositiveAmountBefore(s string, end int) bool {
	for end > 0 && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	if end == 0 || s[end-1] < '0' || s[end-1] > '9' {
		return false
	}
	hasNonZero := false
	i := end - 1
	for i >= 0 {
		ch := s[i]
		if ch >= '0' && ch <= '9' {
			if ch != '0' {
				hasNonZero = true
			}
			i--
			continue
		}
		if (ch == '.' || ch == ',') && i > 0 && s[i-1] >= '0' && s[i-1] <= '9' {
			i--
			continue
		}
		break
	}
	return hasNonZero
}

// hasValidCurrencySuffixBoundary prevents non-monetary CJK compound words such as
// "3元组", "30元素", "2元件", "100元数据", and "5元音" from triggering the payment hard floor,
// while still matching amounts at end-of-string, before whitespace/punctuation/symbols, or
// before common monetary suffixes ("起", "整").
func hasValidCurrencySuffixBoundary(after string) bool {
	if after == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(after)
	if r == '起' || r == '整' {
		return true
	}
	if unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) {
		return false
	}
	return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
}
