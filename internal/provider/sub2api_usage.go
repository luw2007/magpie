package provider

// Local sub2api usage is an optional source of the quotas behind custom
// providers. Magpie asks sub2api's admin API directly so every upstream window
// is preserved; the older local summary script omitted five-hour windows.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

type sub2APIAccount struct {
	ID       int            `json:"id"`
	Name     string         `json:"name"`
	Platform string         `json:"platform"`
	Type     string         `json:"type"`
	Extra    map[string]any `json:"extra"`
}

type sub2APIAccounts struct {
	Items []sub2APIAccount `json:"items"`
	Total int              `json:"total"`
}

type sub2APIWindow struct {
	Name        string        `json:"-"`
	Span        time.Duration `json:"-"`
	Utilization float64       `json:"utilization"`
	ResetsAt    time.Time     `json:"resets_at"`
	reported    bool
}

func (w *sub2APIWindow) UnmarshalJSON(body []byte) error {
	var wire struct {
		Used  *float64  `json:"utilization"`
		Reset time.Time `json:"resets_at"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return err
	}
	w.ResetsAt, w.reported = wire.Reset, wire.Used != nil
	if wire.Used != nil {
		w.Utilization = *wire.Used
	}
	return nil
}

type sub2APIUsage struct {
	AccountID   int            `json:"-"`
	AccountName string         `json:"-"`
	FiveHour    *sub2APIWindow `json:"five_hour"`
	SevenDay    *sub2APIWindow `json:"seven_day"`
	Windows     []sub2APIWindow
}

func sub2APIGet(ctx context.Context, url, key string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("x-api-key", key)
	req.Header.Set("Accept", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return &accountStatusError{status: res.StatusCode}
	}
	var envelope struct {
		Code int             `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return err
	}
	if envelope.Code != 0 {
		return fmt.Errorf("usage API reported error code %d", envelope.Code)
	}
	return json.Unmarshal(envelope.Data, dst)
}

func fetchGoogleQuota(ctx context.Context, source UsageSource, credential, authIndex string) (sub2APIUsage, error) {
	data := map[string]string{}
	if source.Project != "" {
		data["project"] = source.Project
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return sub2APIUsage{}, err
	}
	body := map[string]any{
		"authIndex": authIndex, "method": "POST",
		"url":    "https://daily-cloudcode-pa.googleapis.com/v1internal:retrieveUserQuotaSummary",
		"header": map[string]string{"Authorization": "Bearer $TOKEN$", "Content-Type": "application/json", "User-Agent": "antigravity/cli/1.0.13 (aidev_client; os_type=darwin; arch=arm64)"},
		"data":   string(encoded),
	}
	var envelope struct {
		Body json.RawMessage `json:"body"`
	}
	if err := usageJSON(ctx, http.MethodPost, strings.TrimRight(source.BaseURL, "/")+"/v0/management/api-call", "Bearer "+credential, body, &envelope); err != nil {
		return sub2APIUsage{}, err
	}
	var quota struct {
		Groups []struct {
			DisplayName string `json:"displayName"`
			Buckets     []struct {
				Window    string    `json:"window"`
				Remaining *float64  `json:"remainingFraction"`
				Reset     time.Time `json:"resetTime"`
			} `json:"buckets"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(envelope.Body, &quota); err != nil {
		var encoded string
		if json.Unmarshal(envelope.Body, &encoded) != nil || json.Unmarshal([]byte(encoded), &quota) != nil {
			return sub2APIUsage{}, err
		}
	}
	var out sub2APIUsage
	for _, group := range quota.Groups {
		for _, bucket := range group.Buckets {
			name, span := "", time.Duration(0)
			switch bucket.Window {
			case "5h":
				name, span = group.DisplayName+" · 5 hours", 5*time.Hour
			case "weekly":
				name, span = group.DisplayName+" · 7 days", 7*24*time.Hour
			}
			if name != "" {
				if bucket.Remaining != nil {
					out.Windows = append(out.Windows, sub2APIWindow{Name: name, Span: span, Utilization: (1 - *bucket.Remaining) * 100, ResetsAt: bucket.Reset, reported: true})
				}
			}
		}
	}
	if len(out.Windows) == 0 {
		return sub2APIUsage{}, os.ErrNotExist
	}
	return out, nil
}

func fetchGLMQuota(ctx context.Context, source UsageSource, credential string) (sub2APIUsage, error) {
	var quota struct {
		Data struct {
			Limits []struct {
				Type        string   `json:"type"`
				Unit        int      `json:"unit"`
				Used        *float64 `json:"percentage"`
				ResetMillis int64    `json:"nextResetTime"`
			} `json:"limits"`
		} `json:"data"`
	}
	endpoint := "https://open.bigmodel.cn/api/monitor/usage/quota/limit"
	if source.BaseURL != "" {
		endpoint = strings.TrimRight(source.BaseURL, "/") + "/api/monitor/usage/quota/limit"
	}
	if err := usageJSON(ctx, http.MethodGet, endpoint, credential, nil, &quota); err != nil {
		return sub2APIUsage{}, err
	}
	var out sub2APIUsage
	for _, limit := range quota.Data.Limits {
		if limit.Type != "TOKENS_LIMIT" || limit.Used == nil || limit.ResetMillis <= 0 {
			continue
		}
		w := &sub2APIWindow{Utilization: *limit.Used, ResetsAt: time.UnixMilli(limit.ResetMillis), reported: true}
		switch limit.Unit {
		case 3:
			out.FiveHour = w
		case 6:
			out.SevenDay = w
		}
	}
	return out, nil
}
func fetchDeepSeekBalance(ctx context.Context, source UsageSource, credential string) (SubscriptionQuota, error) {
	var payload struct {
		BalanceInfos []struct {
			Currency string `json:"currency"`
			Total    string `json:"total_balance"`
		} `json:"balance_infos"`
	}
	endpoint := "https://api.deepseek.com/user/balance"
	if source.BaseURL != "" {
		endpoint = strings.TrimRight(source.BaseURL, "/") + "/user/balance"
	}
	if err := usageJSON(ctx, http.MethodGet, endpoint, "Bearer "+credential, nil, &payload); err != nil {
		return SubscriptionQuota{}, err
	}
	if len(payload.BalanceInfos) == 0 {
		return SubscriptionQuota{}, fmt.Errorf("source reported no balance")
	}
	amount, err := strconv.ParseFloat(payload.BalanceInfos[0].Total, 64)
	if err != nil {
		return SubscriptionQuota{}, err
	}
	return SubscriptionQuota{Balance: money(currencySign(payload.BalanceInfos[0].Currency), amount)}, nil
}

func usageJSON(ctx context.Context, method, url, authorization string, input, output any) error {
	var body io.Reader
	if input != nil {
		b, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return &accountStatusError{status: res.StatusCode}
	}
	return json.Unmarshal(b, output)
}

// sub2APIWindows are the windows a sub2api key's rate_limits name, with
// the names magpie's cards already give a 5-hour, a day's and a week's.
var sub2APIWindows = []struct {
	window, name string
	span         time.Duration
}{
	{"5h", "5 hours", 5 * time.Hour},
	{"1d", "1 day", 24 * time.Hour},
	{"7d", "7 days", 7 * 24 * time.Hour},
}

// readSub2APIKeyLimits is the windows of a sub2api /v1/usage reply's
// rate_limits, in dollars: {"window":"7d","limit":800,"used":12.5,
// "remaining":787.5,"window_start":…,"reset_at":…}. A window with no
// reset_at hasn't started, or has run out since (sub2api says used 0 for
// it then, and gives no window a limit of 0): it starts on the key's next
// request, so it renews within its span. ok is false for a reply without them — a key on the wallet, or not
// sub2api's.
func readSub2APIKeyLimits(body []byte) (ws []QuotaWindow, ok bool) {
	var r struct {
		RateLimits []struct {
			Window  string     `json:"window"`
			Limit   float64    `json:"limit"`
			Used    float64    `json:"used"`
			ResetAt *time.Time `json:"reset_at"`
		} `json:"rate_limits"`
	}
	if json.Unmarshal(body, &r) != nil {
		return nil, false
	}
	for _, s := range sub2APIWindows {
		for _, l := range r.RateLimits {
			if strings.TrimSpace(l.Window) != s.window || l.Limit <= 0 {
				continue
			}
			w := QuotaWindow{Name: s.name, Span: s.span, Amount: max(0, l.Used), Limit: l.Limit, Unit: "USD"}
			w.Used = min(100, max(0, l.Used/l.Limit*100))
			if l.ResetAt != nil && !l.ResetAt.IsZero() {
				t := *l.ResetAt
				w.ResetsAt = &t
			}
			ws = append(ws, w)
			break
		}
	}
	return ws, len(ws) > 0
}

// sub2APIPlan is a sub2api key's subscription plan, as its /v1/usage
// tells it when the key's group is a subscription's and the key has no
// quota or limits of its own (usageUnrestricted's 订阅模式 in sub2api's
// backend/internal/handler/gateway_handler.go): {"mode":"unrestricted",
// "isValid":true,"planName":<the group's name>,"unit":"USD",
// "remaining":…,"subscription":{"daily_usage_usd":…,"weekly_usage_usd":…,
// "monthly_usage_usd":…,"daily_limit_usd":…,"weekly_limit_usd":…,
// "monthly_limit_usd":…,"weekly_window_start":…,"expires_at":…}}. Its
// "remaining" is no balance: the least any window has left, or -1 for a
// plan with no limit at all (calculateSubscriptionRemaining), which the
// card showed as "$-1.00" (JiYiice on X). The wallet's reply is the same
// mode with a "balance" beside it, and is no plan.
type sub2APIPlan struct {
	name  string
	until *time.Time
	ws    []QuotaWindow
}

// readSub2APIPlan is the plan a sub2api /v1/usage reply tells (ok false
// for the wallet's reply, a key's own limits, or not sub2api's): a window
// for each of the group's day, week and month limits, in dollars, or one
// Unlimited window for a group with none. The day renews at midnight in
// the relay's time zone and the month 30 days after its first use, which
// the reply doesn't tell, so their reset is unknown; the week renews 7
// days after weekly_window_start, and once that has passed, /v1/usage
// (which renews no window) still says the old week's spend while the new
// week has none yet. A plan with no subscription running for the key's
// account (sub2api lets /v1/usage through without one, and says no
// "subscription") is an error, never a balance.
func readSub2APIPlan(body []byte, now time.Time) (plan sub2APIPlan, ok bool, err error) {
	var r struct {
		Mode         string          `json:"mode"`
		PlanName     string          `json:"planName"`
		Balance      json.RawMessage `json:"balance"`
		Subscription *struct {
			DailyUsage        float64    `json:"daily_usage_usd"`
			WeeklyUsage       float64    `json:"weekly_usage_usd"`
			MonthlyUsage      float64    `json:"monthly_usage_usd"`
			DailyLimit        *float64   `json:"daily_limit_usd"`
			WeeklyLimit       *float64   `json:"weekly_limit_usd"`
			MonthlyLimit      *float64   `json:"monthly_limit_usd"`
			WeeklyWindowStart *time.Time `json:"weekly_window_start"`
			ExpiresAt         *time.Time `json:"expires_at"`
		} `json:"subscription"`
	}
	if json.Unmarshal(body, &r) != nil || r.Mode != "unrestricted" || r.Balance != nil {
		return sub2APIPlan{}, false, nil
	}
	plan.name = strings.TrimSpace(r.PlanName)
	s := r.Subscription
	if s == nil {
		name := plan.name
		if name == "" {
			name = "its group's"
		}
		return plan, true, fmt.Errorf("sub2api tells no usage of this key's plan %s: the account has no subscription to it running", name)
	}
	if s.ExpiresAt != nil && !s.ExpiresAt.IsZero() {
		t := *s.ExpiresAt
		plan.until = &t
	}
	add := func(name string, span time.Duration, used float64, limit *float64, resets *time.Time) {
		if limit == nil || *limit <= 0 {
			return
		}
		w := QuotaWindow{Name: name, Span: span, Amount: max(0, used), Limit: *limit, Unit: "USD", ResetsAt: resets}
		w.Used = min(100, max(0, used / *limit * 100))
		plan.ws = append(plan.ws, w)
	}
	add("1 day", 24*time.Hour, s.DailyUsage, s.DailyLimit, nil)
	weekUsed, weekEnds := s.WeeklyUsage, (*time.Time)(nil)
	if st := s.WeeklyWindowStart; st != nil && !st.IsZero() {
		if end := st.Add(7 * 24 * time.Hour); now.Before(end) {
			weekEnds = &end
		} else {
			weekUsed = 0
		}
	}
	add("7 days", 7*24*time.Hour, weekUsed, s.WeeklyLimit, weekEnds)
	add("30 days", 30*24*time.Hour, s.MonthlyUsage, s.MonthlyLimit, nil)
	if len(plan.ws) == 0 {
		plan.ws = []QuotaWindow{{Name: "Plan", Unlimited: true}}
	}
	return plan, true, nil
}

// sub2APIPlanField says a Balance field leaves a sub2api key's plan to
// magpie: none written, or "remaining", the one magpie names for the
// query itself (the field's placeholder, and what the editor's Use puts
// there), which for a plan is no balance.
func sub2APIPlanField(field string) bool {
	f := strings.TrimPrefix(strings.TrimSpace(field), "$")
	return f == "" || f == "remaining"
}
