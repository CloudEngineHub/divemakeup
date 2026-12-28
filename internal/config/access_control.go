package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"unicode"
)

const (
	maxAccessRulesPerList = 256
	maxAppTargetLen       = 128
	maxDomainTargetLen    = 253
	maxDomainLabelLen     = 63
)

// AccessDecision specifies whether a unified app or domain access rule allows or denies actions.
type AccessDecision string

const (
	AccessDecisionAllow AccessDecision = "allow"
	AccessDecisionDeny  AccessDecision = "deny"
)

// AccessRule binds a normalized app identifier or domain hostname to an allow or deny decision.
type AccessRule struct {
	Target            string         `json:"target"`
	Decision          AccessDecision `json:"decision"`
	IncludeSubdomains bool           `json:"include_subdomains,omitempty"`
}

// AccessControlConfig persists unified cross-agent (Dive Runtime + MCP) app and domain rules.
// Deny rules ALWAYS take precedence over allow rules across all approval tiers.
type AccessControlConfig struct {
	AppRules    []AccessRule `json:"app_rules,omitempty"`
	DomainRules []AccessRule `json:"domain_rules,omitempty"`
}

// Clone returns a deep copy of AccessControlConfig.
func (a AccessControlConfig) Clone() AccessControlConfig {
	return AccessControlConfig{
		AppRules:    slices.Clone(a.AppRules),
		DomainRules: slices.Clone(a.DomainRules),
	}
}

// NormalizeAppTarget canonicalizes an application access-rule target (trimmed lowercase).
// Fails closed on empty values, wildcards, oversized strings, or control characters.
func NormalizeAppTarget(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", fmt.Errorf("%w: app target must not be empty", ErrInvalidConfig)
	}
	if len(s) > maxAppTargetLen {
		return "", fmt.Errorf("%w: app target exceeds %d bytes", ErrInvalidConfig, maxAppTargetLen)
	}
	if strings.ContainsAny(s, "*?\x00") {
		return "", fmt.Errorf("%w: app target must not contain wildcards or NUL", ErrInvalidConfig)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%w: app target must not contain control characters", ErrInvalidConfig)
		}
	}
	return s, nil
}

// NormalizeDomainTarget canonicalizes a domain access-rule target by stripping optional
// http/https scheme, path/query/fragment, and trailing dots, and lowercasing the hostname.
// Rejects empty values, wildcards, non-http/https schemes, userinfo, and host:port/IP:port inputs.
func NormalizeDomainTarget(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("%w: domain target must not be empty", ErrInvalidConfig)
	}
	if strings.ContainsAny(s, "*@\x00\\") {
		return "", fmt.Errorf("%w: domain target contains disallowed characters", ErrInvalidConfig)
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", fmt.Errorf("%w: domain target must not contain whitespace or control characters", ErrInvalidConfig)
		}
	}

	host := s
	if idx := strings.Index(s, "://"); idx >= 0 {
		u, err := url.Parse(s)
		if err != nil {
			return "", fmt.Errorf("%w: malformed domain target URL", ErrInvalidConfig)
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			return "", fmt.Errorf("%w: domain target URL scheme must be http or https", ErrInvalidConfig)
		}
		if u.User != nil {
			return "", fmt.Errorf("%w: domain target must not contain userinfo", ErrInvalidConfig)
		}
		if u.Port() != "" {
			return "", fmt.Errorf("%w: domain target must not include a port", ErrInvalidConfig)
		}
		host = u.Hostname()
	} else {
		// Reject bare host:port or IPv6 literals with ports/zones cleanly.
		if strings.Contains(s, ":") {
			return "", fmt.Errorf("%w: domain target must not include a port or colon", ErrInvalidConfig)
		}
		if cut := strings.IndexAny(host, "/?#"); cut >= 0 {
			host = host[:cut]
		}
	}

	host = strings.ToLower(strings.TrimSpace(host))
	host = strings.TrimRight(host, ".")
	if strings.ContainsAny(host, "*?@\x00\\") {
		return "", fmt.Errorf("%w: domain target contains disallowed characters", ErrInvalidConfig)
	}
	if host == "" {
		return "", fmt.Errorf("%w: domain target hostname must not be empty", ErrInvalidConfig)
	}
	if len(host) > maxDomainTargetLen {
		return "", fmt.Errorf("%w: domain target exceeds %d bytes", ErrInvalidConfig, maxDomainTargetLen)
	}
	if strings.HasPrefix(host, ".") || strings.Contains(host, "..") {
		return "", fmt.Errorf("%w: domain target contains empty label", ErrInvalidConfig)
	}

	if addr, err := netip.ParseAddr(host); err == nil {
		if !addr.Is4() || addr.Zone() != "" {
			return "", fmt.Errorf("%w: unsupported domain IP literal", ErrInvalidConfig)
		}
		return addr.String(), nil
	}

	labels := strings.Split(host, ".")
	if len(labels) < 2 && host != "localhost" {
		return "", fmt.Errorf("%w: domain target must be a valid hostname", ErrInvalidConfig)
	}
	for _, lbl := range labels {
		if len(lbl) == 0 || len(lbl) > maxDomainLabelLen {
			return "", fmt.Errorf("%w: domain target label length invalid", ErrInvalidConfig)
		}
		if lbl[0] == '-' || lbl[len(lbl)-1] == '-' {
			return "", fmt.Errorf("%w: domain target label must not start or end with '-'", ErrInvalidConfig)
		}
		for i := 0; i < len(lbl); i++ {
			ch := lbl[i]
			ok := (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-'
			if !ok {
				return "", fmt.Errorf("%w: domain target contains invalid hostname character", ErrInvalidConfig)
			}
		}
	}
	return host, nil
}

// Validate checks all app and domain rules fail-closed against unknown decisions or malformed targets.
func (a AccessControlConfig) Validate() error {
	if len(a.AppRules) > maxAccessRulesPerList {
		return fmt.Errorf("%w: too many access_control.app_rules (max %d)", ErrInvalidConfig, maxAccessRulesPerList)
	}
	if len(a.DomainRules) > maxAccessRulesPerList {
		return fmt.Errorf("%w: too many access_control.domain_rules (max %d)", ErrInvalidConfig, maxAccessRulesPerList)
	}
	for i, r := range a.AppRules {
		if r.Decision != AccessDecisionAllow && r.Decision != AccessDecisionDeny {
			return fmt.Errorf("%w: invalid decision in access_control.app_rules[%d]", ErrInvalidConfig, i)
		}
		if _, err := NormalizeAppTarget(r.Target); err != nil {
			return fmt.Errorf("%w: access_control.app_rules[%d]: %v", ErrInvalidConfig, i, err)
		}
		if r.IncludeSubdomains {
			return fmt.Errorf("%w: access_control.app_rules[%d] must not set include_subdomains", ErrInvalidConfig, i)
		}
	}
	for i, r := range a.DomainRules {
		if r.Decision != AccessDecisionAllow && r.Decision != AccessDecisionDeny {
			return fmt.Errorf("%w: invalid decision in access_control.domain_rules[%d]", ErrInvalidConfig, i)
		}
		if _, err := NormalizeDomainTarget(r.Target); err != nil {
			return fmt.Errorf("%w: access_control.domain_rules[%d]: %v", ErrInvalidConfig, i, err)
		}
	}
	return nil
}

// UpsertAppRule normalizes and sets or replaces the rule for target in AppRules, sorted by target.
func (a *AccessControlConfig) UpsertAppRule(rawTarget string, decision AccessDecision) (string, error) {
	if decision != AccessDecisionAllow && decision != AccessDecisionDeny {
		return "", fmt.Errorf("%w: unsupported access decision", ErrInvalidConfig)
	}
	norm, err := NormalizeAppTarget(rawTarget)
	if err != nil {
		return "", err
	}
	out := make([]AccessRule, 0, len(a.AppRules)+1)
	for _, r := range a.AppRules {
		rn, rErr := NormalizeAppTarget(r.Target)
		if rErr == nil && rn == norm {
			continue
		}
		out = append(out, r)
	}
	out = append(out, AccessRule{Target: norm, Decision: decision})
	slices.SortFunc(out, func(x, y AccessRule) int { return strings.Compare(x.Target, y.Target) })
	a.AppRules = out
	return norm, nil
}

// RemoveAppRule removes any rule matching the normalized target from AppRules.
func (a *AccessControlConfig) RemoveAppRule(rawTarget string) (string, bool, error) {
	norm, err := NormalizeAppTarget(rawTarget)
	if err != nil {
		return "", false, err
	}
	out := make([]AccessRule, 0, len(a.AppRules))
	removed := false
	for _, r := range a.AppRules {
		rn, rErr := NormalizeAppTarget(r.Target)
		if rErr == nil && rn == norm {
			removed = true
			continue
		}
		out = append(out, r)
	}
	if removed {
		if len(out) == 0 {
			a.AppRules = nil
		} else {
			a.AppRules = out
		}
	}
	return norm, removed, nil
}

// UpsertDomainRule normalizes and sets or replaces the rule for target in DomainRules, sorted by target.
func (a *AccessControlConfig) UpsertDomainRule(rawTarget string, decision AccessDecision, includeSubdomains bool) (string, error) {
	if decision != AccessDecisionAllow && decision != AccessDecisionDeny {
		return "", fmt.Errorf("%w: unsupported access decision", ErrInvalidConfig)
	}
	norm, err := NormalizeDomainTarget(rawTarget)
	if err != nil {
		return "", err
	}
	out := make([]AccessRule, 0, len(a.DomainRules)+1)
	for _, r := range a.DomainRules {
		rn, rErr := NormalizeDomainTarget(r.Target)
		if rErr == nil && rn == norm {
			continue
		}
		out = append(out, r)
	}
	out = append(out, AccessRule{
		Target:            norm,
		Decision:          decision,
		IncludeSubdomains: includeSubdomains,
	})
	slices.SortFunc(out, func(x, y AccessRule) int { return strings.Compare(x.Target, y.Target) })
	a.DomainRules = out
	return norm, nil
}

// RemoveDomainRule removes any rule matching the normalized target from DomainRules.
func (a *AccessControlConfig) RemoveDomainRule(rawTarget string) (string, bool, error) {
	norm, err := NormalizeDomainTarget(rawTarget)
	if err != nil {
		return "", false, err
	}
	out := make([]AccessRule, 0, len(a.DomainRules))
	removed := false
	for _, r := range a.DomainRules {
		rn, rErr := NormalizeDomainTarget(r.Target)
		if rErr == nil && rn == norm {
			removed = true
			continue
		}
		out = append(out, r)
	}
	if removed {
		if len(out) == 0 {
			a.DomainRules = nil
		} else {
			a.DomainRules = out
		}
	}
	return norm, removed, nil
}
