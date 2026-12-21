package enrichment

import (
	"context"
	"errors"
	"net"
	"strconv"
)

// statusError carries an unexpected HTTP status without any provider text (ISSUE-397).
type statusError int

func (e statusError) Error() string { return "unexpected HTTP status " + strconv.Itoa(int(e)) }

// failureCode reduces a lookup error to a bounded code that is safe to log: errors from the HTTP
// client carry the request URL, so their text is never used.
func failureCode(err error) string {
	var status statusError
	var network net.Error
	switch {
	case errors.As(err, &status):
		return "http_" + strconv.Itoa(int(status))
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &network):
		if network.Timeout() {
			return "timeout"
		}
		return "network"
	default:
		return "lookup_failed"
	}
}
