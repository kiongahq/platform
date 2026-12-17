// Package functrigger is the client a function's schedule CronJob runs. It
// invokes the function once, the way the gateway does: an HTTP POST to the
// function's in-cluster URL, through the KEDA HTTP interceptor with the
// function's route host when it scales on requests. The body is empty, as
// the OpenFaaS cron-connector sends on Compose.
package functrigger

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Command is the operator subcommand a schedule CronJob runs.
const Command = "invoke-function"

// TriggerHeader tells the function what started the call.
const TriggerHeader = "X-Kionga-Trigger"

// Request is one invocation.
type Request struct {
	// Function is the function name, for logs.
	Function string
	// URL is the function's in-cluster URL (status.internalURL).
	URL string
	// Host, when set, is sent as the Host header (status.host).
	Host string
	// Schedule is the cron expression that fired, for logs and the header.
	Schedule string
	Timeout  time.Duration
}

// Result describes a completed invocation.
type Result struct {
	Status   int
	Bytes    int64
	Duration time.Duration
}

// Invoke sends one POST and fails unless the function answers 2xx.
func Invoke(ctx context.Context, client *http.Client, request Request) (Result, error) {
	target, err := url.Parse(request.URL)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return Result{}, fmt.Errorf("function URL %q must be an absolute http(s) URL", request.URL)
	}
	if target.Path == "" {
		target.Path = "/"
	}
	timeout := request.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	call, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), http.NoBody)
	if err != nil {
		return Result{}, err
	}
	call.Header.Set(TriggerHeader, "schedule")
	if request.Host != "" {
		call.Host = request.Host
	}
	started := time.Now()
	response, err := client.Do(call)
	if err != nil {
		return Result{Duration: time.Since(started)}, fmt.Errorf("invoking function %s: %w", request.Function, err)
	}
	defer func() { _ = response.Body.Close() }()
	read, _ := io.Copy(io.Discard, io.LimitReader(response.Body, 4<<20))
	result := Result{Status: response.StatusCode, Bytes: read, Duration: time.Since(started)}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return result, fmt.Errorf("function %s returned %d", request.Function, response.StatusCode)
	}
	return result, nil
}

// Main runs the subcommand with args (without the command name) and returns
// the process exit code. Output goes to stdout and stderr, which the Job's
// pod log keeps.
func Main(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(Command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	var request Request
	flags.StringVar(&request.Function, "function", "", "function name")
	flags.StringVar(&request.URL, "url", "", "function URL")
	flags.StringVar(&request.Host, "host", "", "Host header")
	flags.StringVar(&request.Schedule, "schedule", "", "cron expression that fired")
	flags.DurationVar(&request.Timeout, "timeout", 2*time.Minute, "time allowed for the call, cold start included")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(request.Function) == "" || strings.TrimSpace(request.URL) == "" {
		_, _ = fmt.Fprintln(stderr, errors.New("--function and --url are required"))
		return 2
	}
	result, err := Invoke(context.Background(), &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, request)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "schedule %q: %v (after %s)\n", request.Schedule, err, result.Duration.Round(time.Millisecond))
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "schedule %q: function %s answered %d with %d bytes in %s\n", request.Schedule, request.Function, result.Status, result.Bytes, result.Duration.Round(time.Millisecond))
	return 0
}
