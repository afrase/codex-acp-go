package appserver

// RateLimitsReadParams is account/rateLimits/read's. A Codex older than
// 0.160 takes null alone.
type RateLimitsReadParams struct {
	// ExcludeResetCreditDetails leaves out the credits that reset a limit
	// early, which Codex looks up with a request of their own.
	ExcludeResetCreditDetails bool `json:"excludeResetCreditDetails,omitempty"`
}

// RateLimitsReadResponse is account/rateLimits/read's answer: every limit
// by its id, or from an older Codex the main one alone.
type RateLimitsReadResponse struct {
	RateLimits          RateLimitSnapshot            `json:"rateLimits"`
	RateLimitsByLimitID map[string]RateLimitSnapshot `json:"rateLimitsByLimitId"`
}

// RateLimitsNotification is account/rateLimits/updated's: a limit as a
// response of the model's had it. It is sparse, so what it leaves null
// isn't known, and says nothing of what was told before. It names no
// thread, and Codex may tell a thread's last one again.
type RateLimitsNotification struct {
	RateLimits RateLimitSnapshot `json:"rateLimits"`
}

// RateLimitSnapshot is one of the account's limits. Any part may be null.
type RateLimitSnapshot struct {
	LimitID              string           `json:"limitId"` // "codex" is the main one
	LimitName            string           `json:"limitName"`
	Primary              *RateLimitWindow `json:"primary"`
	Secondary            *RateLimitWindow `json:"secondary"`
	IndividualLimit      *SpendLimit      `json:"individualLimit"`
	SpendControlReached  bool             `json:"spendControlReached"`
	RateLimitReachedType string           `json:"rateLimitReachedType"` // rate_limit_reached, workspace_member_credits_depleted…
}

// RateLimitWindow is how much of a limit is used in a window of time.
type RateLimitWindow struct {
	UsedPercent        float64 `json:"usedPercent"`        // 0 to 100
	WindowDurationMins int64   `json:"windowDurationMins"` // 0: Codex doesn't say
	ResetsAt           int64   `json:"resetsAt"`           // Unix seconds; 0: Codex doesn't say
}

// SpendLimit is the user's own limit on spending, in a workspace or on a
// model gateway.
type SpendLimit struct {
	Limit            string  `json:"limit"` // an amount, or "unlimited"
	RemainingPercent float64 `json:"remainingPercent"`
	ResetsAt         int64   `json:"resetsAt"` // Unix seconds
}
