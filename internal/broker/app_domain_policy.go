package broker

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
)

// ErrAccessDeniedByPolicy is returned whenever an action targets an app or domain denied by
// the unified cross-agent App & Domain Access Policy (including under AI Auto and Full Auto).
var ErrAccessDeniedByPolicy = errors.New("broker: action denied by app/domain access policy (fail-closed)")

// AccessVerdict reports the outcome of evaluating an app and/or URL/browser title against AppDomainPolicy.
type AccessVerdict struct {
	Denied                  bool
	Allowed                 bool
	UnverifiedBrowserOrigin bool
	Scope                   string // "always", "session", or ""
	MatchedKind             string // "app" or "domain"
	MatchedTarget           string
	Reason                  string
}

type normalizedDomainRule struct {
	target            string
	decision          config.AccessDecision
	includeSubdomains bool
}

type normalizedAppRule struct {
	target   string
	decision config.AccessDecision
}

func compareAppRules(a, b normalizedAppRule) int {
	if c := strings.Compare(a.target, b.target); c != 0 {
		return c
	}
	return strings.Compare(string(a.decision), string(b.decision))
}

func compareDomainRules(a, b normalizedDomainRule) int {
	if c := strings.Compare(a.target, b.target); c != 0 {
		return c
	}
	if c := strings.Compare(string(a.decision), string(b.decision)); c != 0 {
		return c
	}
	switch {
	case a.includeSubdomains == b.includeSubdomains:
		return 0
	case a.includeSubdomains:
		return 1
	default:
		return -1
	}
}

// AppDomainPolicy holds unified cross-agent (Dive Runtime + RoleMCP) app and domain access rules.
// Deny rules ALWAYS override allow rules (including specific subdomain deny overriding a parent
// domain allow with include_subdomains=true, and deny overriding ApprovalTierRelaxedSafe / FullAuto).
// Allow rules NEVER bypass L3 hard floors (pay, delete, run, send, password, sensitive, WindowLock).
type AppDomainPolicy struct {
	mu             sync.RWMutex
	appRules       []normalizedAppRule
	domainRules    []normalizedDomainRule
	sessionApps    map[string]struct{}
	sessionDomains map[string]bool // target -> includeSubdomains
}

// NewAppDomainPolicy constructs an AppDomainPolicy initialized from cfg (failing closed if cfg is invalid).
func NewAppDomainPolicy(cfg config.AccessControlConfig) (*AppDomainPolicy, error) {
	p := &AppDomainPolicy{
		sessionApps:    make(map[string]struct{}),
		sessionDomains: make(map[string]bool),
	}
	if err := p.LoadConfig(cfg); err != nil {
		return nil, err
	}
	return p, nil
}

// LoadConfig validates and atomically replaces the persisted allow/deny rules while keeping
// any in-memory session-scoped allow entries.
func (p *AppDomainPolicy) LoadConfig(cfg config.AccessControlConfig) error {
	_, err := p.LoadConfigChanged(cfg)
	return err
}

// LoadConfigChanged validates and atomically replaces the persisted allow/deny rules while
// keeping any in-memory session-scoped allow entries, reporting whether the canonicalized
// app or domain rules actually changed.
func (p *AppDomainPolicy) LoadConfigChanged(cfg config.AccessControlConfig) (bool, error) {
	if err := cfg.Validate(); err != nil {
		return false, err
	}
	apps := make([]normalizedAppRule, 0, len(cfg.AppRules))
	for _, r := range cfg.AppRules {
		norm, err := config.NormalizeAppTarget(r.Target)
		if err != nil {
			return false, err
		}
		apps = append(apps, normalizedAppRule{target: norm, decision: r.Decision})
	}
	doms := make([]normalizedDomainRule, 0, len(cfg.DomainRules))
	for _, r := range cfg.DomainRules {
		norm, err := config.NormalizeDomainTarget(r.Target)
		if err != nil {
			return false, err
		}
		doms = append(doms, normalizedDomainRule{
			target:            norm,
			decision:          r.Decision,
			includeSubdomains: r.IncludeSubdomains,
		})
	}
	slices.SortFunc(apps, compareAppRules)
	slices.SortFunc(doms, compareDomainRules)

	p.mu.Lock()
	changed := !slices.Equal(p.appRules, apps) || !slices.Equal(p.domainRules, doms)
	if changed {
		p.appRules = apps
		p.domainRules = doms
	}
	p.mu.Unlock()
	return changed, nil
}

// HasDomainDenyRules reports whether any persisted domain deny rule is configured.
func (p *AppDomainPolicy) HasDomainDenyRules() bool {
	if p == nil {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, r := range p.domainRules {
		if r.decision == config.AccessDecisionDeny {
			return true
		}
	}
	return false
}

// AllowAppSession records a session-scoped allow rule for app (cannot override any deny rule or L3 hard floor).
func (p *AppDomainPolicy) AllowAppSession(app string) error {
	norm, err := config.NormalizeAppTarget(app)
	if err != nil {
		return err
	}
	p.mu.Lock()
	if p.sessionApps == nil {
		p.sessionApps = make(map[string]struct{})
	}
	p.sessionApps[norm] = struct{}{}
	p.mu.Unlock()
	return nil
}

// AllowDomainSession records a session-scoped allow rule for rawDomain (cannot override any deny rule or L3 hard floor).
func (p *AppDomainPolicy) AllowDomainSession(rawDomain string, includeSubdomains bool) error {
	norm, err := config.NormalizeDomainTarget(rawDomain)
	if err != nil {
		return err
	}
	p.mu.Lock()
	if p.sessionDomains == nil {
		p.sessionDomains = make(map[string]bool)
	}
	p.sessionDomains[norm] = p.sessionDomains[norm] || includeSubdomains
	p.mu.Unlock()
	return nil
}

// ClearSessionAllows clears all in-memory session-scoped allow rules.
func (p *AppDomainPolicy) ClearSessionAllows() {
	p.mu.Lock()
	clear(p.sessionApps)
	clear(p.sessionDomains)
	p.mu.Unlock()
}

// Snapshot returns a copy of the persisted AccessControlConfig rules.
func (p *AppDomainPolicy) Snapshot() config.AccessControlConfig {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var out config.AccessControlConfig
	if len(p.appRules) > 0 {
		out.AppRules = make([]config.AccessRule, len(p.appRules))
		for i, r := range p.appRules {
			out.AppRules[i] = config.AccessRule{Target: r.target, Decision: r.decision}
		}
	}
	if len(p.domainRules) > 0 {
		out.DomainRules = make([]config.AccessRule, len(p.domainRules))
		for i, r := range p.domainRules {
			out.DomainRules[i] = config.AccessRule{
				Target:            r.target,
				Decision:          r.decision,
				IncludeSubdomains: r.includeSubdomains,
			}
		}
	}
	return out
}

// Evaluate checks appID, urlStr, and unambiguous domains inside browserWindowTitle against
// persisted deny/allow rules and session allow rules.
// Precedence:
//  1. ANY matching deny rule (app OR domain, incl. subdomain deny under parent allow) ALWAYS WINS.
//  2. Matching persisted allow ("always") or session allow ("session") marks Allowed=true
//     for non-hard-floor interactive actions only. Domain Allow matches ONLY authoritative urlStr.
func (p *AppDomainPolicy) Evaluate(appID, urlStr, browserWindowTitle string) AccessVerdict {
	var apps []string
	if strings.TrimSpace(appID) != "" {
		apps = []string{appID}
	}
	var untrusted []string
	if strings.TrimSpace(browserWindowTitle) != "" {
		untrusted = []string{browserWindowTitle}
	}
	return p.EvaluateWithContext(apps, urlStr, untrusted, len(untrusted) > 0)
}

// EvaluateWithContext evaluates multiple app identity candidates, an optional authoritative URL
// (e.g. ActionOpenURL), and untrusted browser text surfaces (window title, typed address-bar text).
// Untrusted browser texts may ONLY trigger AccessDecisionDeny and NEVER grant AccessDecisionAllow.
func (p *AppDomainPolicy) EvaluateWithContext(appCandidates []string, authoritativeURL string, untrustedBrowserTexts []string, isBrowserTarget bool) AccessVerdict {
	if p == nil {
		return AccessVerdict{}
	}
	_ = isBrowserTarget
	apps := normalizeAppCandidates(appCandidates)
	denyDomains := collectCandidateDomains(authoritativeURL, untrustedBrowserTexts...)
	allowDomains := extractStrictAuthoritativeDomains(authoritativeURL)

	p.mu.RLock()
	defer p.mu.RUnlock()

	// Pass 1: DENY ALWAYS WINS (both app and domain deny checked before any allow).
	for _, candApp := range apps {
		for _, r := range p.appRules {
			if r.decision == config.AccessDecisionDeny && appTargetMatches(candApp, r.target) {
				return AccessVerdict{
					Denied:        true,
					Scope:         "always",
					MatchedKind:   "app",
					MatchedTarget: r.target,
					Reason:        "app_denied_by_policy",
				}
			}
		}
	}
	for _, dom := range denyDomains {
		for _, r := range p.domainRules {
			if r.decision == config.AccessDecisionDeny && domainMatches(dom, r.target, r.includeSubdomains) {
				return AccessVerdict{
					Denied:        true,
					Scope:         "always",
					MatchedKind:   "domain",
					MatchedTarget: r.target,
					Reason:        "domain_denied_by_policy",
				}
			}
		}
	}

	// Pass 2: Persisted "always" allows (Domain Allow matches ONLY authoritativeURL).
	for _, candApp := range apps {
		for _, r := range p.appRules {
			if r.decision == config.AccessDecisionAllow && appTargetMatches(candApp, r.target) {
				return AccessVerdict{
					Allowed:       true,
					Scope:         "always",
					MatchedKind:   "app",
					MatchedTarget: r.target,
					Reason:        "app_allowed_by_policy",
				}
			}
		}
	}
	for _, dom := range allowDomains {
		for _, r := range p.domainRules {
			if r.decision == config.AccessDecisionAllow && domainMatches(dom, r.target, r.includeSubdomains) {
				return AccessVerdict{
					Allowed:       true,
					Scope:         "always",
					MatchedKind:   "domain",
					MatchedTarget: r.target,
					Reason:        "domain_allowed_by_policy",
				}
			}
		}
	}

	// Pass 3: Session-scoped allows (Domain Allow matches ONLY authoritativeURL).
	for _, candApp := range apps {
		for target := range p.sessionApps {
			if appTargetMatches(candApp, target) {
				return AccessVerdict{
					Allowed:       true,
					Scope:         "session",
					MatchedKind:   "app",
					MatchedTarget: target,
					Reason:        "app_allowed_session",
				}
			}
		}
	}
	for _, dom := range allowDomains {
		for target, includeSub := range p.sessionDomains {
			if domainMatches(dom, target, includeSub) {
				return AccessVerdict{
					Allowed:       true,
					Scope:         "session",
					MatchedKind:   "domain",
					MatchedTarget: target,
					Reason:        "domain_allowed_session",
				}
			}
		}
	}
	return AccessVerdict{}
}

func normalizeAppCandidates(raw []string) []string {
	var out []string
	for _, item := range raw {
		c := strings.ToLower(strings.TrimSpace(item))
		if c == "" || slices.Contains(out, c) {
			continue
		}
		out = append(out, c)
	}
	return out
}

func collectWindowAppCandidates(w domain.WindowIdentity) []string {
	return normalizeAppCandidates([]string{w.AppID, w.BundleID})
}

func stripAppSuffix(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.HasSuffix(s, ".exe") {
		return strings.TrimSuffix(s, ".exe")
	}
	if strings.HasSuffix(s, ".app") {
		return strings.TrimSuffix(s, ".app")
	}
	return s
}

var reverseDNSAppAliases = map[string][]string{
	"com.apple.safari":           {"safari"},
	"com.google.chrome":          {"chrome", "google chrome"},
	"com.microsoft.edgemac":      {"edge", "edgemac", "microsoft edge", "msedge"},
	"org.mozilla.firefox":        {"firefox", "mozilla firefox"},
	"com.brave.browser":          {"brave", "brave browser"},
	"company.thebrowser.browser": {"arc", "arc browser"},
	"com.apple.terminal":         {"terminal"},
	"com.apple.finder":           {"finder"},
	"com.googlecode.iterm2":      {"iterm2", "iterm"},
	"com.microsoft.vscode":       {"vscode", "vs code", "visual studio code", "code"},
}

var genericReverseDNSSegments = map[string]struct{}{
	"app":     {},
	"browser": {},
	"desktop": {},
	"client":  {},
	"helper":  {},
	"gui":     {},
	"main":    {},
	"bin":     {},
}

func lastNonGenericSegment(dotted string) string {
	parts := strings.Split(dotted, ".")
	for i := len(parts) - 1; i >= 0; i-- {
		seg := strings.TrimSpace(parts[i])
		if seg == "" {
			continue
		}
		if _, generic := genericReverseDNSSegments[seg]; generic {
			continue
		}
		return seg
	}
	return ""
}

func matchReverseDNSApp(dotted, other string) bool {
	if strings.Count(dotted, ".") < 2 || strings.Contains(other, ".") || other == "" {
		return false
	}
	if aliases, ok := reverseDNSAppAliases[dotted]; ok && slices.Contains(aliases, other) {
		return true
	}
	last := lastNonGenericSegment(dotted)
	return last != "" && last == other
}

func appTargetMatches(candidate, ruleTarget string) bool {
	cand := strings.ToLower(strings.TrimSpace(candidate))
	rule := strings.ToLower(strings.TrimSpace(ruleTarget))
	if cand == "" || rule == "" {
		return false
	}
	if cand == rule {
		return true
	}
	candBase := stripAppSuffix(cand)
	ruleBase := stripAppSuffix(rule)
	if candBase == "" || ruleBase == "" {
		return false
	}
	if candBase == ruleBase {
		return true
	}
	return matchReverseDNSApp(candBase, ruleBase) || matchReverseDNSApp(ruleBase, candBase)
}

func domainMatches(candidate, ruleTarget string, includeSubdomains bool) bool {
	if candidate == "" || ruleTarget == "" {
		return false
	}
	if candidate == ruleTarget {
		return true
	}
	if includeSubdomains && strings.HasSuffix(candidate, "."+ruleTarget) {
		return true
	}
	return false
}

var fullwidthDotReplacer = strings.NewReplacer(
	"\u3002", ".",
	"\uff0e", ".",
	"\uff61", ".",
)

func normalizeCandidateHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if unesc, err := url.PathUnescape(s); err == nil && unesc != "" {
		s = unesc
	} else if unesc, err := url.QueryUnescape(s); err == nil && unesc != "" {
		s = unesc
	}
	s = fullwidthDotReplacer.Replace(s)
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(s), "."))
}

func extractStrictAuthoritativeDomains(urlStr string) []string {
	uRaw := strings.TrimSpace(urlStr)
	if uRaw == "" {
		return nil
	}
	if sep := strings.Index(uRaw, "://"); sep >= 0 {
		auth := uRaw[sep+3:]
		if cut := strings.IndexAny(auth, "/?#"); cut >= 0 {
			auth = auth[:cut]
		}
		for _, r := range auth {
			if r == '%' || r > 0x7F {
				return nil
			}
		}
	}
	u, err := url.Parse(uRaw)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	for _, r := range u.Host {
		if r == '%' || r > 0x7F {
			return nil
		}
	}
	norm, err := config.NormalizeDomainTarget(u.Hostname())
	if err != nil {
		return nil
	}
	return []string{norm}
}

func extractURLHostDefenseInDepth(uRaw string) string {
	s := strings.TrimSpace(uRaw)
	if s == "" {
		return ""
	}
	if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
		host := normalizeCandidateHost(u.Hostname())
		if norm, nErr := config.NormalizeDomainTarget(host); nErr == nil {
			return norm
		}
	}
	if sep := strings.Index(s, "://"); sep >= 0 {
		auth := s[sep+3:]
		if cut := strings.IndexAny(auth, "/?#"); cut >= 0 {
			auth = auth[:cut]
		}
		if at := strings.LastIndexByte(auth, '@'); at >= 0 {
			auth = auth[at+1:]
		}
		if unesc, err := url.PathUnescape(auth); err == nil {
			auth = unesc
		} else if unesc, err := url.QueryUnescape(auth); err == nil {
			auth = unesc
		}
		auth = fullwidthDotReplacer.Replace(auth)
		if u2, err := url.Parse("https://" + auth); err == nil && u2.Hostname() != "" {
			host := normalizeCandidateHost(u2.Hostname())
			if norm, nErr := config.NormalizeDomainTarget(host); nErr == nil {
				return norm
			}
		}
		if colon := strings.LastIndexByte(auth, ':'); colon >= 0 && !strings.HasPrefix(auth, "[") {
			auth = auth[:colon]
		}
		host := normalizeCandidateHost(auth)
		if norm, nErr := config.NormalizeDomainTarget(host); nErr == nil {
			return norm
		}
		return ""
	}
	normInput := normalizeCandidateHost(s)
	if norm, err := config.NormalizeDomainTarget(normInput); err == nil {
		return norm
	}
	return ""
}

func collectCandidateDomains(urlStr string, untrustedTexts ...string) []string {
	var out []string
	add := func(host string) {
		h := normalizeCandidateHost(host)
		if h == "" {
			return
		}
		if norm, err := config.NormalizeDomainTarget(h); err == nil {
			h = norm
		}
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	if uRaw := strings.TrimSpace(urlStr); uRaw != "" {
		if h := extractURLHostDefenseInDepth(uRaw); h != "" {
			add(h)
		}
	}
	for _, txt := range untrustedTexts {
		if t := strings.TrimSpace(txt); t != "" {
			for _, dom := range extractUnambiguousDomainsFromTitle(t) {
				add(dom)
			}
		}
	}
	return out
}

// Common file extensions excluded from title domain extraction so filenames like
// "report.pdf", "notes.md", or "main.go" never false-match domain rules.
var nonDomainFileExts = map[string]struct{}{
	"go": {}, "md": {}, "txt": {}, "png": {}, "jpg": {}, "jpeg": {}, "gif": {}, "webp": {}, "svg": {},
	"pdf": {}, "json": {}, "yaml": {}, "yml": {}, "toml": {}, "xml": {}, "csv": {}, "tsv": {},
	"js": {}, "ts": {}, "tsx": {}, "jsx": {}, "css": {}, "html": {}, "htm": {}, "py": {}, "rs": {},
	"c": {}, "h": {}, "cpp": {}, "java": {}, "kt": {}, "swift": {}, "sh": {}, "ps1": {}, "bat": {},
	"exe": {}, "dll": {}, "dmg": {}, "pkg": {}, "deb": {}, "rpm": {}, "zip": {}, "tar": {}, "gz": {},
	"doc": {}, "docx": {}, "xls": {}, "xlsx": {}, "ppt": {}, "pptx": {}, "mp4": {}, "mp3": {}, "wav": {},
	"log": {}, "ini": {}, "cfg": {}, "conf": {}, "lock": {}, "bak": {}, "tmp": {},
}

func extractUnambiguousDomainsFromTitle(title string) []string {
	var out []string
	normalizedTitle := fullwidthDotReplacer.Replace(title)
	fields := strings.FieldsFunc(normalizedTitle, func(r rune) bool {
		switch r {
		case ' ', '\t', '\r', '\n', '—', '–', '|', '(', ')', '[', ']', '{', '}', '<', '>', '"', '\'', ',', ';':
			return true
		default:
			return false
		}
	})
	for _, rawTok := range fields {
		tok := strings.Trim(rawTok, ".,!?;:'\"()-[]")
		if tok == "" {
			continue
		}
		lower := strings.ToLower(tok)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			if norm := extractURLHostDefenseInDepth(tok); norm != "" && !slices.Contains(out, norm) {
				out = append(out, norm)
			}
			continue
		}
		// Strip trailing path on bare domain/path tokens only if there's an explicit dot before '/'.
		hostPart := tok
		if slash := strings.IndexByte(hostPart, '/'); slash >= 0 {
			hostPart = hostPart[:slash]
		}
		hostPart = normalizeCandidateHost(hostPart)
		if !strings.Contains(hostPart, ".") || strings.ContainsAny(hostPart, ":*@\\?") {
			continue
		}
		labels := strings.Split(hostPart, ".")
		if len(labels) < 2 {
			continue
		}
		tld := labels[len(labels)-1]
		if len(tld) < 2 || len(tld) > 24 || !isASCIIAlphaOnly(tld) {
			continue
		}
		if _, isExt := nonDomainFileExts[tld]; isExt {
			continue
		}
		if norm, err := config.NormalizeDomainTarget(hostPart); err == nil {
			if !slices.Contains(out, norm) {
				out = append(out, norm)
			}
		}
	}
	return out
}

func isASCIIAlphaOnly(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return true
}

func isMutatingBrowserAction(kind domain.ActionKind) bool {
	switch kind {
	case domain.ActionClick,
		domain.ActionDoubleClick,
		domain.ActionRightClick,
		domain.ActionDrag,
		domain.ActionText,
		domain.ActionHotkey,
		domain.ActionPress:
		return true
	default:
		return false
	}
}

func (b *SafetyBroker) evaluateAccessPolicyForAction(act domain.Action, targetWin *domain.WindowIdentity) AccessVerdict {
	if act.Kind == domain.ActionRelease {
		return AccessVerdict{}
	}
	pol := b.AccessPolicy()
	if pol == nil {
		return AccessVerdict{}
	}
	switch act.Kind {
	case domain.ActionOpenApp:
		return pol.EvaluateWithContext([]string{act.Text}, "", nil, false)
	case domain.ActionOpenURL:
		var apps []string
		if strings.TrimSpace(act.App) != "" {
			apps = []string{act.App}
		} else if targetWin != nil {
			apps = collectWindowAppCandidates(*targetWin)
		}
		return pol.EvaluateWithContext(apps, act.Text, nil, false)
	default:
		if targetWin == nil {
			return AccessVerdict{}
		}
		apps := collectWindowAppCandidates(*targetWin)
		isBrowser := isBrowserWindowIdentity(*targetWin)
		var untrusted []string
		if isBrowser {
			if strings.TrimSpace(targetWin.Title) != "" {
				untrusted = append(untrusted, targetWin.Title)
			}
			if act.Kind == domain.ActionText && strings.TrimSpace(act.Text) != "" {
				untrusted = append(untrusted, act.Text)
			}
		}
		verdict := pol.EvaluateWithContext(apps, "", untrusted, isBrowser)
		if isBrowser && !verdict.Denied && isMutatingBrowserAction(act.Kind) && pol.HasDomainDenyRules() &&
			len(extractUnambiguousDomainsFromTitle(targetWin.Title)) == 0 {
			verdict.UnverifiedBrowserOrigin = true
			verdict.Allowed = false
		}
		return verdict
	}
}
