package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/web-casa/divemakeup/internal/config"
)

type policyCLIOptions struct {
	List              bool
	AllowAppSet       bool
	AllowApp          string
	DenyAppSet        bool
	DenyApp           string
	AllowDomainSet    bool
	AllowDomain       string
	DenyDomainSet     bool
	DenyDomain        string
	RemoveAppSet      bool
	RemoveApp         string
	RemoveDomainSet   bool
	RemoveDomain      string
	IncludeSubdomains bool
	AsJSON            bool
	ConfigPath        string
}

type policyMutationResultJSON struct {
	Action            string                     `json:"action"`
	Kind              string                     `json:"kind"`
	Target            string                     `json:"target"`
	Decision          config.AccessDecision      `json:"decision,omitempty"`
	IncludeSubdomains bool                       `json:"include_subdomains,omitempty"`
	Removed           bool                       `json:"removed,omitempty"`
	AccessControl     config.AccessControlConfig `json:"access_control"`
}

func (o policyCLIOptions) anySpecified() bool {
	return o.List ||
		o.AllowAppSet || o.AllowApp != "" ||
		o.DenyAppSet || o.DenyApp != "" ||
		o.AllowDomainSet || o.AllowDomain != "" ||
		o.DenyDomainSet || o.DenyDomain != "" ||
		o.RemoveAppSet || o.RemoveApp != "" ||
		o.RemoveDomainSet || o.RemoveDomain != "" ||
		o.IncludeSubdomains
}

func runPolicyCLI(opts policyCLIOptions, stdout, stderr io.Writer) int {
	allowApp := opts.AllowAppSet || opts.AllowApp != ""
	denyApp := opts.DenyAppSet || opts.DenyApp != ""
	allowDomain := opts.AllowDomainSet || opts.AllowDomain != ""
	denyDomain := opts.DenyDomainSet || opts.DenyDomain != ""
	removeApp := opts.RemoveAppSet || opts.RemoveApp != ""
	removeDomain := opts.RemoveDomainSet || opts.RemoveDomain != ""

	ops := 0
	for _, set := range []bool{opts.List, allowApp, denyApp, allowDomain, denyDomain, removeApp, removeDomain} {
		if set {
			ops++
		}
	}
	if ops != 1 {
		fmt.Fprintln(stderr, "dive-launcher: specify exactly one of --policy-list, --policy-allow-app, --policy-deny-app, --policy-allow-domain, --policy-deny-domain, --policy-remove-app, or --policy-remove-domain")
		return 2
	}
	if opts.IncludeSubdomains && !allowDomain && !denyDomain {
		fmt.Fprintln(stderr, "dive-launcher: --policy-include-subdomains is valid only with --policy-allow-domain or --policy-deny-domain")
		return 2
	}

	store, err := config.NewStore(opts.ConfigPath)
	if err != nil {
		fmt.Fprintf(stderr, "dive-launcher: failed to open config store: %v\n", err)
		return 1
	}
	if opts.List {
		loadRes, err := store.Load()
		if err != nil || loadRes.RecoveredFromCorrupt || loadRes.ReadError {
			fmt.Fprintln(stderr, "dive-launcher: refusing to read unreadable or corrupt config.json")
			return 1
		}
		cfg := loadRes.Config.Clone()
		if opts.AsJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(cfg.AccessControl)
			return 0
		}
		if len(cfg.AccessControl.AppRules) == 0 && len(cfg.AccessControl.DomainRules) == 0 {
			fmt.Fprintln(stdout, "No app or domain access policy rules configured.")
			return 0
		}
		tw := tabwriter.NewWriter(stdout, 2, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "KIND\tTARGET\tDECISION\tSUBDOMAINS")
		for _, r := range cfg.AccessControl.AppRules {
			fmt.Fprintf(tw, "app\t%s\t%s\t-\n", r.Target, r.Decision)
		}
		for _, r := range cfg.AccessControl.DomainRules {
			sub := "exact"
			if r.IncludeSubdomains {
				sub = "include"
			}
			fmt.Fprintf(tw, "domain\t%s\t%s\t%s\n", r.Target, r.Decision, sub)
		}
		_ = tw.Flush()
		return 0
	}

	var (
		res             policyMutationResultJSON
		isValidationErr bool
	)
	updatedCfg, uErr := store.Update(func(cfg *config.Config) error {
		switch {
		case allowApp:
			target, err := cfg.AccessControl.UpsertAppRule(opts.AllowApp, config.AccessDecisionAllow)
			if err != nil {
				isValidationErr = true
				return fmt.Errorf("invalid app policy target: %w", err)
			}
			res = policyMutationResultJSON{Action: "set", Kind: "app", Target: target, Decision: config.AccessDecisionAllow}
		case denyApp:
			target, err := cfg.AccessControl.UpsertAppRule(opts.DenyApp, config.AccessDecisionDeny)
			if err != nil {
				isValidationErr = true
				return fmt.Errorf("invalid app policy target: %w", err)
			}
			res = policyMutationResultJSON{Action: "set", Kind: "app", Target: target, Decision: config.AccessDecisionDeny}
		case allowDomain:
			target, err := cfg.AccessControl.UpsertDomainRule(opts.AllowDomain, config.AccessDecisionAllow, opts.IncludeSubdomains)
			if err != nil {
				isValidationErr = true
				return fmt.Errorf("invalid domain policy target: %w", err)
			}
			res = policyMutationResultJSON{Action: "set", Kind: "domain", Target: target, Decision: config.AccessDecisionAllow, IncludeSubdomains: opts.IncludeSubdomains}
		case denyDomain:
			target, err := cfg.AccessControl.UpsertDomainRule(opts.DenyDomain, config.AccessDecisionDeny, opts.IncludeSubdomains)
			if err != nil {
				isValidationErr = true
				return fmt.Errorf("invalid domain policy target: %w", err)
			}
			res = policyMutationResultJSON{Action: "set", Kind: "domain", Target: target, Decision: config.AccessDecisionDeny, IncludeSubdomains: opts.IncludeSubdomains}
		case removeApp:
			target, removed, err := cfg.AccessControl.RemoveAppRule(opts.RemoveApp)
			if err != nil {
				isValidationErr = true
				return fmt.Errorf("invalid app policy target: %w", err)
			}
			res = policyMutationResultJSON{Action: "remove", Kind: "app", Target: target, Removed: removed}
		case removeDomain:
			target, removed, err := cfg.AccessControl.RemoveDomainRule(opts.RemoveDomain)
			if err != nil {
				isValidationErr = true
				return fmt.Errorf("invalid domain policy target: %w", err)
			}
			res = policyMutationResultJSON{Action: "remove", Kind: "domain", Target: target, Removed: removed}
		}
		return nil
	})
	if uErr != nil {
		if isValidationErr {
			fmt.Fprintf(stderr, "dive-launcher: %v\n", uErr)
			return 2
		}
		fmt.Fprintf(stderr, "dive-launcher: refusing to modify unreadable or corrupt config.json: %v\n", uErr)
		return 1
	}
	res.AccessControl = updatedCfg.AccessControl

	if opts.AsJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return 0
	}
	if res.Action == "remove" {
		if res.Removed {
			fmt.Fprintf(stdout, "Removed %s policy rule for %s\n", res.Kind, res.Target)
		} else {
			fmt.Fprintf(stdout, "No %s policy rule found for %s\n", res.Kind, res.Target)
		}
		return 0
	}
	subSuffix := ""
	if res.Kind == "domain" && res.IncludeSubdomains {
		subSuffix = " (include_subdomains)"
	}
	fmt.Fprintf(stdout, "Set %s policy rule: %s -> %s%s\n", res.Kind, res.Target, strings.ToUpper(string(res.Decision)), subSuffix)
	return 0
}
