package codexacp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"

	acp "github.com/afrase/acp-go/unstable"

	"github.com/afrase/codex-acp-go/appserver"
)

// LimitsMethod is an extension of this agent's: how much of its limits
// the account Codex is signed in to has used, an AccountLimits. It takes
// no params and needs no session: no thread opens, no turn runs and no
// tokens are spent. Codex asks its own service with its own login
// (account/rateLimits/read), and it may be asked while a turn runs. It
// isn't part of ACP.
const LimitsMethod = "_account/limits"

// LimitsUpdateMethod is the notification of limits Codex heard with a
// response of the model's, an AccountLimits with only what it heard: a
// limit or a window it leaves out is as it was. One with another Account
// than before, or a Status other than LimitsOK, says the login has
// changed. Only a client that asks for it with LimitsCapability gets it.
const LimitsUpdateMethod = "_account/limits/update"

// LimitsCapability is the key a client sets to true in its
// clientCapabilities' _meta to be sent LimitsUpdateMethod.
const LimitsCapability = "codexacp/limits"

// The values of AccountLimits.Status.
const (
	LimitsOK          = "ok"
	LimitsSignedOut   = "signedOut"   // Codex has no login
	LimitsNone        = "none"        // nothing to read: an API key, a model provider that tells no usage
	LimitsUnsupported = "unsupported" // this Codex is too old to say
)

// AccountLimits is what Codex says of its account's limits.
type AccountLimits struct {
	Status string `json:"status"`
	// Account tells one login from another, and a plan from the one
	// before it: a digest, "" when Codex didn't say who is signed in. It
	// is the same from every agent on the same login. A digest of an
	// email can be guessed, so treat it as one.
	Account string         `json:"account,omitempty"`
	Limits  []AccountLimit `json:"limits"` // the main one first
}

// AccountLimit is one of the account's limits: the plan's main one, or
// one a model or a feature has of its own.
type AccountLimit struct {
	ID   string `json:"id"`             // Codex's id; the main one's is "codex"
	Name string `json:"name,omitempty"` // to show; Codex gives the main one none
	// Reached is Codex's word for why the limit stops the user now
	// ("rate_limit_reached", "workspace_member_credits_depleted"), or
	// "spend_control_reached" for a spending limit with no window of its
	// own; "" when it says nothing.
	Reached string        `json:"reached,omitempty"`
	Windows []LimitWindow `json:"windows"`
}

// LimitWindow is how much of a limit is used in a window of time. What
// Codex leaves out is zero.
type LimitWindow struct {
	Kind        string  `json:"kind"`               // primary, secondary, or individual: the user's own spending limit
	UsedPercent float64 `json:"usedPercent"`        // 0 to 100
	Reached     bool    `json:"reached,omitempty"`  // all of it is used
	Minutes     int64   `json:"minutes,omitempty"`  // how long the window is
	ResetsAt    int64   `json:"resetsAt,omitempty"` // Unix seconds
}

// mainLimit is the id of the limit Codex means when it names none.
const mainLimit = "codex"

// ReadLimits reads the limits from an app-server, as LimitsMethod does:
// for a program that runs one of its own, with no agent around it. A
// login with no limits to read is a Status; an error is a read that
// failed and may work later.
func ReadLimits(ctx context.Context, conn *appserver.Conn) (*AccountLimits, error) {
	return readLimits(ctx, conn.Call)
}

// callFunc is appserver.Conn's Call.
type callFunc func(ctx context.Context, method string, params, result any) error

func readLimits(ctx context.Context, call callFunc) (*AccountLimits, error) {
	var acct appserver.AccountReadResponse
	acctErr := call(ctx, "account/read", appserver.AccountReadParams{}, &acct)
	out := &AccountLimits{Status: LimitsOK, Limits: []AccountLimit{}}
	if acctErr == nil && acct.SignedIn() {
		out.Account = accountDigest(acct)
	}
	read, err := readRateLimits(ctx, call)
	if e, ok := errors.AsType[*appserver.Error](err); ok {
		switch {
		case e.Code == appserver.CodeMethodNotFound, e.Code == appserver.CodeInvalidRequest && strings.HasPrefix(e.Message, "Invalid request"):
			out.Status = LimitsUnsupported
			return out, nil
		case e.Code == appserver.CodeInvalidRequest: // Codex refuses before it asks its service
			out.Status = LimitsNone
			if acctErr == nil && !acct.SignedIn() {
				out.Status = LimitsSignedOut
			}
			return out, nil
		}
		return nil, &appserver.Error{Code: e.Code, Message: withoutBody(e.Message)}
	}
	if err != nil {
		return nil, err
	}
	byID := read.RateLimitsByLimitID
	if len(byID) == 0 {
		byID = map[string]appserver.RateLimitSnapshot{cmp.Or(read.RateLimits.LimitID, mainLimit): read.RateLimits}
	}
	ids := slices.SortedFunc(maps.Keys(byID), func(a, b string) int {
		if (a == mainLimit) != (b == mainLimit) {
			if a == mainLimit {
				return -1
			}
			return 1
		}
		return cmp.Compare(a, b)
	})
	for _, id := range ids {
		if l, ok := accountLimit(id, byID[id]); ok {
			out.Limits = append(out.Limits, l)
		}
	}
	return out, nil
}

// readRateLimits calls account/rateLimits/read, without the params an
// older Codex doesn't take when it says so.
func readRateLimits(ctx context.Context, call callFunc) (*appserver.RateLimitsReadResponse, error) {
	var out appserver.RateLimitsReadResponse
	err := call(ctx, "account/rateLimits/read", appserver.RateLimitsReadParams{ExcludeResetCreditDetails: true}, &out)
	if e, ok := errors.AsType[*appserver.Error](err); ok && strings.Contains(e.Message, "invalid type: map, expected unit") {
		out = appserver.RateLimitsReadResponse{}
		err = call(ctx, "account/rateLimits/read", nil, &out)
	}
	return &out, err
}

// withoutBody is the message of a failed read without the answer Codex
// puts at its end, which may be the account's usage as it came.
func withoutBody(message string) string {
	for _, end := range []string{"; content-type=", "; body="} {
		message, _, _ = strings.Cut(message, end)
	}
	return message
}

// accountLimit is a limit as the client gets it; false when Codex says
// nothing of it.
func accountLimit(id string, s appserver.RateLimitSnapshot) (AccountLimit, bool) {
	l := AccountLimit{ID: id, Name: s.LimitName, Reached: s.RateLimitReachedType, Windows: []LimitWindow{}}
	add := func(kind string, w *appserver.RateLimitWindow) {
		if w != nil {
			l.Windows = append(l.Windows, LimitWindow{Kind: kind, UsedPercent: w.UsedPercent, Reached: w.UsedPercent >= 100, Minutes: w.WindowDurationMins, ResetsAt: w.ResetsAt})
		}
	}
	add("primary", s.Primary)
	add("secondary", s.Secondary)
	if i := s.IndividualLimit; i != nil && i.Limit != "unlimited" {
		l.Windows = append(l.Windows, LimitWindow{Kind: "individual", UsedPercent: 100 - i.RemainingPercent,
			Reached: s.SpendControlReached || i.RemainingPercent <= 0, ResetsAt: i.ResetsAt})
	} else if s.SpendControlReached {
		l.Reached = cmp.Or(l.Reached, "spend_control_reached")
	}
	return l, len(l.Windows) > 0 || l.Reached != ""
}

// accountDigest tells an account from another without saying whose it is.
func accountDigest(r appserver.AccountReadResponse) string {
	var acct struct {
		Type     string `json:"type"`
		Email    string `json:"email"`
		PlanType string `json:"planType"`
	}
	_ = json.Unmarshal(r.Account, &acct) // null for a provider that needs no login
	sum := sha256.Sum256([]byte(strings.Join([]string{"codexacp account", acct.Type, acct.Email, acct.PlanType}, "\x00")))
	return hex.EncodeToString(sum[:8])
}

// heardMax bounds the readings remembered; a turn makes a few dozen.
const heardMax = 512

// limitsState is what the agent keeps to tell a client that asked for
// LimitsUpdateMethod: never the limits themselves.
type limitsState struct {
	mu      sync.Mutex
	wanted  bool
	account string // the login's digest, "" until it is read
	reads   int    // account reads begun
	from    int    // the read account came from
	// heard has the readings told, oldest first. Each of Codex's threads
	// keeps the last one it had and may tell it again, after another
	// thread has told a newer one.
	heard []string
}

// begin numbers a read of the account.
func (l *limitsState) begin() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reads++
	return l.reads
}

// signed keeps the account read n found, unless a later read's is kept,
// and says whether it took the place of another.
func (l *limitsState) signed(n int, account string) (changed bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n < l.from {
		return false
	}
	changed = l.account != "" && l.account != account
	l.from, l.account = n, account
	if changed {
		l.heard = nil
	}
	return changed
}

// first says a reading hasn't been told before, and by which account.
func (l *limitsState) first(reading string) (account string, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if slices.Contains(l.heard, reading) {
		return "", false
	}
	if len(l.heard) == heardMax {
		l.heard = slices.Delete(l.heard, 0, 1)
	}
	l.heard = append(l.heard, reading)
	return l.account, true
}

func (l *limitsState) want(c *acp.ClientCapabilities) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.wanted = false
	if c != nil {
		l.wanted, _ = c.Meta[LimitsCapability].(bool)
	}
}

func (l *limitsState) isWanted() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.wanted
}

// accountLimits answers LimitsMethod.
func (a *agent) accountLimits(ctx context.Context) (*AccountLimits, error) {
	l, err := readLimits(ctx, a.callServer)
	return l, clientError(err)
}

// readAccount asks Codex who is signed in. A client that takes
// LimitsUpdateMethod is told when it is another than before.
func (a *agent) readAccount(ctx context.Context) (appserver.AccountReadResponse, error) {
	var acct appserver.AccountReadResponse
	n := a.limits.begin()
	if err := a.callServer(ctx, "account/read", appserver.AccountReadParams{}, &acct); err != nil {
		return acct, err
	}
	account := accountDigest(acct)
	if !a.limits.signed(n, account) {
		return acct, nil
	}
	if acct.SignedIn() {
		a.tellLimits(AccountLimits{Status: LimitsOK, Account: account, Limits: []AccountLimit{}})
	} else {
		a.tellLimits(AccountLimits{Status: LimitsSignedOut, Limits: []AccountLimit{}})
	}
	return acct, nil
}

// accountUpdated asks who is signed in again: Codex says its login
// changed, which it also says of the same login.
func (a *agent) accountUpdated() {
	go func() { // Codex's next messages wait for this one, and its answer may take a while
		if _, err := a.readAccount(a.ctx); err != nil {
			a.log.Debug("who is signed in to Codex isn't known", "err", err)
		}
	}()
}

// limitsUpdated tells the client the limits Codex heard with a response.
func (a *agent) limitsUpdated(params json.RawMessage) {
	if !a.limits.isWanted() {
		return
	}
	var n appserver.RateLimitsNotification
	if err := json.Unmarshal(params, &n); err != nil {
		a.log.Warn("a Codex message doesn't decode", "method", "account/rateLimits/updated", "err", err)
		return
	}
	l, ok := accountLimit(cmp.Or(n.RateLimits.LimitID, mainLimit), n.RateLimits)
	if !ok {
		return
	}
	if account, ok := a.limits.first(string(raw(l))); ok {
		a.tellLimits(AccountLimits{Status: LimitsOK, Account: account, Limits: []AccountLimit{l}})
	}
}

// tellLimits sends LimitsUpdateMethod to a client that takes it.
func (a *agent) tellLimits(l AccountLimits) {
	if !a.limits.isWanted() {
		return
	}
	if err := a.client.Notify(a.ctx, LimitsUpdateMethod, l); err != nil {
		a.log.Debug("limits not sent", "err", err)
	}
}
