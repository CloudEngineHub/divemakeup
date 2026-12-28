package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/web-casa/divemakeup/internal/config"
)

func TestV0101PolicyCLIRoundTripAndValidation(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")

	// Empty list initially.
	var out, errBuf bytes.Buffer
	if code := runPolicyCLI(policyCLIOptions{List: true, AsJSON: true, ConfigPath: cfgPath}, &out, &errBuf); code != 0 {
		t.Fatalf("initial list failed: code=%d stderr=%s", code, errBuf.String())
	}

	// Allow app (normalized to lowercase).
	out.Reset()
	errBuf.Reset()
	if code := runPolicyCLI(policyCLIOptions{AllowAppSet: true, AllowApp: "Slack", AsJSON: true, ConfigPath: cfgPath}, &out, &errBuf); code != 0 {
		t.Fatalf("allow-app failed: code=%d stderr=%s", code, errBuf.String())
	}

	// Allow parent domain with subdomains, then deny specific subdomain.
	out.Reset()
	errBuf.Reset()
	if code := runPolicyCLI(policyCLIOptions{AllowDomainSet: true, AllowDomain: "https://Example.COM/home", IncludeSubdomains: true, ConfigPath: cfgPath}, &out, &errBuf); code != 0 {
		t.Fatalf("allow-domain failed: code=%d stderr=%s", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := runPolicyCLI(policyCLIOptions{DenyDomainSet: true, DenyDomain: "pay.example.com.", ConfigPath: cfgPath}, &out, &errBuf); code != 0 {
		t.Fatalf("deny-domain failed: code=%d stderr=%s", code, errBuf.String())
	}

	// List JSON round-trip.
	out.Reset()
	errBuf.Reset()
	if code := runPolicyCLI(policyCLIOptions{List: true, AsJSON: true, ConfigPath: cfgPath}, &out, &errBuf); code != 0 {
		t.Fatalf("list failed: code=%d stderr=%s", code, errBuf.String())
	}
	var ac config.AccessControlConfig
	if err := json.Unmarshal(out.Bytes(), &ac); err != nil {
		t.Fatalf("unmarshal policy list: %v (%s)", err, out.String())
	}
	if len(ac.AppRules) != 1 || ac.AppRules[0].Target != "slack" || ac.AppRules[0].Decision != config.AccessDecisionAllow {
		t.Fatalf("unexpected app rules: %+v", ac.AppRules)
	}
	if len(ac.DomainRules) != 2 || ac.DomainRules[0].Target != "example.com" || !ac.DomainRules[0].IncludeSubdomains ||
		ac.DomainRules[1].Target != "pay.example.com" || ac.DomainRules[1].Decision != config.AccessDecisionDeny {
		t.Fatalf("unexpected domain rules: %+v", ac.DomainRules)
	}

	// Remove app and domain rules.
	out.Reset()
	errBuf.Reset()
	if code := runPolicyCLI(policyCLIOptions{RemoveAppSet: true, RemoveApp: "slack", AsJSON: true, ConfigPath: cfgPath}, &out, &errBuf); code != 0 {
		t.Fatalf("remove-app failed: code=%d stderr=%s", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := runPolicyCLI(policyCLIOptions{RemoveDomainSet: true, RemoveDomain: "pay.example.com", AsJSON: true, ConfigPath: cfgPath}, &out, &errBuf); code != 0 {
		t.Fatalf("remove-domain failed: code=%d stderr=%s", code, errBuf.String())
	}

	store, err := config.NewStore(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Config.AccessControl.AppRules) != 0 || len(loaded.Config.AccessControl.DomainRules) != 1 {
		t.Fatalf("unexpected persisted rules after removal: %+v", loaded.Config.AccessControl)
	}

	// Reject explicit empty target, conflicting flags, and stray --policy-include-subdomains.
	badOpts := []policyCLIOptions{
		{AllowAppSet: true, AllowApp: "", ConfigPath: cfgPath},
		{AllowAppSet: true, AllowApp: "a", DenyAppSet: true, DenyApp: "b", ConfigPath: cfgPath},
		{List: true, IncludeSubdomains: true, ConfigPath: cfgPath},
		{DenyDomainSet: true, DenyDomain: "*.example.com", ConfigPath: cfgPath},
	}
	for i, opt := range badOpts {
		out.Reset()
		errBuf.Reset()
		if code := runPolicyCLI(opt, &out, &errBuf); code != 2 {
			t.Fatalf("badOpts[%d]: expected exit 2, got %d (stderr=%s)", i, code, errBuf.String())
		}
	}
}

func TestV0101PolicyCLIConcurrentUpsertsPreserveAllRules(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan string, workers*2)
	for i := 0; i < workers; i++ {
		i := i
		wg.Add(2)
		go func() {
			defer wg.Done()
			var out, errBuf bytes.Buffer
			app := fmt.Sprintf("app-%02d", i)
			if code := runPolicyCLI(policyCLIOptions{AllowAppSet: true, AllowApp: app, ConfigPath: cfgPath}, &out, &errBuf); code != 0 {
				errs <- fmt.Sprintf("allow-app %s failed: code=%d stderr=%s", app, code, errBuf.String())
			}
		}()
		go func() {
			defer wg.Done()
			var out, errBuf bytes.Buffer
			dom := fmt.Sprintf("site-%02d.example.com", i)
			if code := runPolicyCLI(policyCLIOptions{DenyDomainSet: true, DenyDomain: dom, ConfigPath: cfgPath}, &out, &errBuf); code != 0 {
				errs <- fmt.Sprintf("deny-domain %s failed: code=%d stderr=%s", dom, code, errBuf.String())
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
	store, err := config.NewStore(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Config.AccessControl.AppRules) != workers {
		t.Fatalf("lost app rules under concurrent updates: got %d want %d (%+v)", len(loaded.Config.AccessControl.AppRules), workers, loaded.Config.AccessControl.AppRules)
	}
	if len(loaded.Config.AccessControl.DomainRules) != workers {
		t.Fatalf("lost domain rules under concurrent updates: got %d want %d (%+v)", len(loaded.Config.AccessControl.DomainRules), workers, loaded.Config.AccessControl.DomainRules)
	}
}
