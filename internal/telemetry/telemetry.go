package telemetry

import (
	"maps"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
)

const (
	maxTraceIDBytes    = 128
	maxStageBytes      = 64
	maxEventBytes      = 512
	maxFieldValueBytes = 256
	maxFieldsPerRecord = 16
)

// TraceContext binds every pipeline stage and log entry to an auditable causal chain.
type TraceContext struct {
	TraceID        string
	SessionID      string
	Epoch          uint64
	TurnID         string
	ObservationID  string
	ActionID       string
	PolicyRevision uint64
	Outcome        domain.Outcome
}

// StageMetric records a single millisecond latency measurement (e.g., capture_to_ready_ms,
// submit_to_first_action_ms, t0_to_t1_ms, t0_to_t2_ms).
type StageMetric struct {
	Trace      TraceContext
	Stage      string
	DurationMs float64
	Timestamp  time.Time
}

// RedactedRecord represents a sanitized structured audit event safe for diagnostic logs.
// Raw screenshots, audio buffers, API keys, session secrets, approval nonces, and passwords
// are never stored.
type RedactedRecord struct {
	Trace     TraceContext
	Event     string
	Fields    map[string]string
	Timestamp time.Time
}

var (
	// Strictly allowlisted structured audit field keys. Arbitrary raw payloads, errors,
	// headers, prompts, screenshots, and audio buffers are dropped by default.
	allowedAuditFields = map[string]struct{}{
		"control":     {},
		"outcome":     {},
		"reason_code": {},
		"provider":    {},
		"mode":        {},
		"stage":       {},
		"status":      {},
		"display_id":  {},
		"count":       {},
		"safe":        {},
		"note":        {},
	}

	telemetrySecretKeySet = map[string]struct{}{
		"api_key":         {},
		"api-key":         {},
		"apikey":          {},
		"x-api-key":       {},
		"x_api_key":       {},
		"password":        {},
		"passwd":          {},
		"secret":          {},
		"client_secret":   {},
		"client-secret":   {},
		"access_token":    {},
		"access-token":    {},
		"refresh_token":   {},
		"refresh-token":   {},
		"id_token":        {},
		"id-token":        {},
		"auth_token":      {},
		"auth-token":      {},
		"token":           {},
		"authorization":   {},
		"cookie":          {},
		"set-cookie":      {},
		"private_key":     {},
		"private-key":     {},
		"challenge_nonce": {},
		"challenge-nonce": {},
	}

	// HTTP Authorization schemes (Bearer of any length, Basic base64 credentials).
	bearerBasicRe = regexp.MustCompile(`(?i)(Bearer|Basic)(?:\s+|%20)+[A-Za-z0-9\._~+/=\-]+`)
	// Cookie headers / key-value cookie lists stopping before escaped delimiters/newlines.
	cookieHeaderRe = regexp.MustCompile(`(?i)(set-cookie|cookie)\s*[:=]\s*("[^"]*"|'[^']*'|[^\r\n\\]+)`)
	// Well-known provider token prefixes.
	wellKnownPrefixRe = regexp.MustCompile(`(?i)(sk-[a-z0-9_\-]{8,}|AIza[0-9A-Za-z_\-]{16,}|gh[pousr]_[0-9A-Za-z]{16,}|xox[baprs]-[0-9A-Za-z\-]{12,}|AKIA[0-9A-Z]{16})`)
)

type quoteKind uint8

const (
	quoteNone quoteKind = iota
	quoteDouble
	quoteSingle
	quoteUnicodeDouble
	quoteURLDouble
	quoteURLSingle
)

type quoteDelim struct {
	text    string
	kind    quoteKind
	bsCount int
	extraBS int
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func hasFoldPrefix(s, prefix string) bool {
	if len(s) < len(prefix) {
		return false
	}
	return strings.EqualFold(s[:len(prefix)], prefix)
}

func hasEscapedLeftBoundary(s string, pos int) bool {
	if pos <= 0 {
		return true
	}
	if !isWordByte(s[pos-1]) {
		return true
	}
	if pos >= 2 && s[pos-2] == '\\' {
		switch s[pos-1] {
		case 'n', 'r', 't', 'N', 'R', 'T':
			return true
		}
	}
	if pos >= 3 {
		tail3 := strings.ToLower(s[pos-3 : pos])
		switch tail3 {
		case "%22", "%27", "%20", "%3a", "%3d", "%0a", "%0d", "%09":
			return true
		}
	}
	if pos >= 6 {
		tail6 := strings.ToLower(s[pos-6 : pos])
		if tail6[0] == '\\' {
			switch tail6[1:] {
			case "u0022", "u0027", "u0020", "u003a", "u003d":
				return true
			}
		}
	}
	return false
}

func matchQuoteDelim(s string, pos int) (quoteDelim, bool) {
	if pos >= len(s) {
		return quoteDelim{}, false
	}
	bs := 0
	for pos+bs < len(s) && s[pos+bs] == '\\' {
		bs++
	}
	if pos+bs < len(s) {
		ch := s[pos+bs]
		if ch == '"' {
			return quoteDelim{text: s[pos : pos+bs+1], kind: quoteDouble, bsCount: bs}, true
		}
		if ch == '\'' {
			return quoteDelim{text: s[pos : pos+bs+1], kind: quoteSingle, bsCount: bs}, true
		}
		if bs >= 1 && hasFoldPrefix(s[pos+bs:], "u0022") {
			return quoteDelim{text: s[pos : pos+bs+5], kind: quoteUnicodeDouble, extraBS: bs - 1}, true
		}
	}
	if hasFoldPrefix(s[pos:], "%22") {
		return quoteDelim{text: s[pos : pos+3], kind: quoteURLDouble}, true
	}
	if hasFoldPrefix(s[pos:], "%27") {
		return quoteDelim{text: s[pos : pos+3], kind: quoteURLSingle}, true
	}
	return quoteDelim{}, false
}

func findClosingQuote(s string, start int, q quoteDelim) (closeStart, closeEnd int, ok bool) {
	switch q.kind {
	case quoteDouble, quoteSingle:
		qc := byte('"')
		if q.kind == quoteSingle {
			qc = '\''
		}
		k := q.bsCount
		isPowerOfTwoDepth := (k & (k + 1)) == 0
		period := 2 * (k + 1)
		for i := start; i < len(s); {
			c := s[i]
			if c == '\n' || c == '\r' {
				return i, i, false
			}
			if c == '\\' {
				bs := 0
				for i+bs < len(s) && s[i+bs] == '\\' {
					bs++
				}
				if i+bs < len(s) && s[i+bs] == qc {
					if isPowerOfTwoDepth {
						if bs == k || (bs > k && (bs-k)%period == 0) {
							return i + (bs - k), i + bs + 1, true
						}
					} else if bs == k {
						return i, i + bs + 1, true
					}
					i += bs + 1
					continue
				}
				i += bs
				continue
			}
			if c == qc && k == 0 {
				return i, i + 1, true
			}
			i++
		}
		return len(s), len(s), false

	case quoteUnicodeDouble:
		targetBS := q.extraBS + 1
		for i := start; i < len(s); {
			c := s[i]
			if c == '\n' || c == '\r' {
				return i, i, false
			}
			if c == '\\' {
				if hasFoldPrefix(s[i+1:], "u005c") && i+6 < len(s) && s[i+6] == '\\' && hasFoldPrefix(s[i+7:], "u0022") {
					i += 12
					continue
				}
				bs := 0
				for i+bs < len(s) && s[i+bs] == '\\' {
					bs++
				}
				if i+bs < len(s) && hasFoldPrefix(s[i+bs:], "u0022") {
					if bs == targetBS {
						return i, i + bs + 5, true
					}
					i += bs + 5
					continue
				}
				i += bs
				continue
			}
			i++
		}
		return len(s), len(s), false

	case quoteURLDouble, quoteURLSingle:
		tok := "%22"
		if q.kind == quoteURLSingle {
			tok = "%27"
		}
		for i := start; i < len(s); {
			c := s[i]
			if c == '\n' || c == '\r' {
				return i, i, false
			}
			if hasFoldPrefix(s[i:], tok) {
				return i, i + 3, true
			}
			i++
		}
		return len(s), len(s), false
	}
	return len(s), len(s), false
}

func skipHorizontalWS(s string, pos int) int {
	for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t') {
		pos++
	}
	return pos
}

func matchKeySep(s string, pos int) (int, bool) {
	if pos >= len(s) {
		return pos, false
	}
	if s[pos] == ':' || s[pos] == '=' {
		return pos + 1, true
	}
	if hasFoldPrefix(s[pos:], "%3a") || hasFoldPrefix(s[pos:], "%3d") {
		return pos + 3, true
	}
	return pos, false
}

func findBareValueEnd(s string, start int) int {
	i := start
	for i < len(s) {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' ||
			c == ',' || c == ';' || c == '}' || c == ']' || c == '&' ||
			c == '"' || c == '\'' || c == '\\' {
			break
		}
		if hasFoldPrefix(s[i:], "%22") || hasFoldPrefix(s[i:], "%27") {
			break
		}
		i++
	}
	return i
}

func redactKeyValueSecrets(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		// 1. Quoted key (plain JSON, escaped JSON at any depth, \u0022, %22, %27).
		if openQ, ok := matchQuoteDelim(s, i); ok {
			keyStart := i + len(openQ.text)
			if closeKeyStart, closeKeyEnd, okClose := findClosingQuote(s, keyStart, openQ); okClose {
				key := strings.ToLower(s[keyStart:closeKeyStart])
				if _, isSec := telemetrySecretKeySet[key]; isSec {
					afterKey := skipHorizontalWS(s, closeKeyEnd)
					if afterSep, okSep := matchKeySep(s, afterKey); okSep {
						valStart := skipHorizontalWS(s, afterSep)
						if valQ, okValQ := matchQuoteDelim(s, valStart); okValQ {
							innerStart := valStart + len(valQ.text)
							valCloseStart, valCloseEnd, _ := findClosingQuote(s, innerStart, valQ)
							b.WriteString(s[i:innerStart])
							b.WriteString("[REDACTED]")
							b.WriteString(s[valCloseStart:valCloseEnd])
							i = valCloseEnd
							continue
						}
						if key == "cookie" || key == "set-cookie" {
							valEnd := findCookieValueEnd(s, valStart)
							if valEnd > valStart {
								b.WriteString(s[i:valStart])
								b.WriteString("[REDACTED]")
								i = valEnd
								continue
							}
						}
						if valEnd := findBareValueEnd(s, valStart); valEnd > valStart {
							b.WriteString(s[i:valStart])
							b.WriteString("[REDACTED]")
							i = valEnd
							continue
						}
					}
				}
			}
			// Not a secret key-value pair: emit the opening quote token and keep scanning inside.
			b.WriteString(openQ.text)
			i += len(openQ.text)
			continue
		}

		// 2. Unquoted key (with clean left boundary including \n, \r, \t, \u0022, %22).
		if isWordByte(s[i]) && hasEscapedLeftBoundary(s, i) {
			j := i
			for j < n && (isWordByte(s[j]) || s[j] == '-') {
				j++
			}
			key := strings.ToLower(s[i:j])
			if _, isSec := telemetrySecretKeySet[key]; isSec {
				afterKey := skipHorizontalWS(s, j)
				if afterSep, okSep := matchKeySep(s, afterKey); okSep {
					valStart := skipHorizontalWS(s, afterSep)
					if key == "cookie" || key == "set-cookie" {
						if valQ, okValQ := matchQuoteDelim(s, valStart); okValQ {
							innerStart := valStart + len(valQ.text)
							valCloseStart, valCloseEnd, _ := findClosingQuote(s, innerStart, valQ)
							b.WriteString(s[i:innerStart])
							b.WriteString("[REDACTED]")
							b.WriteString(s[valCloseStart:valCloseEnd])
							i = valCloseEnd
							continue
						}
						if valEnd := findCookieValueEnd(s, valStart); valEnd > valStart {
							b.WriteString("[REDACTED]")
							i = valEnd
							continue
						}
					}
					if valQ, okValQ := matchQuoteDelim(s, valStart); okValQ {
						innerStart := valStart + len(valQ.text)
						valCloseStart, valCloseEnd, _ := findClosingQuote(s, innerStart, valQ)
						b.WriteString(s[i:innerStart])
						b.WriteString("[REDACTED]")
						b.WriteString(s[valCloseStart:valCloseEnd])
						i = valCloseEnd
						continue
					}
					if valStart < n && !strings.HasPrefix(s[valStart:], "[REDACTED]") {
						if key == "authorization" {
							if tokStart, okScheme := skipAuthScheme(s, valStart); okScheme {
								if valQ, okValQ := matchQuoteDelim(s, tokStart); okValQ {
									innerStart := tokStart + len(valQ.text)
									valCloseStart, valCloseEnd, _ := findClosingQuote(s, innerStart, valQ)
									b.WriteString("[REDACTED]")
									b.WriteString(s[valCloseStart:valCloseEnd])
									i = valCloseEnd
									continue
								}
								if tokEnd := findBareValueEnd(s, tokStart); tokEnd > tokStart {
									b.WriteString("[REDACTED]")
									i = tokEnd
									continue
								}
							}
						}
						if valEnd := findBareValueEnd(s, valStart); valEnd > valStart {
							b.WriteString(s[i:valStart])
							b.WriteString("[REDACTED]")
							i = valEnd
							continue
						}
					}
				}
			}
			b.WriteString(s[i:j])
			i = j
			continue
		}

		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func skipAuthScheme(s string, pos int) (int, bool) {
	rest := s[pos:]
	var schemeLen int
	if hasFoldPrefix(rest, "bearer") {
		schemeLen = 6
	} else if hasFoldPrefix(rest, "basic") {
		schemeLen = 5
	} else {
		return pos, false
	}
	j := pos + schemeLen
	sawSpace := false
	for j < len(s) {
		if s[j] == ' ' || s[j] == '\t' {
			sawSpace = true
			j++
			continue
		}
		if hasFoldPrefix(s[j:], "%20") {
			sawSpace = true
			j += 3
			continue
		}
		break
	}
	if !sawSpace {
		return pos, false
	}
	return j, true
}

func findCookieValueEnd(s string, start int) int {
	i := start
	for i < len(s) {
		c := s[i]
		if c == '\r' || c == '\n' || c == '\\' {
			break
		}
		if hasFoldPrefix(s[i:], "%22") || hasFoldPrefix(s[i:], "%27") {
			break
		}
		i++
	}
	return i
}

func replaceWithEscapedBoundary(s string, re *regexp.Regexp, repl string) string {
	locs := re.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		if start < last {
			continue
		}
		if !hasEscapedLeftBoundary(s, start) || (end < len(s) && isWordByte(s[end])) {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString(repl)
		last = end
	}
	b.WriteString(s[last:])
	return b.String()
}

// RedactPatterns strips credential patterns, JSON secret fields (including escaped JSON,
// \u0022, and URL-encoded %22 quotes), and Authorization/Cookie headers without truncating
// the input length. Callers emitting diagnostic logs should prefer RedactString.
func RedactPatterns(s string) string {
	out := redactKeyValueSecrets(s)
	out = replaceWithEscapedBoundary(out, bearerBasicRe, "[REDACTED]")
	out = replaceWithEscapedBoundary(out, cookieHeaderRe, "[REDACTED]")
	out = replaceWithEscapedBoundary(out, wellKnownPrefixRe, "[REDACTED]")
	return out
}

// RedactString strips credential patterns, JSON secret fields, Authorization/Cookie headers,
// and control characters from diagnostic text, and caps its length.
func RedactString(s string) string {
	return truncateClean(RedactPatterns(s), maxEventBytes)
}

func sanitizeTrace(tc TraceContext) TraceContext {
	tc.TraceID = truncateClean(RedactString(tc.TraceID), maxTraceIDBytes)
	tc.SessionID = truncateClean(RedactString(tc.SessionID), maxTraceIDBytes)
	tc.TurnID = truncateClean(RedactString(tc.TurnID), maxTraceIDBytes)
	tc.ObservationID = truncateClean(RedactString(tc.ObservationID), maxTraceIDBytes)
	tc.ActionID = truncateClean(RedactString(tc.ActionID), maxTraceIDBytes)
	return tc
}

func truncateClean(s string, maxBytes int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) <= maxBytes {
		return s
	}
	// Truncate cleanly without splitting UTF-8 runes.
	b := []byte(s[:maxBytes])
	for len(b) > 0 && (b[len(b)-1]&0xC0) == 0x80 {
		b = b[:len(b)-1]
	}
	if len(b) > 0 && (b[len(b)-1]&0x80) != 0 {
		b = b[:len(b)-1]
	}
	return string(b) + "..."
}

// Recorder collects redacted structured logs and staged latency measurements in memory.
type Recorder struct {
	mu      sync.RWMutex
	maxSize int
	metrics []StageMetric
	records []RedactedRecord
}

// NewRecorder creates a bounded in-memory telemetry recorder.
func NewRecorder(maxSize int) *Recorder {
	if maxSize <= 0 {
		maxSize = 1024
	}
	return &Recorder{maxSize: maxSize}
}

// RecordStage logs a sanitized staged timing sample.
func (r *Recorder) RecordStage(tc TraceContext, stage string, d time.Duration) {
	cleanTC := sanitizeTrace(tc)
	cleanStage := truncateClean(RedactString(stage), maxStageBytes)

	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.metrics) >= r.maxSize {
		r.metrics = r.metrics[1:]
	}
	r.metrics = append(r.metrics, StageMetric{
		Trace:      cleanTC,
		Stage:      cleanStage,
		DurationMs: float64(d.Microseconds()) / 1000.0,
		Timestamp:  time.Now().UTC(),
	})
}

// Log records a sanitized diagnostic event using a strict structured field allowlist.
// Non-allowlisted fields are dropped rather than persisted; allowed fields are redacted and length-capped.
func (r *Recorder) Log(tc TraceContext, event string, fields map[string]string) {
	clean := make(map[string]string)
	for k, v := range fields {
		if len(clean) >= maxFieldsPerRecord {
			break
		}
		normKey := strings.ToLower(strings.TrimSpace(k))
		if _, ok := allowedAuditFields[normKey]; !ok {
			continue
		}
		clean[normKey] = truncateClean(RedactString(v), maxFieldValueBytes)
	}

	cleanTC := sanitizeTrace(tc)
	cleanEvent := truncateClean(RedactString(event), maxEventBytes)

	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.records) >= r.maxSize {
		r.records = r.records[1:]
	}
	r.records = append(r.records, RedactedRecord{
		Trace:     cleanTC,
		Event:     cleanEvent,
		Fields:    clean,
		Timestamp: time.Now().UTC(),
	})
}

// Metrics returns a copy of recorded stage latency samples.
func (r *Recorder) Metrics() []StageMetric {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]StageMetric, len(r.metrics))
	copy(out, r.metrics)
	return out
}

// Records returns a deep copy of recorded redacted audit entries so caller mutations
// can never tamper with internal records or race with concurrent logging.
func (r *Recorder) Records() []RedactedRecord {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]RedactedRecord, len(r.records))
	for i, rec := range r.records {
		out[i] = rec
		out[i].Fields = maps.Clone(rec.Fields)
	}
	return out
}
