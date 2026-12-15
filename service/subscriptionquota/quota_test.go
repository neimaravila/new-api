package subscriptionquota

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// vendorStub answers every request with one body and keeps the request, so
// a test sees the URL and auth header a reader sends.
type vendorStub struct {
	body    string
	request *http.Request
}

func (s *vendorStub) RoundTrip(request *http.Request) (*http.Response, error) {
	s.request = request
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(s.body)), Header: http.Header{}}, nil
}

func TestResolve(t *testing.T) {
	cases := []struct {
		configured, baseURL string
		want                Source
		ok                  bool
	}{
		{"", "https://api.z.ai/api/anthropic", SourceGLMZai, true},
		{"", "glm-coding-plan", SourceGLMBigModel, true},
		{"", "https://open.bigmodel.cn/api/anthropic", SourceGLMBigModel, true},
		{"", "https://nano-gpt.com/api", SourceNanoGPT, true},
		{"", "https://api.commandcode.ai/provider", SourceCommandCode, true},
		{"", "https://api.openkodo.ai", SourceOpenKodo, true},
		{"", "https://inference.hinoki.security", SourceHinoki, true},
		{"", "http://172.24.0.1:8787", "", false},
		{"", "", "", false},
		{"claude_oauth_proxy", "http://172.24.0.1:8787", SourceClaudeOAuthProxy, true},
		{"none", "https://api.z.ai/api/anthropic", "", false},
		{"no_such_vendor", "https://api.z.ai/api/anthropic", "no_such_vendor", false},
	}
	for _, tc := range cases {
		got, ok := Resolve(tc.configured, tc.baseURL)
		assert.Equal(t, tc.ok, ok, "%q %q", tc.configured, tc.baseURL)
		if tc.ok {
			assert.Equal(t, tc.want, got, "%q %q", tc.configured, tc.baseURL)
		}
	}
}

func TestReadVendors(t *testing.T) {
	future := time.Now().Add(time.Hour).Unix()
	cases := []struct {
		name       string
		source     Source
		baseURL    string
		body       string
		wantURL    string
		wantAuth   string
		wantWindow []jsplugin.BalanceWindow
	}{
		{
			name:     "GLM takes the key without Bearer and splits windows by unit",
			source:   SourceGLMZai,
			baseURL:  "https://api.z.ai/api/anthropic",
			body:     `{"code":200,"success":true,"data":{"limits":[{"type":"TOKENS_LIMIT","unit":6,"percentage":15,"nextResetTime":1797543171984},{"type":"TOKENS_LIMIT","unit":3,"percentage":5,"nextResetTime":1797368634182},{"type":"TIME_LIMIT","unit":5,"usage":4000,"currentValue":10,"nextResetTime":1798061571984}]}}`,
			wantURL:  "https://api.z.ai/api/monitor/usage/quota/limit",
			wantAuth: "key",
			wantWindow: []jsplugin.BalanceWindow{
				{Name: nameWeek, Used: 15, Limit: 100, Unit: "%", ResetAt: 1797543171},
				{Name: nameFiveHours, Used: 5, Limit: 100, Unit: "%", ResetAt: 1797368634},
				{Name: name("MCP tools", "MCP 工具", "Ferramentas MCP"), Used: 10, Limit: 4000, Unit: "calls", ResetAt: 1798061571},
			},
		},
		{
			name:     "NanoGPT skips null allowances",
			source:   SourceNanoGPT,
			baseURL:  "https://nano-gpt.com/api",
			body:     `{"active":true,"dailyInputTokens":null,"weeklyInputTokens":{"used":13126937,"remaining":46873063,"resetAt":1797811200000},"dailyImages":{"used":0,"remaining":100,"resetAt":1797379200000}}`,
			wantURL:  "https://nano-gpt.com/api/subscription/v1/usage",
			wantAuth: "Bearer key",
			wantWindow: []jsplugin.BalanceWindow{
				{Name: name("Week · input", "每周 · 输入", "Semana · entrada"), Used: 13126937, Limit: 60000000, Unit: "tokens", ResetAt: 1797811200},
				{Name: name("Day · images", "每日 · 图片", "Dia · imagens"), Used: 0, Limit: 100, Unit: "images", ResetAt: 1797379200},
			},
		},
		{
			name:     "Command Code windows are dollars",
			source:   SourceCommandCode,
			body:     `{"windowLimits":{"fiveHour":{"used":0.5,"cap":14,"resetAt":1797370223205},"weekly":{"used":2.5,"cap":35,"resetAt":1797883427989}}}`,
			wantURL:  "https://api.commandcode.ai/alpha/billing/credits",
			wantAuth: "Bearer key",
			wantWindow: []jsplugin.BalanceWindow{
				{Name: nameFiveHours, Used: 0.5, Limit: 14, Unit: "USD", ResetAt: 1797370223},
				{Name: nameWeek, Used: 2.5, Limit: 35, Unit: "USD", ResetAt: 1797883427},
			},
		},
		{
			name:     "OpenKodo converts micro-dollars",
			source:   SourceOpenKodo,
			body:     `{"cost_5h_micros":2000000,"cost_7d_micros":3000000,"credits_per_5h_micros":40000000,"credits_per_week_micros":60000000,"credits_included_micros":250000000,"credits_remaining_micros":240000000,"resets_5h_at":"2026-12-15T19:49:59Z","resets_7d_at":"2026-12-22T14:49:59Z","period_end":"2027-01-15T14:49:59Z"}`,
			wantURL:  "https://api.openkodo.ai/api/plugin/usage",
			wantAuth: "Bearer key",
			wantWindow: []jsplugin.BalanceWindow{
				{Name: nameFiveHours, Used: 2, Limit: 40, Unit: "USD", ResetAt: 1797364199},
				{Name: nameWeek, Used: 3, Limit: 60, Unit: "USD", ResetAt: 1797950999},
				{Name: nameMonth, Used: 10, Limit: 250, Unit: "USD", ResetAt: 1800024599},
			},
		},
		{
			name:     "Claude OAuth proxy keeps only the windows it reports",
			source:   SourceClaudeOAuthProxy,
			baseURL:  "http://172.24.0.1:8787/",
			body:     `{"five_hour":null,"seven_day":{"utilization":95.0,"resets_at":"2026-12-18T17:00:00.174925+00:00"},"seven_day_opus":null}`,
			wantURL:  "http://172.24.0.1:8787/api/oauth/usage",
			wantAuth: "Bearer key",
			wantWindow: []jsplugin.BalanceWindow{
				{Name: nameWeek, Used: 95, Limit: 100, Unit: "%", ResetAt: 1797613200},
			},
		},
		{
			name:     "Codex proxy empties a window whose reset has passed",
			source:   SourceCodexProxy,
			baseURL:  "http://172.24.0.1:1455",
			body:     `{"primary":{"used_percent":6,"window_minutes":300,"reset_at":1796681534},"secondary":{"used_percent":1,"window_minutes":10080,"reset_at":` + strconv.FormatInt(future, 10) + `},"captured_at":` + strconv.FormatInt(time.Now().Unix(), 10) + `}`,
			wantURL:  "http://172.24.0.1:1455/usage?refresh=true",
			wantAuth: "Bearer key",
			wantWindow: []jsplugin.BalanceWindow{
				{Name: nameFiveHours, Used: 0, Limit: 100, Unit: "%"},
				{Name: nameWeek, Used: 1, Limit: 100, Unit: "%", ResetAt: future},
			},
		},
		{
			name:     "Hinoki reports the daily and weekly subscription",
			source:   SourceHinoki,
			baseURL:  "https://inference.hinoki.security",
			body:     `{"subscription":{"period":"daily","used_percent":3,"resets_at":"2026-12-15T20:00:00.000Z","week":{"used_percent":1,"resets_at":"2026-12-19T20:00:00.000Z"}}}`,
			wantURL:  "https://inference.hinoki.security/v1/usage",
			wantAuth: "Bearer key",
			wantWindow: []jsplugin.BalanceWindow{
				{Name: nameDay, Used: 3, Limit: 100, Unit: "%", ResetAt: 1797364800},
				{Name: nameWeek, Used: 1, Limit: 100, Unit: "%", ResetAt: 1797710400},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &vendorStub{body: tc.body}
			result, err := Read(context.Background(), &http.Client{Transport: stub}, tc.source, tc.baseURL, " key ")
			require.NoError(t, err)
			assert.Equal(t, tc.wantURL, stub.request.URL.String())
			assert.Equal(t, tc.wantAuth, stub.request.Header.Get("Authorization"))
			assert.Nil(t, result.Amount, "a quota carries no amount, so the badge shows how full it is")
			assert.Equal(t, tc.wantWindow, result.Windows)
		})
	}
}

func TestReadRejectsEmptyInactiveAndStale(t *testing.T) {
	stub := &vendorStub{body: `{"active":false}`}
	_, err := Read(context.Background(), &http.Client{Transport: stub}, SourceNanoGPT, "https://nano-gpt.com/api", "key")
	require.Error(t, err)

	// A Codex proxy whose refresh failed answers with its last, old reading.
	stub = &vendorStub{body: `{"primary":{"used_percent":6,"window_minutes":300,"reset_at":1796681534},"captured_at":1796663717}`}
	_, err = Read(context.Background(), &http.Client{Transport: stub}, SourceCodexProxy, "http://proxy", "key")
	require.ErrorContains(t, err, "could not refresh")

	stub = &vendorStub{body: `{"five_hour":null,"seven_day":null}`}
	_, err = Read(context.Background(), &http.Client{Transport: stub}, SourceClaudeOAuthProxy, "http://proxy", "key")
	require.Error(t, err)
}
