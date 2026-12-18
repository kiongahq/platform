package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/kiongahq/platform/internal/integrations"
)

const functionErrorBodyLimit = 2048

// functionCallerError is a failure message written for the caller, about a
// function the caller may already see. It is returned unchanged.
type functionCallerError string

func (e functionCallerError) Error() string { return string(e) }

// functionProviderMessage turns an OpenFaaS failure into text a caller may
// see. Transport errors carry the provider's internal URL and system API
// bodies can name internal services, so only the status code is returned.
// withBody is for invocations of the caller's own function, where the body
// is that function's output. The full error goes to the gateway log.
func functionProviderMessage(operation string, err error, withBody bool) string {
	log.Printf("functions: %s failed: %v", operation, err)
	var status *integrations.ProviderStatusError
	var caller functionCallerError
	switch {
	case errors.As(err, &caller):
		return caller.Error()
	case errors.As(err, &status) && withBody && status.Body != "" && !gatewayAnswer(status):
		body := status.Body
		if len(body) > functionErrorBodyLimit {
			body = body[:functionErrorBodyLimit] + "..."
		}
		return fmt.Sprintf("the function returned HTTP %d: %s", status.Code, body)
	case errors.As(err, &status):
		return fmt.Sprintf("the function runtime returned HTTP %d for %s; check the gateway log", status.Code, operation)
	case errors.Is(err, context.DeadlineExceeded):
		return operation + " timed out"
	default:
		return "the function runtime could not be reached for " + operation + "; check the gateway log"
	}
}

// gatewayAnswer reports a failure that the OpenFaaS gateway or the KEDA
// interceptor answered itself, with a body that names internal services,
// rather than relaying the function's own response. Older OpenFaaS gateways
// answer an unreachable function with 500, so the body is checked as well.
func gatewayAnswer(status *integrations.ProviderStatusError) bool {
	switch status.Code {
	case 404, 502, 503, 504:
		return true
	}
	body := strings.ToLower(status.Body)
	return strings.HasPrefix(body, "can't reach service") || strings.HasPrefix(body, "cannot reach service") || strings.HasPrefix(body, "error finding function")
}
