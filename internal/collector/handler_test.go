package collector

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/giovannirco/cpa-prometheus-plugin/internal/quota"
)

func TestMetricsHandlerPrometheusText(t *testing.T) {
	c := New("0.1.0")
	c.ObserveUsage(UsageRecord{
		Provider: "codex",
		Model:    "gpt-5.5",
		Latency:  2 * time.Second,
		Detail:   TokenDetail{InputTokens: 3, OutputTokens: 7, TotalTokens: 10},
	})
	c.ApplyQuota([]quota.Account{{
		Provider:  "codex",
		AuthIndex: "idx-1",
		Supported: true,
		Windows: []quota.Window{{
			ID:             "primary",
			UsedRatio:      0.1,
			RemainingRatio: 0.9,
			ResetUnix:      1_800_000_000,
		}},
		FetchedAt: time.Unix(1_800_000_000, 0).UTC(),
	}})
	c.ApplyCredentials([]quota.Credential{{Provider: "codex", Status: "active"}})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	c.ManagementMetricsHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "text/plain") {
		t.Fatalf("Content-Type = %q, want prometheus text", ct)
	}
	body, err := io.ReadAll(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, name := range []string{
		"cliproxy_info",
		"cliproxy_up",
		"cliproxy_credentials",
		"cliproxy_models_seen",
		"cliproxy_requests_total",
		"cliproxy_tokens_total",
		"cliproxy_request_duration_seconds",
		"cliproxy_quota_used_ratio",
		"cliproxy_quota_remaining_ratio",
		"cliproxy_quota_reset_timestamp_seconds",
		"cliproxy_quota_last_success_timestamp_seconds",
		"cliproxy_quota_poll_interval_seconds",
		"cliproxy_last_request_timestamp_seconds",
	} {
		if !strings.Contains(text, name) {
			t.Fatalf("handler body missing %s:\n%s", name, text)
		}
	}
}

// HOO-7 and SCR-110: the scrape must name a Codex window from its explicit
// duration and keep used, remaining, and reset samples under that label.
func TestMetricsHandlerScrapesCodexWindowLabelsAndSamples(t *testing.T) {
	weekly := quota.ParseWindows("codex", []byte(`{"plan_type":"pro","rate_limit":{"primary_window":{"used_percent":49,"limit_window_seconds":604800,"reset_after_seconds":155809,"reset_at":1790426679},"secondary_window":null}}`))
	neutral := quota.ParseWindows("codex", []byte(`{"rate_limit":{"primary_window":{"used_percent":40,"reset_at":1700000400},"secondary_window":{"used_percent":10,"reset_at":1700000800}}}`))
	c := New("0.2.4")
	fetched := time.Unix(1_790_000_000, 0).UTC()
	c.ApplyQuota([]quota.Account{
		{Provider: "codex", AuthIndex: "weekly", Supported: true, Windows: weekly, FetchedAt: fetched},
		{Provider: "codex", AuthIndex: "slot", Supported: true, Windows: neutral, FetchedAt: fetched},
	})

	rec := httptest.NewRecorder()
	c.ManagementMetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	text := rec.Body.String()
	if strings.Contains(text, `window="five_hour"`) {
		t.Fatalf("unexpected five_hour label in exposition:\n%s", text)
	}
	for _, want := range []struct {
		metric, account, window string
		value                   float64
	}{
		{"cliproxy_quota_used_ratio", "weekly", "seven_day", 0.49},
		{"cliproxy_quota_remaining_ratio", "weekly", "seven_day", 0.51},
		{"cliproxy_quota_reset_timestamp_seconds", "weekly", "seven_day", 1790426679},
		{"cliproxy_quota_used_ratio", "slot", "primary", 0.4},
		{"cliproxy_quota_remaining_ratio", "slot", "primary", 0.6},
		{"cliproxy_quota_reset_timestamp_seconds", "slot", "primary", 1700000400},
		{"cliproxy_quota_used_ratio", "slot", "secondary", 0.1},
		{"cliproxy_quota_remaining_ratio", "slot", "secondary", 0.9},
		{"cliproxy_quota_reset_timestamp_seconds", "slot", "secondary", 1700000800},
	} {
		got, ok := scrapeGauge(text, want.metric, want.account, want.window)
		if !ok || got != want.value {
			t.Fatalf("%s auth_index=%s window=%s = %v ok=%v, want %v:\n%s", want.metric, want.account, want.window, got, ok, want.value, text)
		}
	}
}

func scrapeGauge(text, name, authIndex, window string) (float64, bool) {
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, name+"{") {
			continue
		}
		if !strings.Contains(line, `auth_index="`+authIndex+`"`) || !strings.Contains(line, `window="`+window+`"`) {
			continue
		}
		i := strings.LastIndex(line, " ")
		if i < 0 {
			continue
		}
		v, err := strconv.ParseFloat(line[i+1:], 64)
		if err != nil {
			continue
		}
		return v, true
	}
	return 0, false
}
