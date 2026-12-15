// Package subscriptionquota reads the quota windows of flat-rate coding
// subscriptions (GLM Coding Plan, NanoGPT, Command Code, ...) with a
// channel's own key, so the channel balance can show how full each one is.
package subscriptionquota

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
)

// Source names a quota reader. It is what a channel stores in
// other_settings.quota_source.
type Source string

const (
	SourceNone             Source = "none"
	SourceGLMZai           Source = "glm_zai"
	SourceGLMBigModel      Source = "glm_bigmodel"
	SourceNanoGPT          Source = "nanogpt"
	SourceCommandCode      Source = "commandcode"
	SourceOpenKodo         Source = "openkodo"
	SourceClaudeOAuthProxy Source = "claude_oauth_proxy"
	SourceCodexProxy       Source = "codex_proxy"
	SourceHinoki           Source = "hinoki"
)

const maxResponseBytes = 256 << 10

// maxCodexSnapshotAge is how old a Codex proxy reading may be right after a
// refresh before it counts as a failed refresh.
const maxCodexSnapshotAge = 10 * 60

type reader func(ctx context.Context, client *http.Client, baseURL, key string) ([]jsplugin.BalanceWindow, error)

var readers = map[Source]reader{
	SourceGLMZai: func(ctx context.Context, c *http.Client, _, key string) ([]jsplugin.BalanceWindow, error) {
		return readGLM(ctx, c, "https://api.z.ai", key)
	},
	SourceGLMBigModel: func(ctx context.Context, c *http.Client, _, key string) ([]jsplugin.BalanceWindow, error) {
		return readGLM(ctx, c, "https://open.bigmodel.cn", key)
	},
	SourceNanoGPT:          readNanoGPT,
	SourceCommandCode:      readCommandCode,
	SourceOpenKodo:         readOpenKodo,
	SourceClaudeOAuthProxy: readClaudeOAuthProxy,
	SourceCodexProxy:       readCodexProxy,
	SourceHinoki:           readHinoki,
}

// Resolve returns the reader a channel uses: the configured one, or, when
// none is configured, the one its base URL points at. ok is false when the
// channel has no quota to read, including an unknown configured name.
func Resolve(configured, baseURL string) (Source, bool) {
	source := Source(strings.TrimSpace(configured))
	if source == SourceNone {
		return "", false
	}
	if source != "" {
		_, ok := readers[source]
		return source, ok
	}
	switch strings.TrimSpace(baseURL) {
	case "glm-coding-plan":
		return SourceGLMBigModel, true
	case "glm-coding-plan-international":
		return SourceGLMZai, true
	}
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return "", false
	}
	switch strings.ToLower(parsed.Hostname()) {
	case "api.z.ai":
		return SourceGLMZai, true
	case "open.bigmodel.cn":
		return SourceGLMBigModel, true
	case "nano-gpt.com", "api.nano-gpt.com":
		return SourceNanoGPT, true
	case "api.commandcode.ai":
		return SourceCommandCode, true
	case "api.openkodo.ai":
		return SourceOpenKodo, true
	case "inference.hinoki.security":
		return SourceHinoki, true
	}
	return "", false
}

// Read queries the quota windows of source with key. baseURL is the
// channel's, which the proxy readers call.
func Read(ctx context.Context, client *http.Client, source Source, baseURL, key string) (jsplugin.BalanceResult, error) {
	read, ok := readers[source]
	if !ok {
		return jsplugin.BalanceResult{}, fmt.Errorf("unknown quota source %q", source)
	}
	windows, err := read(ctx, client, strings.TrimRight(strings.TrimSpace(baseURL), "/"), strings.TrimSpace(key))
	if err != nil {
		return jsplugin.BalanceResult{}, err
	}
	if len(windows) == 0 {
		return jsplugin.BalanceResult{}, errors.New("the quota response has no windows")
	}
	return jsplugin.BalanceResult{Windows: windows}, nil
}

func getJSON(ctx context.Context, client *http.Client, requestURL string, headers map[string]string, out any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxResponseBytes {
		return fmt.Errorf("quota response exceeds %d bytes", maxResponseBytes)
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("quota query status code: %d", response.StatusCode)
	}
	if err := common.Unmarshal(body, out); err != nil {
		return fmt.Errorf("invalid quota response: %w", err)
	}
	return nil
}

func bearer(key string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + key}
}

// origin is scheme://host of a base URL, for vendors whose quota path does
// not sit under the relay path.
func origin(baseURL string) (string, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("invalid base URL %q", baseURL)
	}
	return parsed.Scheme + "://" + parsed.Host, nil
}

func name(en, zh, pt string) jsplugin.LocalizedText {
	return jsplugin.LocalizedText{"en": en, "zh": zh, "pt": pt, "ptBR": pt}
}

var (
	nameFiveHours = name("5 hours", "5 小时", "5 horas")
	nameDay       = name("Day", "每日", "Dia")
	nameWeek      = name("Week", "每周", "Semana")
	nameMonth     = name("Month", "每月", "Mês")
)

func percentWindow(windowName jsplugin.LocalizedText, percent float64, resetAt int64) jsplugin.BalanceWindow {
	return jsplugin.BalanceWindow{Name: windowName, Used: percent, Limit: 100, Unit: "%", ResetAt: resetAt}
}

func millisToSeconds(ms int64) int64 {
	if ms <= 0 {
		return 0
	}
	return ms / 1000
}

func rfc3339ToSeconds(value string) int64 {
	parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
	if err != nil {
		return 0
	}
	return parsed.Unix()
}

// readGLM reads the undocumented monitor endpoint of the GLM Coding Plan. It
// takes the key without "Bearer". TOKENS_LIMIT windows report a percentage
// only; unit 3 is the 5-hour window and unit 6 the weekly one. TIME_LIMIT is
// the monthly allowance of MCP tool calls.
func readGLM(ctx context.Context, client *http.Client, host, key string) ([]jsplugin.BalanceWindow, error) {
	var response struct {
		Code    int    `json:"code"`
		Msg     string `json:"msg"`
		Success bool   `json:"success"`
		Data    struct {
			Limits []struct {
				Type          string  `json:"type"`
				Unit          int     `json:"unit"`
				Percentage    float64 `json:"percentage"`
				Usage         float64 `json:"usage"`
				CurrentValue  float64 `json:"currentValue"`
				NextResetTime int64   `json:"nextResetTime"`
			} `json:"limits"`
		} `json:"data"`
	}
	headers := map[string]string{"Authorization": key, "Accept-Language": "en-US,en"}
	if err := getJSON(ctx, client, host+"/api/monitor/usage/quota/limit", headers, &response); err != nil {
		return nil, err
	}
	if !response.Success {
		return nil, fmt.Errorf("GLM quota query failed: %s", response.Msg)
	}
	windows := make([]jsplugin.BalanceWindow, 0, len(response.Data.Limits))
	for _, limit := range response.Data.Limits {
		resetAt := millisToSeconds(limit.NextResetTime)
		switch {
		case limit.Type == "TOKENS_LIMIT" && limit.Unit == 3:
			windows = append(windows, percentWindow(nameFiveHours, limit.Percentage, resetAt))
		case limit.Type == "TOKENS_LIMIT" && limit.Unit == 6:
			windows = append(windows, percentWindow(nameWeek, limit.Percentage, resetAt))
		case limit.Type == "TOKENS_LIMIT":
			windows = append(windows, percentWindow(name("Tokens", "Tokens", "Tokens"), limit.Percentage, resetAt))
		case limit.Type == "TIME_LIMIT" && limit.Usage > 0:
			windows = append(windows, jsplugin.BalanceWindow{Name: name("MCP tools", "MCP 工具", "Ferramentas MCP"), Used: limit.CurrentValue, Limit: limit.Usage, Unit: "calls", ResetAt: resetAt})
		}
	}
	return windows, nil
}

type nanoGPTAllowance struct {
	Used      float64 `json:"used"`
	Remaining float64 `json:"remaining"`
	ResetAt   int64   `json:"resetAt"`
}

// readNanoGPT reads the documented subscription usage endpoint. Each
// allowance is null when the plan has no such limit.
func readNanoGPT(ctx context.Context, client *http.Client, baseURL, key string) ([]jsplugin.BalanceWindow, error) {
	host, err := origin(baseURL)
	if err != nil {
		return nil, err
	}
	var response struct {
		Active             bool              `json:"active"`
		DailyInputTokens   *nanoGPTAllowance `json:"dailyInputTokens"`
		WeeklyInputTokens  *nanoGPTAllowance `json:"weeklyInputTokens"`
		MonthlyInputTokens *nanoGPTAllowance `json:"monthlyInputTokens"`
		DailyImages        *nanoGPTAllowance `json:"dailyImages"`
	}
	if err := getJSON(ctx, client, host+"/api/subscription/v1/usage", bearer(key), &response); err != nil {
		return nil, err
	}
	if !response.Active {
		return nil, errors.New("the NanoGPT subscription is not active")
	}
	windows := []jsplugin.BalanceWindow{}
	for _, entry := range []struct {
		name      jsplugin.LocalizedText
		unit      string
		allowance *nanoGPTAllowance
	}{
		{name("Day · input", "每日 · 输入", "Dia · entrada"), "tokens", response.DailyInputTokens},
		{name("Week · input", "每周 · 输入", "Semana · entrada"), "tokens", response.WeeklyInputTokens},
		{name("Month · input", "每月 · 输入", "Mês · entrada"), "tokens", response.MonthlyInputTokens},
		{name("Day · images", "每日 · 图片", "Dia · imagens"), "images", response.DailyImages},
	} {
		if entry.allowance == nil {
			continue
		}
		allowance := entry.allowance
		windows = append(windows, jsplugin.BalanceWindow{Name: entry.name, Used: allowance.Used, Limit: allowance.Used + allowance.Remaining, Unit: entry.unit, ResetAt: millisToSeconds(allowance.ResetAt)})
	}
	return windows, nil
}

// readCommandCode reads the spend windows of a Command Code plan, metered in
// US dollars.
func readCommandCode(ctx context.Context, client *http.Client, _, key string) ([]jsplugin.BalanceWindow, error) {
	type spendWindow struct {
		Used    float64 `json:"used"`
		Cap     float64 `json:"cap"`
		ResetAt int64   `json:"resetAt"`
	}
	var response struct {
		WindowLimits struct {
			FiveHour *spendWindow `json:"fiveHour"`
			Weekly   *spendWindow `json:"weekly"`
		} `json:"windowLimits"`
	}
	if err := getJSON(ctx, client, "https://api.commandcode.ai/alpha/billing/credits", bearer(key), &response); err != nil {
		return nil, err
	}
	windows := []jsplugin.BalanceWindow{}
	for _, entry := range []struct {
		name   jsplugin.LocalizedText
		window *spendWindow
	}{{nameFiveHours, response.WindowLimits.FiveHour}, {nameWeek, response.WindowLimits.Weekly}} {
		if entry.window == nil || entry.window.Cap <= 0 {
			continue
		}
		windows = append(windows, jsplugin.BalanceWindow{Name: entry.name, Used: entry.window.Used, Limit: entry.window.Cap, Unit: "USD", ResetAt: millisToSeconds(entry.window.ResetAt)})
	}
	return windows, nil
}

// readOpenKodo reads the endpoint OpenKodo documents for quota plugins.
// Amounts are in micro-dollars.
func readOpenKodo(ctx context.Context, client *http.Client, _, key string) ([]jsplugin.BalanceWindow, error) {
	var response struct {
		Cost5hMicros           float64 `json:"cost_5h_micros"`
		Cost7dMicros           float64 `json:"cost_7d_micros"`
		CreditsPer5hMicros     float64 `json:"credits_per_5h_micros"`
		CreditsPerWeekMicros   float64 `json:"credits_per_week_micros"`
		CreditsIncludedMicros  float64 `json:"credits_included_micros"`
		CreditsRemainingMicros float64 `json:"credits_remaining_micros"`
		Resets5hAt             string  `json:"resets_5h_at"`
		Resets7dAt             string  `json:"resets_7d_at"`
		PeriodEnd              string  `json:"period_end"`
	}
	if err := getJSON(ctx, client, "https://api.openkodo.ai/api/plugin/usage", bearer(key), &response); err != nil {
		return nil, err
	}
	const micros = 1_000_000
	windows := []jsplugin.BalanceWindow{}
	if response.CreditsPer5hMicros > 0 {
		windows = append(windows, jsplugin.BalanceWindow{Name: nameFiveHours, Used: response.Cost5hMicros / micros, Limit: response.CreditsPer5hMicros / micros, Unit: "USD", ResetAt: rfc3339ToSeconds(response.Resets5hAt)})
	}
	if response.CreditsPerWeekMicros > 0 {
		windows = append(windows, jsplugin.BalanceWindow{Name: nameWeek, Used: response.Cost7dMicros / micros, Limit: response.CreditsPerWeekMicros / micros, Unit: "USD", ResetAt: rfc3339ToSeconds(response.Resets7dAt)})
	}
	if response.CreditsIncludedMicros > 0 {
		used := (response.CreditsIncludedMicros - response.CreditsRemainingMicros) / micros
		windows = append(windows, jsplugin.BalanceWindow{Name: nameMonth, Used: max(used, 0), Limit: response.CreditsIncludedMicros / micros, Unit: "USD", ResetAt: rfc3339ToSeconds(response.PeriodEnd)})
	}
	return windows, nil
}

// readClaudeOAuthProxy reads the Claude subscription usage that a Claude Code
// OAuth proxy forwards at /api/oauth/usage, as Claude Code's /usage does.
func readClaudeOAuthProxy(ctx context.Context, client *http.Client, baseURL, key string) ([]jsplugin.BalanceWindow, error) {
	type utilization struct {
		Utilization float64 `json:"utilization"`
		ResetsAt    string  `json:"resets_at"`
	}
	var response struct {
		FiveHour       *utilization `json:"five_hour"`
		SevenDay       *utilization `json:"seven_day"`
		SevenDayOpus   *utilization `json:"seven_day_opus"`
		SevenDaySonnet *utilization `json:"seven_day_sonnet"`
	}
	headers := bearer(key)
	headers["x-api-key"] = key
	if err := getJSON(ctx, client, baseURL+"/api/oauth/usage", headers, &response); err != nil {
		return nil, err
	}
	windows := []jsplugin.BalanceWindow{}
	for _, entry := range []struct {
		name   jsplugin.LocalizedText
		window *utilization
	}{
		{nameFiveHours, response.FiveHour},
		{nameWeek, response.SevenDay},
		{name("Week · Opus", "每周 · Opus", "Semana · Opus"), response.SevenDayOpus},
		{name("Week · Sonnet", "每周 · Sonnet", "Semana · Sonnet"), response.SevenDaySonnet},
	} {
		if entry.window == nil {
			continue
		}
		windows = append(windows, percentWindow(entry.name, entry.window.Utilization, rfc3339ToSeconds(entry.window.ResetsAt)))
	}
	return windows, nil
}

// readCodexProxy reads the plan limits a Codex proxy scrapes from the
// x-codex-* headers. refresh=true makes the proxy send a minimal request
// for fresh headers, which costs a little quota; without it the snapshot is
// from the proxy's last real call, possibly days old. A window whose reset
// has passed is still reported empty, which it is.
func readCodexProxy(ctx context.Context, client *http.Client, baseURL, key string) ([]jsplugin.BalanceWindow, error) {
	type limit struct {
		UsedPercent   float64 `json:"used_percent"`
		WindowMinutes int     `json:"window_minutes"`
		ResetAt       int64   `json:"reset_at"`
	}
	var response struct {
		Primary    *limit `json:"primary"`
		Secondary  *limit `json:"secondary"`
		CapturedAt int64  `json:"captured_at"`
	}
	if err := getJSON(ctx, client, baseURL+"/usage?refresh=true", bearer(key), &response); err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	// A proxy whose refresh fails still answers with its last snapshot.
	if response.CapturedAt > 0 && now-response.CapturedAt > maxCodexSnapshotAge {
		return nil, fmt.Errorf("the Codex proxy could not refresh its usage; its last reading is from %s", time.Unix(response.CapturedAt, 0).UTC().Format(time.RFC3339))
	}
	windows := []jsplugin.BalanceWindow{}
	for _, window := range []*limit{response.Primary, response.Secondary} {
		if window == nil {
			continue
		}
		windowName := name(fmt.Sprintf("%d min", window.WindowMinutes), fmt.Sprintf("%d 分钟", window.WindowMinutes), fmt.Sprintf("%d min", window.WindowMinutes))
		switch window.WindowMinutes {
		case 300:
			windowName = nameFiveHours
		case 10080:
			windowName = nameWeek
		}
		used, resetAt := window.UsedPercent, window.ResetAt
		if resetAt > 0 && resetAt <= now {
			used, resetAt = 0, 0
		}
		windows = append(windows, percentWindow(windowName, used, resetAt))
	}
	return windows, nil
}

// readHinoki reads the subscription windows of the Hinoki inference API.
func readHinoki(ctx context.Context, client *http.Client, baseURL, key string) ([]jsplugin.BalanceWindow, error) {
	type window struct {
		UsedPercent float64 `json:"used_percent"`
		ResetsAt    string  `json:"resets_at"`
	}
	var response struct {
		Subscription *struct {
			window
			Period string  `json:"period"`
			Week   *window `json:"week"`
		} `json:"subscription"`
	}
	if err := getJSON(ctx, client, baseURL+"/v1/usage", bearer(key), &response); err != nil {
		return nil, err
	}
	if response.Subscription == nil {
		return nil, errors.New("the Hinoki key has no subscription")
	}
	periodName := nameDay
	if response.Subscription.Period != "daily" {
		periodName = name(response.Subscription.Period, response.Subscription.Period, response.Subscription.Period)
	}
	windows := []jsplugin.BalanceWindow{percentWindow(periodName, response.Subscription.UsedPercent, rfc3339ToSeconds(response.Subscription.ResetsAt))}
	if response.Subscription.Week != nil {
		windows = append(windows, percentWindow(nameWeek, response.Subscription.Week.UsedPercent, rfc3339ToSeconds(response.Subscription.Week.ResetsAt)))
	}
	return windows, nil
}
