package web

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestSearchFieldCSSUsesContainedIconAndTouchTargets(t *testing.T) {
	data, err := os.ReadFile("static/pages.css")
	if err != nil {
		t.Fatalf("read pages.css: %v", err)
	}
	css := string(data)
	iconPattern := regexp.MustCompile(`(?ms)^\.search-field \.icon \{\n(.*?)^\}`)
	iconRules := iconPattern.FindAllStringSubmatch(css, -1)
	if len(iconRules) != 1 {
		t.Fatalf("search icon top-level definitions = %d, want 1", len(iconRules))
	}
	for _, declaration := range []string{
		"position: absolute;",
		"top: 50%;",
		"left: 10px;",
		"pointer-events: none;",
		"transform: translateY(-50%);",
	} {
		if !strings.Contains(iconRules[0][1], declaration) {
			t.Errorf("search icon rule missing %q", declaration)
		}
	}
	if count := strings.Count(css, ".search-field input {"); count != 2 {
		t.Errorf("search input definitions = %d, want base and mobile rules only", count)
	}
	_, mobileCSS, found := strings.Cut(css, "@media (max-width: 840px) {")
	if !found {
		t.Fatal("mobile toolbar media query missing")
	}
	for _, rule := range []string{
		"  .search-field input {\n    min-height: var(--touch-target);",
		"  .filter-chip {\n    justify-content: center;\n    gap: 5px;\n    min-width: var(--touch-target);\n    min-height: var(--touch-target);",
	} {
		if !strings.Contains(mobileCSS, rule) {
			t.Errorf("mobile touch target rule missing %q", rule)
		}
	}
}

func TestPublicShellCSSHasSingleCanonicalLocation(t *testing.T) {
	appData, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	pagesData, err := os.ReadFile("static/pages.css")
	if err != nil {
		t.Fatalf("read pages.css: %v", err)
	}
	appCSS := string(appData)
	pagesCSS := string(pagesData)
	for _, selector := range []string{
		".public-body .auth-header {",
		".public-body .auth-main {",
	} {
		if strings.Contains(appCSS, selector) {
			t.Errorf("app.css contains page-level selector %q", selector)
		}
		pattern := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(selector))
		if count := len(pattern.FindAllStringIndex(pagesCSS, -1)); count != 1 {
			t.Errorf("%s top-level definitions in pages.css = %d, want 1", selector, count)
		}
	}
	if !strings.Contains(pagesCSS, "justify-content: flex-start;") {
		t.Error("canonical public auth-main is missing justify-content: flex-start")
	}
}

func TestPublicCSSHasSingleCanonicalDefinitions(t *testing.T) {
	data, err := os.ReadFile("static/pages.css")
	if err != nil {
		t.Fatalf("read pages.css: %v", err)
	}
	css := string(data)
	for _, selector := range []string{
		".public-hero {",
		".public-monitor {",
		".public-monitor-list {",
		".public-uptime {",
		".public-history-bars {",
		".public-powered {",
	} {
		pattern := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(selector))
		if count := len(pattern.FindAllStringIndex(css, -1)); count != 1 {
			t.Fatalf("%s top-level definitions = %d, want 1", selector, count)
		}
	}
}
