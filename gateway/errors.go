package gateway

// GatewayError is the base error type for all gateway-returned errors.
type GatewayError struct {
	Message      string
	StatusCode   int
	ResponseBody map[string]any
	// Err is the underlying error (e.g. a transport error), if any.
	// It enables errors.Is/errors.As to inspect the wrapped cause.
	Err error
}

func (e *GatewayError) Error() string { return e.Message }

// Unwrap returns the underlying error so callers can use errors.Is/errors.As.
func (e *GatewayError) Unwrap() error { return e.Err }

// PolicyDeniedError is returned when the gateway policy engine denies a request.
type PolicyDeniedError struct {
	GatewayError
	Reason   string
	Trace    map[string]any
	RecordID string
}

func (e *PolicyDeniedError) Error() string { return "policy denied: " + e.Reason }

// QuotaExceededError is returned when an org or workload quota has been reached.
//
// Code distinguishes why -- "no_subscription" (the organization has no
// active subscription, or a trial ran out of capacity) from "rate_limited"
// (an actual usage-based limit was hit). Empty when the gateway doesn't send
// one (older gateway versions, or any other case not yet covered) -- callers
// should fall back to generic quota-exceeded handling rather than assume one
// of the two values is always present.
type QuotaExceededError struct {
	GatewayError
	UpgradeURL string
	RetryAfter int
	Code       string
}

func (e *QuotaExceededError) Error() string { return e.Message }

// GatewayTimeoutError is returned when the connector execution times out.
type GatewayTimeoutError struct{}

func (e *GatewayTimeoutError) Error() string { return "connector execution timed out" }
