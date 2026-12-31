package codexacp

import (
	"context"
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	acp "github.com/afrase/acp-go/unstable"

	"github.com/afrase/codex-acp-go/appserver"
	"github.com/afrase/codex-acp-go/appserver/appservertest"
)

// chatgpt is account/read's answer for a ChatGPT login of email.
func chatgpt(email, plan string) map[string]any {
	return map[string]any{"account": map[string]any{"type": "chatgpt", "email": email, "planType": plan}, "requiresOpenaiAuth": true}
}

// window is a RateLimitWindow as the app-server sends it.
func window(used int, minutes, resets any) map[string]any {
	return map[string]any{"usedPercent": used, "windowDurationMins": minutes, "resetsAt": resets}
}

// snapshot is a RateLimitSnapshot as Codex 0.180.0 sends it, every key
// there, with those of with set.
func snapshot(id any, with map[string]any) map[string]any {
	s := map[string]any{"limitId": id, "limitName": nil, "normalModelSlug": nil, "primary": nil, "secondary": nil, "credits": nil,
		"individualLimit": nil, "spendControlReached": nil, "planType": nil, "rateLimitReachedType": nil}
	maps.Copy(s, with)
	return s
}

// limitsRead is account/rateLimits/read's answer with limits by id.
func limitsRead(byID map[string]any, main any) map[string]any {
	return map[string]any{"ordinaryUsageAllowed": true, "rateLimits": main, "rateLimitsByLimitId": byID,
		"rateLimitResetCredits": map[string]any{"availableCount": 1, "credits": nil}, "accountId": "acct-bakery", "rateLimitUpsell": nil}
}

// serveLimits is a fake Codex signed in to ChatGPT, whose limits are read.
func serveLimits(answer appservertest.Handler) *appservertest.Fake {
	f := codex()
	f.On("account/read", appservertest.Reply(chatgpt("baker@example.com", "plus")))
	f.On("account/rateLimits/read", answer)
	return f
}

func (h *harness) limits() (*AccountLimits, error) {
	var got AccountLimits
	err := h.conn.Call(h.t.Context(), LimitsMethod, struct{}{}, &got)
	return &got, err
}

// The client reads the account's limits with no session: every limit and
// window Codex has, the main one first, and nothing of whose they are.
func TestLimits(t *testing.T) {
	main := snapshot("codex", map[string]any{"primary": window(47, 300, 1_798_714_237), "secondary": window(100, 10_080, 1_798_966_237),
		"planType": "plus", "credits": map[string]any{"hasCredits": true, "unlimited": false, "balance": "12.50"}, "rateLimitReachedType": "rate_limit_reached"})
	f := serveLimits(appservertest.Reply(limitsRead(map[string]any{
		"codex_oven": snapshot("codex_oven", map[string]any{"limitName": "Oven", "primary": window(3, nil, nil)}),
		"codex":      main,
		"codex_idle": snapshot("codex_idle", nil),
	}, main)))
	h := initialized(t, f)
	got, err := h.limits()
	if err != nil {
		t.Fatal(err)
	}
	if got.Account == "" {
		t.Error("no account")
	}
	got.Account = ""
	want := `{"status":"ok","limits":[` +
		`{"id":"codex","reached":"rate_limit_reached","windows":[{"kind":"primary","usedPercent":47,"minutes":300,"resetsAt":1798714237},{"kind":"secondary","usedPercent":100,"reached":true,"minutes":10080,"resetsAt":1798966237}]},` +
		`{"id":"codex_oven","name":"Oven","windows":[{"kind":"primary","usedPercent":3}]}]}`
	if s := jsonOf(t, got); s != want {
		t.Errorf("limits\n%s\nwant\n%s", s, want)
	}
	if got := string(f.Calls("account/rateLimits/read")[0]); got != `{"excludeResetCreditDetails":true}` {
		t.Errorf("asked with %s", got)
	}
	if n := len(f.Calls("thread/start")); n != 0 {
		t.Errorf("%d threads started", n)
	}
}

// The user's own spending limit is a window; one with no bound isn't.
func TestSpendingLimit(t *testing.T) {
	spend := func(limit string, remaining int, reached bool) map[string]any {
		return snapshot("gateway", map[string]any{"limitName": "Bakery gateway", "spendControlReached": reached,
			"individualLimit": map[string]any{"unit": "usd", "limit": limit, "used": "15.00", "remainingPercent": remaining, "resetsAt": 1_798_966_237}})
	}
	for _, c := range []struct {
		name     string
		snapshot map[string]any
		want     string
	}{
		{"some left", spend("20.00", 25, false), `[{"id":"gateway","name":"Bakery gateway","windows":[{"kind":"individual","usedPercent":75,"resetsAt":1798966237}]}]`},
		{"stopped", spend("20.00", 1, true), `[{"id":"gateway","name":"Bakery gateway","windows":[{"kind":"individual","usedPercent":99,"reached":true,"resetsAt":1798966237}]}]`},
		{"unlimited", spend("unlimited", 100, false), `[]`},
		{"the workspace's", snapshot("codex", map[string]any{"spendControlReached": true}), `[{"id":"codex","reached":"spend_control_reached","windows":[]}]`},
		{"no credits", snapshot("codex", map[string]any{"rateLimitReachedType": "workspace_member_credits_depleted"}), `[{"id":"codex","reached":"workspace_member_credits_depleted","windows":[]}]`},
	} {
		t.Run(c.name, func(t *testing.T) {
			id, _ := c.snapshot["limitId"].(string)
			h := initialized(t, serveLimits(appservertest.Reply(limitsRead(map[string]any{id: c.snapshot}, c.snapshot))))
			got, err := h.limits()
			if err != nil {
				t.Fatal(err)
			}
			if s := jsonOf(t, got.Limits); s != c.want {
				t.Errorf("limits %s\nwant %s", s, c.want)
			}
		})
	}
}

// An older Codex takes no params and tells its main limit alone.
func TestLimitsOfAnOlderCodex(t *testing.T) {
	f := serveLimits(func(params json.RawMessage) (any, error) {
		if string(params) != "null" {
			return nil, &appserver.Error{Code: appserver.CodeInvalidRequest, Message: "Invalid request: invalid type: map, expected unit"}
		}
		return map[string]any{"rateLimits": map[string]any{"limitId": nil, "primary": window(12, 299, 1_798_714_237), "secondary": nil, "credits": nil, "planType": "plus"}}, nil
	})
	h := initialized(t, f)
	got, err := h.limits()
	if err != nil {
		t.Fatal(err)
	}
	if s := jsonOf(t, got.Limits); s != `[{"id":"codex","windows":[{"kind":"primary","usedPercent":12,"minutes":299,"resetsAt":1798714237}]}]` {
		t.Errorf("limits %s", s)
	}
}

// A login with no limits to read has a status that says why; a read that
// fails is an error, without the answer Codex quotes in it.
func TestNoLimits(t *testing.T) {
	signedOut := map[string]any{"account": nil, "requiresOpenaiAuth": true}
	apiKey := map[string]any{"account": map[string]any{"type": "apiKey"}, "requiresOpenaiAuth": true}
	for _, c := range []struct {
		name    string
		account map[string]any
		answer  appservertest.Handler
		status  string
	}{
		{"signed out", signedOut, appservertest.Fail(-32600, "codex account authentication required to read rate limits", nil), LimitsSignedOut},
		{"an API key", apiKey, appservertest.Fail(-32600, "chatgpt authentication required to read rate limits", nil), LimitsNone},
		{"a provider with no usage", map[string]any{"account": nil, "requiresOpenaiAuth": false},
			appservertest.Fail(-32600, "usage is unavailable for model provider `bakery`", map[string]any{"reason": "usageUnavailable"}), LimitsNone},
		{"an old Codex", chatgpt("baker@example.com", "plus"), appservertest.Fail(-32600, "Invalid request: unknown variant `account/rateLimits/read`, expected one of `initialize`", nil), LimitsUnsupported},
		{"no such method", chatgpt("baker@example.com", "plus"), appservertest.Fail(-32601, "Method not found", nil), LimitsUnsupported},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := serveLimits(c.answer)
			f.On("account/read", appservertest.Reply(c.account))
			got, err := initialized(t, f).limits()
			if err != nil || got.Status != c.status || len(got.Limits) != 0 {
				t.Errorf("%+v, %v; want %s", got, err, c.status)
			}
		})
	}
	t.Run("a failed read", func(t *testing.T) {
		body := `{"email":"baker@example.com"}`
		f := serveLimits(appservertest.Fail(-32603, "failed to fetch codex rate limits: GET https://example.com/usage failed: 503 Service Unavailable; content-type=application/json; body="+body, nil))
		_, err := initialized(t, f).limits()
		if err == nil {
			t.Fatal("no error")
		}
		if s := err.Error() + errorDetails(err); !strings.Contains(s, "503 Service Unavailable") || strings.Contains(s, "body") || strings.Contains(s, "baker") {
			t.Errorf("error %s", s)
		}
	})
}

// An account/read that fails leaves the account out, not the limits.
func TestLimitsOfAnUnknownAccount(t *testing.T) {
	f := serveLimits(appservertest.Reply(limitsRead(nil, snapshot(nil, map[string]any{"primary": window(5, 300, nil)}))))
	f.On("account/read", appservertest.Fail(-32603, "workspace routing discovery failed", nil))
	got, err := initialized(t, f).limits()
	if err != nil || got.Account != "" || len(got.Limits) != 1 {
		t.Errorf("%+v, %v", got, err)
	}
}

// ReadLimits reads them from an app-server with no agent around it.
func TestReadLimits(t *testing.T) {
	f := serveLimits(appservertest.Reply(limitsRead(nil, snapshot("codex", map[string]any{"primary": window(5, 300, nil)}))))
	p, err := f.Spawn(appserver.Spec{Path: "/fake/codex", Args: []string{"app-server"}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Kill()
	conn := appserver.NewConn(p.Out, p.In, nothing{}, nil)
	got, err := ReadLimits(t.Context(), conn)
	if err != nil || got.Status != LimitsOK || len(got.Limits) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	agent, err := initialized(t, serveLimits(appservertest.Reply(limitsRead(nil, snapshot("codex", nil))))).limits()
	if err != nil || agent.Account != got.Account {
		t.Errorf("the agent's account %q, %v, ReadLimits' %q", agent.Account, err, got.Account)
	}
}

// nothing is an appserver.Handler of a client that takes nothing.
type nothing struct{}

func (nothing) Notified(string, json.RawMessage) {}

func (nothing) Asked(context.Context, string, json.RawMessage) (any, error) {
	return nil, &appserver.Error{Code: appserver.CodeMethodNotFound, Message: "not taken"}
}

// The digest is the same for the same login, differs for another account
// or plan, and doesn't hold the email.
func TestAccountDigest(t *testing.T) {
	digest := func(v map[string]any) string {
		var r appserver.AccountReadResponse
		if err := json.Unmarshal([]byte(jsonOf(t, v)), &r); err != nil {
			t.Fatal(err)
		}
		return accountDigest(r)
	}
	one := digest(chatgpt("baker@example.com", "plus"))
	if one != digest(chatgpt("baker@example.com", "plus")) || strings.Contains(one, "baker") {
		t.Errorf("digest %q", one)
	}
	seen := map[string]bool{one: true}
	for _, v := range []map[string]any{chatgpt("miller@example.com", "plus"), chatgpt("baker@example.com", "pro"),
		{"account": map[string]any{"type": "apiKey"}, "requiresOpenaiAuth": true}, {"account": nil, "requiresOpenaiAuth": true}} {
		d := digest(v)
		if seen[d] {
			t.Errorf("%v has another account's digest", v)
		}
		seen[d] = true
	}
}

// listening is a harness whose client asks for limits as they are heard.
func listening(t *testing.T, f *appservertest.Fake) *harness {
	t.Helper()
	h := start(t, f)
	_, err := h.conn.Initialize(t.Context(), &acp.InitializeRequest{ProtocolVersion: acp.LatestProtocolVersion,
		ClientCapabilities: &acp.ClientCapabilities{Meta: map[string]any{LimitsCapability: true}}})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// waitLimits waits for the client's nth limits update (from 1).
func (h *harness) waitLimits(n int) AccountLimits {
	h.t.Helper()
	var last string
	if !h.until(5*time.Second, func(c *client) bool {
		if len(c.exts) >= n {
			last = c.exts[n-1]
		}
		return last != ""
	}) {
		h.t.Fatalf("no limits update %d", n)
	}
	params, ok := strings.CutPrefix(last, LimitsUpdateMethod+" ")
	var got AccountLimits
	if !ok || json.Unmarshal([]byte(params), &got) != nil {
		h.t.Fatalf("update %d: %s", n, last)
	}
	return got
}

// heard sends the client's Codex a limit heard with a response.
func heard(f *appservertest.Fake, s map[string]any) {
	f.Notify("account/rateLimits/updated", map[string]any{"rateLimits": s})
}

// Limits heard with responses go to the client by their account, each
// reading once: a thread's old one told again would undo a newer one.
func TestLimitUpdates(t *testing.T) {
	f := serveLimits(appservertest.Reply(limitsRead(nil, snapshot("codex", nil))))
	h := listening(t, f)
	h.session()
	read, err := h.limits()
	if err != nil {
		t.Fatal(err)
	}
	at := func(used int) map[string]any {
		return snapshot("codex", map[string]any{"primary": window(used, 300, 1_798_714_237)})
	}
	heard(f, at(10))
	heard(f, at(20))
	heard(f, at(10)) // another thread's last one
	heard(f, snapshot("codex", map[string]any{"credits": map[string]any{"hasCredits": false, "unlimited": false, "balance": nil}}))
	heard(f, snapshot("codex_oven", map[string]any{"limitName": "Oven", "secondary": window(100, 60, nil), "rateLimitReachedType": "rate_limit_reached"}))
	want := []string{
		`[{"id":"codex","windows":[{"kind":"primary","usedPercent":10,"minutes":300,"resetsAt":1798714237}]}]`,
		`[{"id":"codex","windows":[{"kind":"primary","usedPercent":20,"minutes":300,"resetsAt":1798714237}]}]`,
		`[{"id":"codex_oven","name":"Oven","reached":"rate_limit_reached","windows":[{"kind":"secondary","usedPercent":100,"reached":true,"minutes":60}]}]`,
	}
	for i, w := range want {
		got := h.waitLimits(i + 1)
		if s := jsonOf(t, got.Limits); s != w || got.Status != LimitsOK || got.Account != read.Account {
			t.Errorf("update %d: %+v\nwant %s of %q", i+1, got, w, read.Account)
		}
	}
	if got := h.updates(); got != "" {
		t.Errorf("the session was told %s", got)
	}
}

// A client that doesn't ask isn't sent them.
func TestLimitUpdatesNotAsked(t *testing.T) {
	f := serveLimits(appservertest.Reply(limitsRead(nil, snapshot("codex", nil))))
	h := initialized(t, f)
	sid := h.session()
	heard(f, snapshot("codex", map[string]any{"primary": window(10, 300, nil)}))
	f.Notify("thread/name/updated", map[string]any{"threadId": sid, "threadName": "Bread"}) // comes after it
	h.waitUpdates(1)
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	if len(h.c.exts) != 0 {
		t.Errorf("sent %v", h.c.exts)
	}
}

// A login that changes under the agent is told at once, and the same one
// again isn't.
func TestLimitsAccountChanges(t *testing.T) {
	f := serveLimits(appservertest.Reply(limitsRead(nil, snapshot("codex", nil))))
	h := listening(t, f)
	h.session()
	before, err := h.limits()
	if err != nil {
		t.Fatal(err)
	}
	changed := func(answer any) {
		t.Helper()
		n := len(f.Calls("account/read"))
		f.On("account/read", appservertest.Reply(answer))
		f.Notify("account/updated", map[string]any{"authMode": "chatgpt", "planType": "plus", "reason": nil})
		if _, err := f.Await(t.Context(), "account/read", n); err != nil {
			t.Fatal(err)
		}
	}
	changed(chatgpt("baker@example.com", "plus")) // the same
	reading := snapshot("codex", map[string]any{"primary": window(10, 300, nil)})
	heard(f, reading)
	if got := h.waitLimits(1); got.Account != before.Account || len(got.Limits) != 1 {
		t.Errorf("the same login: %+v", got)
	}
	changed(chatgpt("miller@example.com", "plus"))
	other := h.waitLimits(2)
	if other.Status != LimitsOK || other.Account == before.Account || other.Account == "" || len(other.Limits) != 0 {
		t.Errorf("another login: %+v", other)
	}
	heard(f, reading) // as the first account had it, now this one's
	if got := h.waitLimits(3); got.Account != other.Account || len(got.Limits) != 1 {
		t.Errorf("its limits: %+v", got)
	}
	changed(map[string]any{"account": nil, "requiresOpenaiAuth": true})
	if got := h.waitLimits(4); got.Status != LimitsSignedOut || got.Account != "" {
		t.Errorf("signed out: %+v", got)
	}
}

// An answer about the login that comes after a later one's is dropped,
// and the readings remembered are bounded.
func TestLimitsState(t *testing.T) {
	var l limitsState
	first, second := l.begin(), l.begin()
	if l.signed(second, "miller") {
		t.Error("the first account known is a change")
	}
	if l.signed(first, "baker") || l.account != "miller" {
		t.Errorf("an older answer counted: %q", l.account)
	}
	for i := range heardMax + 1 {
		if _, ok := l.first(strconv.Itoa(i)); !ok {
			t.Fatalf("reading %d was heard before", i)
		}
	}
	if _, ok := l.first(strconv.Itoa(heardMax)); ok || len(l.heard) != heardMax {
		t.Errorf("%d kept, the last one told again %v", len(l.heard), ok)
	}
}
